package health

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/balancer"
	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/logging/logtest"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

var errDown = errors.New("down")

var testOptions = Options{
	Path: "/healthz", Interval: 2 * time.Second, Timeout: time.Second,
	FailureThreshold: 3, RecoveryThreshold: 2, PassiveFailureThreshold: 5,
}

func newChecker(ids ...string) (*Checker, []*pool.Server, *logtest.Buffer) {
	var servers []*pool.Server
	for _, id := range ids {
		servers = append(servers, &pool.Server{ID: id, URL: &url.URL{}, Weight: 1})
	}
	logs := &logtest.Buffer{}
	c := New(pool.New(&balancer.RoundRobin{}, servers...), logging.New(logs, slog.LevelInfo), testOptions)
	return c, servers, logs
}

func wantState(t *testing.T, s *pool.Server, want pool.State) {
	t.Helper()
	if got := s.State(); got != want {
		t.Fatalf("%s is %v, want %v", s.ID, got, want)
	}
}

func fail(c *Checker, s *pool.Server, n int) {
	for range n {
		c.ReportRequest(s, false)
	}
}

func TestActiveCheckThresholds(t *testing.T) {
	c, s, logs := newChecker("a")
	steps := []struct {
		err  error
		want pool.State
	}{
		{nil, pool.StateHealthy}, // the first pass is enough for a new server
		{errDown, pool.StateHealthy},
		{errDown, pool.StateHealthy},
		{nil, pool.StateHealthy}, // a pass resets the failure streak
		{errDown, pool.StateHealthy},
		{errDown, pool.StateHealthy},
		{errDown, pool.StateUnhealthy}, // three in a row
		{nil, pool.StateUnhealthy},
		{errDown, pool.StateUnhealthy}, // a failure resets the recovery streak
		{nil, pool.StateUnhealthy},
		{nil, pool.StateHealthy}, // two in a row
	}
	for i, step := range steps {
		c.recordCheck(s[0], step.err)
		if got := s[0].State(); got != step.want {
			t.Fatalf("step %d: %v, want %v", i, got, step.want)
		}
	}
	if n := len(logs.Find(logging.EventHealthChanged)); n != 3 {
		t.Errorf("logged %d changes, want 3", n)
	}
}

func TestStartingServerThatFailsNeedsFullRecovery(t *testing.T) {
	c, s, _ := newChecker("a")
	for range 3 {
		c.recordCheck(s[0], errDown)
	}
	c.recordCheck(s[0], nil)
	wantState(t, s[0], pool.StateUnhealthy)
	c.recordCheck(s[0], nil)
	wantState(t, s[0], pool.StateHealthy)
}

func TestPassiveEjectionAndRecovery(t *testing.T) {
	c, s, logs := newChecker("a", "b")
	for range 10 { // a long history of passed checks
		c.recordCheck(s[0], nil)
		c.recordCheck(s[1], nil)
	}
	fail(c, s[0], 4)
	c.ReportRequest(s[0], true) // a success resets the streak
	fail(c, s[0], 4)
	wantState(t, s[0], pool.StateHealthy)
	fail(c, s[0], 1)
	wantState(t, s[0], pool.StateUnhealthy)
	if len(logs.Find(logging.EventHealthChanged, "server_id", "a", "source", "passive")) != 1 {
		t.Error("passive ejection was not logged")
	}

	c.recordCheck(s[0], nil)
	wantState(t, s[0], pool.StateUnhealthy) // the old history does not count
	c.recordCheck(s[0], nil)
	wantState(t, s[0], pool.StateHealthy)
	fail(c, s[0], 4) // the old failures are forgotten too
	wantState(t, s[0], pool.StateHealthy)
}

func TestPassiveChecksKeepTheLastServer(t *testing.T) {
	c, s, logs := newChecker("a", "b")
	c.recordCheck(s[0], nil)
	fail(c, s[0], 50)
	wantState(t, s[0], pool.StateHealthy)
	if n := len(logs.Find(logging.EventEjectionSkipped)); n != 1 {
		t.Errorf("logged %d skipped ejections, want 1", n)
	}

	c.recordCheck(s[1], nil) // now there is another server to use
	fail(c, s[0], 1)
	wantState(t, s[0], pool.StateUnhealthy)
}

// synctest gives this test a fake clock, so 10 seconds pass instantly.
func TestRunChecksOnATimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, s, logs := newChecker("a", "hangs")
		c.probe = func(ctx context.Context, srv *pool.Server) error {
			if srv.ID == "hangs" {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); c.Run(ctx) }()

		time.Sleep(2500 * time.Millisecond) // the first check ran at 2s
		synctest.Wait()
		wantState(t, s[0], pool.StateHealthy)
		wantState(t, s[1], pool.StateStarting)

		time.Sleep(5 * time.Second) // third check at 6s, timing out at 7s
		synctest.Wait()
		wantState(t, s[1], pool.StateUnhealthy)

		time.Sleep(time.Second) // 8.5s: the fourth check is still waiting
		failures := len(logs.Find(logging.EventHealthCheckFailed))
		cancel()
		<-done
		if n := len(logs.Find(logging.EventHealthCheckFailed)); n != failures {
			t.Error("a check stopped by shutdown was counted as a failure")
		}
	})
}

func TestWaitReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, s, logs := newChecker("a")
		tries := 0
		c.probe = func(context.Context, *pool.Server) error {
			if tries++; tries < 4 {
				return errDown
			}
			return nil
		}
		if err := c.WaitReady(t.Context(), s[0]); err != nil {
			t.Fatal(err)
		}
		wantState(t, s[0], pool.StateHealthy)
		if len(logs.Find(logging.EventHealthCheckFailed)) != 0 {
			t.Error("a server that is still starting was logged as failing")
		}

		c.probe = func(context.Context, *pool.Server) error { return errDown }
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := c.WaitReady(ctx, s[0]); err == nil {
			t.Error("a server that never answered was called ready")
		}
	})
}

func TestRemovedServersAreForgotten(t *testing.T) {
	c, s, _ := newChecker("a", "b")
	c.probe = func(context.Context, *pool.Server) error { return nil }
	c.CheckAll(t.Context())
	c.pool.Remove(s[0])
	c.CheckAll(t.Context())
	if len(c.streaks) != 1 {
		t.Errorf("tracking %d servers, want 1", len(c.streaks))
	}
}

func TestHTTPProbe(t *testing.T) {
	for status, pass := range map[int]bool{200: true, 204: true, 302: false, 404: false, 500: false} {
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/healthz" {
				t.Errorf("checked %q, want /healthz", r.URL.Path)
			}
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(status)
		}))
		c, s, _ := newChecker("a")
		s[0].URL, _ = url.Parse(backend.URL)
		if err := c.probe(t.Context(), s[0]); (err == nil) != pass {
			t.Errorf("status %d: err = %v, want pass = %v", status, err, pass)
		}
		backend.Close()
	}
}
