package proxy

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/logging"
)

// The final timeout is far away, so a quick answer can only come from a retry.
var shortAttempts = Options{DialTimeout: time.Second, ResponseHeaderTimeout: 5 * time.Second,
	AttemptTimeout: 50 * time.Millisecond, MaxRetries: 2}

func TestAttemptTimeout(t *testing.T) {
	var hits atomic.Int64
	after := func(d time.Duration) string {
		return start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = io.Copy(io.Discard, r.Body) // or the server does not notice a canceled request
			select {
			case <-time.After(d):
			case <-r.Context().Done():
			}
			_, _ = io.WriteString(w, "ok")
		})).URL
	}
	fast, slow, frozen := after(0), after(200*time.Millisecond), after(time.Minute)

	tests := map[string]struct {
		method, body string
		backends     []string
		wantHits     int64
		wantReports  string
	}{
		"a frozen server is left for another": {"GET", "", []string{frozen, fast}, 2, "a:failed b:ok"},
		"two frozen servers":                  {"GET", "", []string{frozen, frozen, fast}, 3, "a:failed b:failed c:ok"},
		"the last attempt may be slow":        {"GET", "", []string{frozen, frozen, slow, fast}, 3, "a:failed b:failed c:ok"},
		"a lone slow server is not cut off":   {"GET", "", []string{slow}, 1, "a:ok"},
		"all servers slow, still an answer":   {"GET", "", []string{slow, slow}, 2, "a:failed b:ok"},
		"POST is sent once and may be slow":   {"POST", "x", []string{slow, fast}, 1, "a:ok"},
		"so is POST without a body":           {"POST", "", []string{slow, fast}, 1, "a:ok"},
		"PUT with a body cannot be repeated":  {"PUT", "x", []string{slow, fast}, 1, "a:ok"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			hits.Store(0)
			proxy, logs, _, rep := startProxyWith(t, shortAttempts, tc.backends...)
			req, err := http.NewRequest(tc.method, proxy, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			begin := time.Now()
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if d := time.Since(begin); res.StatusCode != http.StatusOK || d > 3*time.Second {
				t.Errorf("status %d after %v", res.StatusCode, d)
			}
			logs.WaitFor(t, logging.EventRequestCompleted)
			if hits.Load() != tc.wantHits {
				t.Errorf("the servers got %d requests, want %d", hits.Load(), tc.wantHits)
			}
			if got := rep.String(); got != tc.wantReports {
				t.Errorf("reports = %q, want %q", got, tc.wantReports)
			}
		})
	}
}

// A POST to a frozen server fails after the final timeout and is never repeated.
func TestFrozenPostIsNotRetried(t *testing.T) {
	var hits atomic.Int64
	frozen := start(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	})).URL
	opts := shortAttempts
	opts.ResponseHeaderTimeout = 200 * time.Millisecond
	proxy, logs, _, rep := startProxyWith(t, opts, frozen, frozen)
	res, err := http.Post(proxy, "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	line := logs.WaitFor(t, logging.EventRequestCompleted)
	if res.StatusCode != http.StatusGatewayTimeout || hits.Load() != 1 || rep.String() != "a:failed" {
		t.Errorf("status %d, %d requests, reports %q; want 504, 1, a:failed", res.StatusCode, hits.Load(), rep)
	}
	if ms, _ := line["duration_ms"].(float64); ms < 200 {
		t.Errorf("cut off after %v ms, before the final timeout", ms)
	}
}

// The timeout is only for the headers. A long download must not be cut off.
func TestAttemptTimeoutAllowsLongBodies(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range 4 {
			_, _ = io.WriteString(w, "part ")
			_ = http.NewResponseController(w).Flush()
			time.Sleep(40 * time.Millisecond)
		}
	})
	proxy, _, _, _ := startProxyWith(t, shortAttempts, start(t, h).URL, start(t, h).URL)
	if status, body := get(t, proxy); status != http.StatusOK || body != "part part part part " {
		t.Errorf("got %d %q", status, body)
	}
}
