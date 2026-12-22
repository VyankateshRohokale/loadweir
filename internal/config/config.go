// Package config loads and validates the load balancer's YAML config file.
package config

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/VyankateshRohokale/loadweir/internal/balancer"
)

// These limits only exist to catch typing mistakes.
const (
	maxWeight  = 1000
	maxRetries = 10
	maxServers = 50
)

// Values of provision.kind.
const (
	KindStatic    = "static"     // use the servers listed under backends
	KindInProcess = "in_process" // run demo servers inside this program
	KindDocker    = "docker"     // run demo servers in Docker containers
)

// Config is the whole config file.
type Config struct {
	Listen          string        `yaml:"listen"`
	Algorithm       string        `yaml:"algorithm"`
	LogLevel        slog.Level    `yaml:"log_level"`
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
	Proxy           Proxy         `yaml:"proxy"`
	Health          Health        `yaml:"health"`
	Provision       Provision     `yaml:"provision"`
	Autoscale       Autoscale     `yaml:"autoscale"`
	Admin           Admin         `yaml:"admin"`
	Faults          Faults        `yaml:"faults"`
	Backends        []Backend     `yaml:"backends"` // only for kind: static
}

// Provision says where servers come from and how they are started and stopped.
type Provision struct {
	Kind          string        `yaml:"kind"`
	Count         int           `yaml:"count"`
	StartTimeout  time.Duration `yaml:"start_timeout"`
	DrainTimeout  time.Duration `yaml:"drain_timeout"`
	Image         string        `yaml:"image"`          // only for kind: docker
	ServiceTime   time.Duration `yaml:"service_time"`   // simulated work per request
	MaxConcurrent int           `yaml:"max_concurrent"` // simulated capacity per server
}

// Autoscale holds the scaling rules, explained in package autoscale.
type Autoscale struct {
	Enabled      bool          `yaml:"enabled"`
	Min          int           `yaml:"min"`
	Max          int           `yaml:"max"`
	Interval     time.Duration `yaml:"interval"`
	Window       time.Duration `yaml:"window"`
	MinSamples   int           `yaml:"min_samples"`
	UpInFlight   float64       `yaml:"up_in_flight"`
	DownInFlight float64       `yaml:"down_in_flight"`
	UpP95        time.Duration `yaml:"up_p95"`
	DownP95      time.Duration `yaml:"down_p95"`
	UpCooldown   time.Duration `yaml:"up_cooldown"`
	DownCooldown time.Duration `yaml:"down_cooldown"`
	ReplaceAfter time.Duration `yaml:"replace_after"`
}

// Admin configures the dashboard, /metrics and the admin actions. The token for
// admin actions is a secret, so it comes from the environment and not from here.
type Admin struct {
	// Listen is a separate address, so that it can stay private. If it is empty,
	// everything is served under /_loadweir/ on the main address instead, for
	// hosts that allow only one port.
	Listen       string        `yaml:"listen"`
	Demo         bool          `yaml:"demo"` // buttons that any visitor may use
	LoadWorkers  int           `yaml:"load_workers"`
	LoadDuration time.Duration `yaml:"load_duration"`
}

// Faults configures fault injection for local experiments. It is off unless
// Listen is set, and Listen must be an address that only this machine can reach.
type Faults struct {
	Listen string `yaml:"listen"`
	Record string `yaml:"record"` // file that lists what was injected
}

// Health configures active checks (interval, timeout, path, thresholds) and
// passive checks (passive_failure_threshold). Thresholds count results in a row.
type Health struct {
	Path                    string        `yaml:"path"`
	Interval                time.Duration `yaml:"interval"`
	Timeout                 time.Duration `yaml:"timeout"`
	FailureThreshold        int           `yaml:"failure_threshold"`
	RecoveryThreshold       int           `yaml:"recovery_threshold"`
	PassiveFailureThreshold int           `yaml:"passive_failure_threshold"`
}

// Proxy holds the settings used when sending requests to backends.
type Proxy struct {
	DialTimeout           time.Duration `yaml:"dial_timeout"`
	ResponseHeaderTimeout time.Duration `yaml:"response_header_timeout"`
	// AttemptTimeout is a shorter wait for response headers, used only while
	// another server can still be tried; 0 disables it.
	AttemptTimeout time.Duration `yaml:"attempt_timeout"`
	// MaxRetries is how many other servers to try after the first; 0 disables.
	MaxRetries int `yaml:"max_retries"`
}

// Backend is one server that receives traffic.
type Backend struct {
	ID  string `yaml:"id"`
	URL string `yaml:"url"`
	// Weight is a pointer so that "not set" (nil, meaning 1) can be told apart
	// from an explicit 0, which is a mistake worth reporting.
	Weight *int `yaml:"weight"`
}

// Default returns the values used for anything the file leaves out.
func Default() Config {
	return Config{
		Listen:          "127.0.0.1:8080",
		Algorithm:       balancer.NameRoundRobin,
		LogLevel:        slog.LevelInfo,
		ShutdownTimeout: 10 * time.Second,
		Proxy: Proxy{
			DialTimeout:           2 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
			AttemptTimeout:        2 * time.Second,
			MaxRetries:            2,
		},
		Health: Health{
			Path:                    "/healthz",
			Interval:                2 * time.Second,
			Timeout:                 time.Second,
			FailureThreshold:        3,
			RecoveryThreshold:       2,
			PassiveFailureThreshold: 5,
		},
		Provision: Provision{
			Kind:          KindStatic,
			Count:         3,
			StartTimeout:  10 * time.Second,
			DrainTimeout:  30 * time.Second,
			Image:         "loadweir-demo",
			ServiceTime:   20 * time.Millisecond,
			MaxConcurrent: 10,
		},
		Autoscale: Autoscale{
			Min:          2,
			Max:          6,
			Interval:     time.Second,
			Window:       10 * time.Second,
			MinSamples:   20,
			UpInFlight:   8,
			DownInFlight: 3,
			UpP95:        200 * time.Millisecond,
			DownP95:      100 * time.Millisecond,
			UpCooldown:   5 * time.Second,
			DownCooldown: 30 * time.Second,
			ReplaceAfter: 10 * time.Second,
		},
		Admin: Admin{
			Listen:       "127.0.0.1:9090",
			LoadWorkers:  40,
			LoadDuration: 20 * time.Second,
		},
		Faults: Faults{Record: "faults.jsonl"},
	}
}

// Load reads and validates the config file at path.
func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("open config: %w", err)
	}
	defer func() { _ = f.Close() }() // read-only, so a close error loses nothing

	return Parse(f)
}

// Parse reads and validates config from r. Unknown keys are an error, so a
// typo cannot silently leave a default in place.
func Parse(r io.Reader) (Config, error) {
	cfg := Default()
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}
	for i := range cfg.Backends {
		if cfg.Backends[i].Weight == nil {
			cfg.Backends[i].Weight = new(1)
		}
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("invalid config: %w", err)
	}
	return cfg, nil
}

// Validate reports every problem at once rather than stopping at the first.
func (c Config) Validate() error {
	var errs []error
	if c.Listen == "" {
		errs = append(errs, errors.New("listen must not be empty"))
	}
	if _, err := balancer.New(c.Algorithm); err != nil {
		errs = append(errs, err)
	}
	for name, d := range map[string]time.Duration{
		"shutdown_timeout":              c.ShutdownTimeout,
		"proxy.dial_timeout":            c.Proxy.DialTimeout,
		"proxy.response_header_timeout": c.Proxy.ResponseHeaderTimeout,
		"health.interval":               c.Health.Interval,
		"health.timeout":                c.Health.Timeout,
		"provision.start_timeout":       c.Provision.StartTimeout,
		"provision.drain_timeout":       c.Provision.DrainTimeout,
	} {
		if d <= 0 {
			errs = append(errs, fmt.Errorf("%s must be greater than zero", name))
		}
	}
	for name, n := range map[string]int{
		"health.failure_threshold":         c.Health.FailureThreshold,
		"health.recovery_threshold":        c.Health.RecoveryThreshold,
		"health.passive_failure_threshold": c.Health.PassiveFailureThreshold,
	} {
		if n < 1 {
			errs = append(errs, fmt.Errorf("%s must be at least 1", name))
		}
	}
	if c.Health.Timeout > c.Health.Interval {
		errs = append(errs, errors.New("health.timeout must not be longer than health.interval"))
	}
	if !strings.HasPrefix(c.Health.Path, "/") {
		errs = append(errs, errors.New("health.path must start with /"))
	}
	if c.Proxy.AttemptTimeout < 0 {
		errs = append(errs, errors.New("proxy.attempt_timeout must not be negative"))
	}
	if c.Proxy.MaxRetries < 0 || c.Proxy.MaxRetries > maxRetries {
		errs = append(errs, fmt.Errorf("proxy.max_retries must be between 0 and %d", maxRetries))
	}
	errs = append(errs, c.validateProvision()...)
	errs = append(errs, c.validateAutoscale()...)
	if err := c.validateAdmin(); err != nil {
		errs = append(errs, err)
	}
	if err := c.validateFaults(); err != nil {
		errs = append(errs, err)
	}

	seen := make(map[string]bool)
	for i, b := range c.Backends {
		if b.ID == "" {
			errs = append(errs, fmt.Errorf("backends[%d]: id must not be empty", i))
		} else if seen[b.ID] {
			errs = append(errs, fmt.Errorf("backends[%d]: duplicate id %q", i, b.ID))
		}
		seen[b.ID] = true

		if b.Weight != nil && (*b.Weight < 1 || *b.Weight > maxWeight) {
			errs = append(errs, fmt.Errorf("backends[%d]: weight must be between 1 and %d", i, maxWeight))
		}
		if err := validateURL(b.URL); err != nil {
			errs = append(errs, fmt.Errorf("backends[%d]: %w", i, err))
		}
	}
	return errors.Join(errs...)
}

func (c Config) validateProvision() []error {
	var errs []error
	p := c.Provision
	switch p.Kind {
	case KindStatic:
		if len(c.Backends) == 0 {
			errs = append(errs, errors.New("at least one backend is required when provision.kind is static"))
		}
		return errs
	case KindInProcess, KindDocker:
	default:
		return []error{fmt.Errorf("unknown provision.kind %q (want %s, %s or %s)",
			p.Kind, KindStatic, KindInProcess, KindDocker)}
	}
	if len(c.Backends) > 0 {
		errs = append(errs, fmt.Errorf("backends must be empty when provision.kind is %s", p.Kind))
	}
	if p.Count < 1 || p.Count > maxServers {
		errs = append(errs, fmt.Errorf("provision.count must be between 1 and %d", maxServers))
	}
	if p.ServiceTime < 0 {
		errs = append(errs, errors.New("provision.service_time must not be negative"))
	}
	if p.MaxConcurrent < 1 {
		errs = append(errs, errors.New("provision.max_concurrent must be at least 1"))
	}
	// The image is a docker argument, so a leading dash would act as an option.
	if p.Kind == KindDocker && (p.Image == "" || strings.HasPrefix(p.Image, "-")) {
		errs = append(errs, errors.New("provision.image is not a valid image name"))
	}
	return errs
}

func (c Config) validateAutoscale() []error {
	a := c.Autoscale
	if !a.Enabled {
		return nil
	}
	if c.Provision.Kind == KindStatic {
		return []error{errors.New("autoscale needs provision.kind in_process or docker")}
	}
	var errs []error
	if a.Min < 1 || a.Max < a.Min || a.Max > maxServers {
		errs = append(errs, fmt.Errorf("autoscale needs 1 <= min <= max <= %d", maxServers))
	} else {
		if c.Provision.Count < a.Min || c.Provision.Count > a.Max {
			errs = append(errs, errors.New("provision.count must be between autoscale.min and autoscale.max"))
		}
		// Going from min+1 servers to min gives each one more work. If that
		// reached the up threshold, the server would be added straight back.
		after := a.DownInFlight * float64(a.Min+1) / float64(a.Min)
		if !(a.DownInFlight > 0 && after < a.UpInFlight) {
			errs = append(errs, errors.New("autoscale.down_in_flight must be above 0 and, times (min+1)/min, below up_in_flight, or the count would flap"))
		}
	}
	if a.DownP95 <= 0 || a.DownP95 >= a.UpP95 {
		errs = append(errs, errors.New("autoscale.down_p95 must be above 0 and below up_p95"))
	}
	if a.Interval < 10*time.Millisecond || a.Window < a.Interval {
		errs = append(errs, errors.New("autoscale.interval must be at least 10ms and not above autoscale.window"))
	}
	if a.MinSamples < 1 || a.UpCooldown < 0 || a.DownCooldown < 0 || a.ReplaceAfter <= 0 {
		errs = append(errs, errors.New("autoscale needs min_samples and replace_after above 0, and no negative cooldowns"))
	}
	return errs
}

func (c Config) validateAdmin() error {
	a := c.Admin
	if !a.Demo {
		return nil
	}
	if c.Provision.Kind == KindStatic {
		return errors.New("admin.demo needs provision.kind in_process or docker")
	}
	if a.LoadWorkers < 1 || a.LoadWorkers > 500 || a.LoadDuration <= 0 || a.LoadDuration > 5*time.Minute {
		return errors.New("admin.load_workers must be between 1 and 500, and admin.load_duration at most 5m")
	}
	return nil
}

func (c Config) validateFaults() error {
	if c.Faults.Listen == "" {
		return nil
	}
	if c.Provision.Kind == KindStatic {
		return errors.New("faults need provision.kind in_process or docker")
	}
	if c.Faults.Record == "" {
		return errors.New("faults.record must not be empty")
	}
	addr, err := netip.ParseAddrPort(c.Faults.Listen)
	if err != nil || !addr.Addr().IsLoopback() {
		return errors.New("faults.listen must be a loopback address such as 127.0.0.1:8081")
	}
	return nil
}

// validateURL accepts only scheme://host[:port]. The error never repeats the
// URL, because a rejected one may contain a password.
func validateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("url is not valid")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("url must start with http:// or https://")
	}
	if u.Hostname() == "" {
		return errors.New("url must include a host")
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("url must be only scheme://host:port")
	}
	return nil
}
