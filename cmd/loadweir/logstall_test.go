package main

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// stallingWriter blocks every write while it is stalled, like a slow disk.
type stallingWriter struct {
	mu sync.Mutex
	to interface{ Write([]byte) (int, error) }
}

func (w *stallingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.to.Write(p)
}

// The log cannot be written for 4 seconds. Clients must not notice.
func TestBlockedLogDoesNotDelayReplies(t *testing.T) {
	var w *stallingWriter
	l := startLBWith(t, "provision: {kind: in_process, count: 2, service_time: 1ms}", func(l *lb) {
		w = &stallingWriter{to: l.logs}
		l.out = w
	})
	var slowest atomic.Int64
	client := &http.Client{Timeout: 10 * time.Second}
	tr := startTraffic(10, func() (*http.Response, error) {
		begin := time.Now()
		res, err := client.Get(l.url)
		for d := int64(time.Since(begin)); ; {
			old := slowest.Load()
			if d <= old || slowest.CompareAndSwap(old, d) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond) // about 1,500 requests per second in total
		return res, err
	})
	time.Sleep(200 * time.Millisecond)
	before := tr.total.Load()
	w.mu.Lock()
	time.Sleep(4 * time.Second)
	during := tr.total.Load() - before
	w.mu.Unlock()
	tr.stop()

	if d := time.Duration(slowest.Load()); d > time.Second {
		t.Errorf("the slowest reply took %v", d.Round(time.Millisecond))
	}
	if during < 100 {
		t.Errorf("only %d requests were sent while the log was blocked", during)
	}
	if n := tr.failed.Load(); n != 0 {
		t.Errorf("%d of %d requests failed", n, tr.total.Load())
	}
	t.Logf("slowest reply %v, %d requests during the stall", time.Duration(slowest.Load()), during)
}
