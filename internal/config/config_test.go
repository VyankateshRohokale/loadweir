package config

import (
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const oneBackend = `
backends:
  - {id: s1, url: "http://127.0.0.1:9001"}
`

func TestParseAppliesDefaults(t *testing.T) {
	cfg, err := Parse(strings.NewReader(oneBackend))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:8080" || cfg.Algorithm != "round_robin" || cfg.Proxy.DialTimeout != 2*time.Second ||
		cfg.Proxy.AttemptTimeout != 2*time.Second || *cfg.Backends[0].Weight != 1 {
		t.Errorf("defaults not applied: %+v", cfg)
	}
}

func TestParseOverridesDefaults(t *testing.T) {
	cfg, err := Parse(strings.NewReader(`
listen: ":9999"
log_level: debug
proxy:
  dial_timeout: 250ms
` + oneBackend))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":9999" || cfg.LogLevel != slog.LevelDebug || cfg.Proxy.DialTimeout != 250*time.Millisecond {
		t.Errorf("overrides not applied: %+v", cfg)
	}
	if cfg.Proxy.ResponseHeaderTimeout != 10*time.Second {
		t.Errorf("setting one proxy timeout erased the other: %v", cfg.Proxy.ResponseHeaderTimeout)
	}
}

func TestParseRejectsBadConfig(t *testing.T) {
	tests := map[string]struct{ yaml, want string }{
		"empty file":        {"", "parse config"},
		"no backends":       {"listen: ':80'", "at least one backend"},
		"unknown key":       {"listen_on: x" + oneBackend, "listen_on"},
		"unknown algorithm": {"algorithm: magic" + oneBackend, `unknown algorithm "magic"`},
		"zero timeout":      {"shutdown_timeout: 0s" + oneBackend, "shutdown_timeout"},
		"duplicate id":      {oneBackend + `  - {id: s1, url: "http://127.0.0.1:9002"}`, "duplicate id"},
		"zero weight":       {`backends: [{id: a, url: "http://a:1", weight: 0}]`, "weight must be"},
		"zero threshold":    {"health: {failure_threshold: 0}" + oneBackend, "health.failure_threshold"},
		"slow timeout":      {"health: {timeout: 5s}" + oneBackend, "health.timeout"},
		"relative path":     {"health: {path: healthz}" + oneBackend, "health.path"},
		"negative retries":  {"proxy: {max_retries: -1}" + oneBackend, "max_retries"},
		"unknown kind":      {"provision: {kind: cloud}", "provision.kind"},
		"kind and backends": {"provision: {kind: docker}" + oneBackend, "backends must be empty"},
		"too many servers":  {"provision: {kind: in_process, count: 999}", "provision.count"},
		"image as option":   {"provision: {kind: docker, image: --privileged}", "provision.image"},
		"faults on static":  {"faults: {listen: '127.0.0.1:8081'}" + oneBackend, "faults need"},
		"public faults":     {"{provision: {kind: in_process}, faults: {listen: '0.0.0.0:8081'}}", "loopback"},
		"faults everywhere": {"{provision: {kind: in_process}, faults: {listen: ':8081'}}", "loopback"},
		"autoscale static":  {"autoscale: {enabled: true}" + oneBackend, "autoscale needs provision.kind"},
		"min above max":     {"{provision: {kind: in_process}, autoscale: {enabled: true, min: 7}}", "min <= max"},
		"count outside":     {"{provision: {kind: in_process, count: 1}, autoscale: {enabled: true}}", "provision.count"},
		"would flap":        {"{provision: {kind: in_process}, autoscale: {enabled: true, min: 1, down_in_flight: 5}}", "flap"},
		"p95 crossed":       {"{provision: {kind: in_process}, autoscale: {enabled: true, down_p95: 1s}}", "down_p95"},
		"negative attempt":  {"proxy: {attempt_timeout: -1s}" + oneBackend, "attempt_timeout"},
		"demo on static":    {"admin: {demo: true}" + oneBackend, "admin.demo"},
		"huge demo load":    {"{provision: {kind: in_process}, admin: {demo: true, load_workers: 9999}}", "load_workers"},
		"missing id":        {`backends: [{url: "http://a:1"}]`, "id must not be empty"},
		"bad scheme":        {`backends: [{id: a, url: "ftp://a:1"}]`, "http://"},
		"missing host":      {`backends: [{id: a, url: "http://:9001"}]`, "include a host"},
		"url with path":     {`backends: [{id: a, url: "http://a:1/x"}]`, "only scheme"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestExampleConfigsAreValid(t *testing.T) {
	paths, err := filepath.Glob("../../configs/*.yaml")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no example configs found: %v", err)
	}
	for _, path := range paths {
		if _, err := Load(path); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func TestValidationErrorDoesNotLeakPassword(t *testing.T) {
	_, err := Parse(strings.NewReader(`backends: [{id: a, url: "http://user:hunter2@a:1"}]`))
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("want an error without the password, got %v", err)
	}
}
