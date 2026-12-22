package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// Load rises and falls. The servers must follow, and no request may be lost.
func TestAutoscalingUnderLoad(t *testing.T) {
	l := startLB(t, `
algorithm: least_connections
health: {interval: 200ms, timeout: 200ms}
provision: {kind: in_process, count: 1, service_time: 20ms, max_concurrent: 5}
autoscale:
  {enabled: true, min: 1, max: 4, interval: 50ms, window: 1s, up_in_flight: 6, down_in_flight: 2.5,
   up_cooldown: 100ms, down_cooldown: 300ms}
`)
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 50}}
	// POST is never retried, so a dropped request cannot stay hidden.
	post := func() (*http.Response, error) { return client.Post(l.url, "text/plain", strings.NewReader("x")) }
	waitCount := func(event string, n int) {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); len(l.logs.Find(event)) < n; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d %q events, want %d", len(l.logs.Find(event)), event, n)
			}
		}
	}

	background := startTraffic(1, post) // continues while scaling down
	peak := startTraffic(40, post)
	waitCount("server_added", 4)
	l.logs.WaitFor(t, "scale_blocked")
	peak.stop()
	waitCount("server_removed", 3)
	background.stop()

	total, failed := background.total.Load()+peak.total.Load(), background.failed.Load()+peak.failed.Load()
	if failed != 0 {
		t.Errorf("%d of %d requests failed", failed, total)
	}
	if n := len(l.logs.Find("drain_finished", "cut_off", 0.0)); n != 3 {
		t.Errorf("%d clean drains, want 3", n)
	}
	t.Logf("%d requests, %d failed", total, failed)
}
