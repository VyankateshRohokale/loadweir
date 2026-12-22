package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// traffic sends requests in the background and counts the ones that fail.
type traffic struct {
	total, failed atomic.Int64
	quit          chan struct{}
	wg            sync.WaitGroup
}

func startTraffic(workers int, send func() (*http.Response, error)) *traffic {
	tr := &traffic{quit: make(chan struct{})}
	for range workers {
		tr.wg.Go(func() {
			for {
				select {
				case <-tr.quit:
					return
				default:
				}
				tr.total.Add(1)
				if !succeeds(send) {
					tr.failed.Add(1)
				}
			}
		})
	}
	return tr
}

func succeeds(send func() (*http.Response, error)) bool {
	res, err := send()
	if err != nil {
		return false
	}
	_, err = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	return err == nil && res.StatusCode == http.StatusOK
}

func (tr *traffic) stop() {
	close(tr.quit)
	tr.wg.Wait()
}

// The autoscaler replaces a crashed server while clients keep sending.
func TestKilledServerIsReplacedUnderLoad(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // find a free port
	if err != nil {
		t.Fatal(err)
	}
	faults := ln.Addr().String()
	_ = ln.Close()
	l := startLB(t, fmt.Sprintf(`
algorithm: least_connections
health: {interval: 100ms, timeout: 100ms, failure_threshold: 2}
provision: {kind: in_process, count: 2, service_time: 2ms}
autoscale: {enabled: true, min: 2, max: 3, interval: 50ms, up_in_flight: 500, up_p95: 5s, down_in_flight: 1, replace_after: 200ms}
faults: {listen: %q, record: %q}
`, faults, filepath.Join(t.TempDir(), "record.jsonl")))

	tr := startTraffic(20, func() (*http.Response, error) { return http.Get(l.url) })
	l.logs.WaitFor(t, "request_completed", "server_id", "s1")
	res, err := http.Post("http://"+faults+"/faults", "application/json", strings.NewReader(`{"server_id":"s1","kill":true}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	l.logs.WaitFor(t, "server_removed", "server_id", "s1")
	l.logs.WaitFor(t, "request_completed", "server_id", "s3", "status", 200.0)
	tr.stop()

	if len(l.logs.Find("retry", "from_server", "s1")) == 0 {
		t.Error("nothing was retried, so this test did not cover the failure")
	}
	if n := tr.failed.Load(); n != 0 {
		t.Errorf("%d of %d requests failed", n, tr.total.Load())
	}
	t.Logf("%d requests, %d failed", tr.total.Load(), tr.failed.Load())
}

// With every server down, clients must get a quick error and not hang. Service
// must resume by itself when the servers come back.
func TestTotalOutageAndRecovery(t *testing.T) {
	a, b := &backend{}, &backend{}
	a.start(t)
	b.start(t)
	l := startLB(t, fmt.Sprintf(`
health: {interval: 50ms, timeout: 50ms, failure_threshold: 2, recovery_threshold: 2}
backends: [{id: a, url: "http://%s"}, {id: b, url: "http://%s"}]
`, a.addr, b.addr))
	a.kill()
	b.kill()
	l.logs.WaitFor(t, "health_changed", "server_id", "a", "to", "unhealthy")
	l.logs.WaitFor(t, "health_changed", "server_id", "b", "to", "unhealthy")

	begin := time.Now()
	if status, _ := fetch(t, "GET", l.url, ""); status != http.StatusServiceUnavailable {
		t.Errorf("status = %d during the outage, want 503", status)
	}
	if d := time.Since(begin); d > time.Second {
		t.Errorf("the error took %v", d)
	}

	a.start(t)
	b.start(t)
	t.Cleanup(a.kill)
	t.Cleanup(b.kill)
	l.logs.WaitFor(t, "health_changed", "server_id", "a", "from", "unhealthy", "to", "healthy")
	l.logs.WaitFor(t, "health_changed", "server_id", "b", "from", "unhealthy", "to", "healthy")
	for range 10 {
		if status, _ := fetch(t, "GET", l.url, ""); status != http.StatusOK {
			t.Errorf("status = %d after the recovery, want 200", status)
		}
	}
}
