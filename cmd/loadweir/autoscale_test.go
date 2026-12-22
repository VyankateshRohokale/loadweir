package main

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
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
	var total, failed atomic.Int64
	var wg sync.WaitGroup
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 50}}
	// POST is never retried, so a dropped request cannot stay hidden.
	send := func(workers int, quit <-chan struct{}) {
		for range workers {
			wg.Go(func() {
				for {
					select {
					case <-quit:
						return
					default:
					}
					total.Add(1)
					res, err := client.Post(l.url, "text/plain", strings.NewReader("x"))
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
	}
	waitCount := func(event string, n int) {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); len(l.logs.Find(event)) < n; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d %q events, want %d", len(l.logs.Find(event)), event, n)
			}
		}
	}

	background, peak := make(chan struct{}), make(chan struct{})
	send(1, background) // some traffic always continues, also while scaling down
	send(40, peak)
	waitCount("server_added", 4)
	l.logs.WaitFor(t, "scale_blocked")
	close(peak)
	waitCount("server_removed", 3)
	close(background)
	wg.Wait()

	if failed.Load() != 0 {
		t.Errorf("%d of %d requests failed", failed.Load(), total.Load())
	}
	if n := len(l.logs.Find("drain_finished", "cut_off", 0.0)); n != 3 {
		t.Errorf("%d clean drains, want 3", n)
	}
	t.Logf("%d requests, %d failed", total.Load(), failed.Load())
}
