package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/logging"
)

func deadURL() string {
	s := httptest.NewServer(http.NotFoundHandler())
	s.Close()
	return s.URL
}

func TestRetries(t *testing.T) {
	ok := start(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})).URL
	broken := start(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})).URL
	dead := deadURL()

	tests := map[string]struct {
		method, body string
		backends     []string
		wantStatus   int
		wantAttempts float64 // JSON numbers decode to float64
		wantReports  string
	}{
		"GET moves to another server":    {"GET", "", []string{dead, ok}, 200, 2, "a:failed b:ok"},
		"DELETE is idempotent":           {"DELETE", "", []string{dead, ok}, 200, 2, "a:failed b:ok"},
		"POST is never retried":          {"POST", "", []string{dead, ok}, 502, 1, "a:failed"},
		"a body cannot be replayed":      {"PUT", "x", []string{dead, ok}, 502, 1, "a:failed"},
		"a server is not tried twice":    {"GET", "", []string{dead}, 502, 1, "a:failed"},
		"stops at the retry limit":       {"GET", "", []string{dead, dead, dead, ok}, 502, 3, "a:failed b:failed c:failed"},
		"a 500 is an answer, not a miss": {"GET", "", []string{broken, ok}, 500, 1, "a:failed"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			proxy, logs, p, rep := startProxyPool(t, tc.backends...)
			req, err := http.NewRequest(tc.method, proxy, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()

			line := logs.WaitFor(t, logging.EventRequestCompleted)
			if res.StatusCode != tc.wantStatus || line["attempts"] != tc.wantAttempts {
				t.Errorf("status %d after %v attempts, want %d after %v",
					res.StatusCode, line["attempts"], tc.wantStatus, tc.wantAttempts)
			}
			if got := rep.String(); got != tc.wantReports {
				t.Errorf("reports = %q, want %q", got, tc.wantReports)
			}
			if n := len(logs.Find(logging.EventRetry)); n != int(tc.wantAttempts)-1 {
				t.Errorf("logged %d retries, want %v", n, tc.wantAttempts-1)
			}
			for _, s := range p.Servers() {
				if s.InFlight() != 0 {
					t.Errorf("%s still has %d in flight", s.ID, s.InFlight())
				}
			}
		})
	}
}

// Blaming a server for its client leaving would let one bad client take
// healthy servers out of service.
func TestClientLeavingIsNotReported(t *testing.T) {
	for name, sendPart := range map[string]bool{"before the response": false, "during the body": true} {
		t.Run(name, func(t *testing.T) {
			arrived := make(chan struct{})
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if sendPart {
					_, _ = io.WriteString(w, "part")
					_ = http.NewResponseController(w).Flush()
				}
				close(arrived)
				<-r.Context().Done()
			})
			proxy, logs, _, rep := startProxyWith(t, Options{DialTimeout: time.Second,
				ResponseHeaderTimeout: 5 * time.Second, AttemptTimeout: 2 * time.Second, MaxRetries: 2}, start(t, h).URL, start(t, h).URL)

			ctx, cancel := context.WithCancel(t.Context())
			go func() { <-arrived; cancel() }()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, proxy, nil)
			if res, err := http.DefaultClient.Do(req); err == nil {
				_, _ = io.Copy(io.Discard, res.Body)
				_ = res.Body.Close()
			}

			if line := logs.WaitFor(t, logging.EventRequestCompleted); line["attempts"] != 1.0 {
				t.Errorf("attempts = %v, want 1", line["attempts"])
			}
			if got := rep.String(); got != "" {
				t.Errorf("reports = %q, want none", got)
			}
		})
	}
}

func TestServerDyingMidBodyIsReported(t *testing.T) {
	proxy, logs, _, rep := startProxyPool(t, start(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "part")
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	})).URL)
	if res, err := http.Get(proxy); err == nil {
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
	}
	logs.WaitFor(t, logging.EventRequestCompleted, "aborted_by", "server")
	if got := rep.String(); got != "a:failed" {
		t.Errorf("reports = %q, want a:failed", got)
	}
}
