package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/logging/logtest"
)

// lb is a real load balancer running inside the test.
type lb struct {
	url     string
	logs    *logtest.Buffer
	stop    context.CancelFunc
	stopped chan error
}

// adminFor gives the admin server a free port unless yaml configures it.
func adminFor(yaml string) string {
	if strings.Contains(yaml, "admin:") {
		return ""
	}
	return "\nadmin: {listen: '127.0.0.1:0'}\n"
}

func startLB(t *testing.T, yaml string) *lb {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("listen: 127.0.0.1:0\n"+yaml+adminFor(yaml)), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	l := &lb{logs: &logtest.Buffer{}, stop: cancel, stopped: make(chan error, 1)}
	go func() { l.stopped <- run(ctx, path, l.logs) }()
	l.url = fmt.Sprintf("http://%v/", l.logs.WaitFor(t, "started")["address"])
	return l
}

// backend is a server that can be killed and started again on the same port.
type backend struct {
	addr   string
	served atomic.Int64
	srv    *httptest.Server
}

func (b *backend) start(t *testing.T) {
	t.Helper()
	addr := b.addr
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	b.addr = ln.Addr().String()
	b.srv = &httptest.Server{Listener: ln, Config: &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/healthz" {
				return
			}
			b.served.Add(1)
			time.Sleep(2 * time.Millisecond)
			_, _ = io.WriteString(w, "ok")
		}),
	}}
	b.srv.Start()
}

// kill drops every open connection at once, like a crash.
func (b *backend) kill() {
	_ = b.srv.Listener.Close()
	b.srv.CloseClientConnections()
	b.srv.Close()
}

// A server dies under load and later comes back. Clients must never notice.
func TestServerDiesAndRecoversUnderLoad(t *testing.T) {
	servers := map[string]*backend{"a": {}, "b": {}, "c": {}}
	yaml := `
health: {interval: 100ms, timeout: 100ms, failure_threshold: 2, recovery_threshold: 2}
backends:
`
	for id, b := range servers {
		b.start(t)
		yaml += fmt.Sprintf("  - {id: %s, url: \"http://%s\"}\n", id, b.addr)
	}
	t.Cleanup(func() {
		for _, b := range servers {
			b.kill()
		}
	})
	l := startLB(t, yaml)

	var total, failed atomic.Int64
	quit := make(chan struct{})
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for {
				select {
				case <-quit:
					return
				default:
				}
				total.Add(1)
				res, err := http.Get(l.url)
				if err != nil {
					failed.Add(1)
					continue
				}
				_, err = io.Copy(io.Discard, res.Body)
				_ = res.Body.Close()
				if err != nil || res.StatusCode != http.StatusOK {
					failed.Add(1)
				}
			}
		})
	}

	time.Sleep(100 * time.Millisecond)
	b := servers["b"]
	b.kill()
	l.logs.WaitFor(t, "health_changed", "server_id", "b", "to", "unhealthy")
	b.start(t)
	l.logs.WaitFor(t, "health_changed", "server_id", "b", "from", "unhealthy", "to", "healthy")
	before := b.served.Load()
	time.Sleep(200 * time.Millisecond)
	close(quit)
	wg.Wait()

	if b.served.Load() == before {
		t.Error("the recovered server got no requests")
	}
	if len(l.logs.Find("retry", "from_server", "b")) == 0 {
		t.Error("nothing was retried, so this test did not cover the failure")
	}
	if failed.Load() != 0 {
		t.Errorf("%d of %d requests failed", failed.Load(), total.Load())
	}
	t.Logf("%d requests, %d failed, %d retried", total.Load(), failed.Load(), len(l.logs.Find("retry")))
}

// Faults must work, be recorded, and leave no hint in the log beyond their
// symptoms, because the incident investigator is tested on those logs.
func TestFaultInjectionStaysOutOfTheLog(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // find a free port
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	record := filepath.Join(t.TempDir(), "record.jsonl")
	l := startLB(t, fmt.Sprintf(`
health: {interval: 100ms, timeout: 100ms, failure_threshold: 2}
provision: {kind: in_process, count: 2, service_time: 1ms}
faults: {listen: %q, record: %q}
`, addr, record))

	inject := func(body string) {
		t.Helper()
		res, err := http.Post("http://"+addr+"/faults", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", res.StatusCode)
		}
	}
	get := func() {
		if res, err := http.Get(l.url); err == nil {
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
		}
	}
	inject(`{"server_id":"s1","delay_ms":20,"error_rate":1}`)
	for range 2 {
		get()
	}
	l.logs.WaitFor(t, "request_completed", "server_id", "s1", "status", 500.0)
	inject(`{"server_id":"s2","kill":true}`)
	l.logs.WaitFor(t, "health_changed", "server_id", "s2", "to", "unhealthy")
	l.stop()
	if err := <-l.stopped; err != nil {
		t.Errorf("run returned %v", err)
	}

	for _, word := range []string{"fault", "kill", "inject", "delay"} {
		if strings.Contains(strings.ToLower(l.logs.String()), word) {
			t.Errorf("the log contains %q:\n%s", word, l.logs)
		}
	}
	data, err := os.ReadFile(record)
	if err != nil || strings.Count(string(data), "\n") != 2 {
		t.Errorf("record = %q, %v, want 2 lines", data, err)
	}
	if n := len(l.logs.Find("server_removed")); n != 2 {
		t.Errorf("%d servers cleaned up on exit, want 2", n)
	}
}

// Shutdown must let a request that is already running finish.
func TestShutdownFinishesInFlightRequest(t *testing.T) {
	arrived, release := make(chan struct{}), make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			return
		}
		close(arrived)
		<-release
		_, _ = io.WriteString(w, "done")
	}))
	t.Cleanup(slow.Close)
	l := startLB(t, fmt.Sprintf("backends: [{id: a, url: %q}]", slow.URL))

	reply := make(chan string, 1)
	go func() {
		res, err := http.Get(l.url)
		if err != nil {
			reply <- err.Error()
			return
		}
		defer func() { _ = res.Body.Close() }()
		body, _ := io.ReadAll(res.Body)
		reply <- string(body)
	}()

	<-arrived
	l.stop()
	l.logs.WaitFor(t, "shutting_down")
	select {
	case err := <-l.stopped:
		t.Fatalf("stopped while a request was still running: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)

	if got := <-reply; got != "done" {
		t.Errorf("in-flight request got %q, want done", got)
	}
	if err := <-l.stopped; err != nil {
		t.Errorf("run returned %v", err)
	}
}
