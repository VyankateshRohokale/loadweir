// Package health decides which servers are fit to receive requests.
//
// Active checks probe every server on a timer. Passive checks watch how real
// requests turn out, which notices trouble sooner when there is traffic. Only
// active checks can bring a server back, because it then gets no requests.
package health

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// Options configures a Checker. All thresholds count results in a row.
type Options struct {
	Path                    string
	Interval                time.Duration
	Timeout                 time.Duration
	FailureThreshold        int // failed checks before a server is unhealthy
	RecoveryThreshold       int // passed checks before it is healthy again
	PassiveFailureThreshold int // failed requests before it is unhealthy
}

// streaks counts results in a row for one server.
type streaks struct {
	checksPassed   int
	checksFailed   int
	requestsFailed int
}

// Checker updates server states in a pool.
type Checker struct {
	pool  *pool.Pool
	log   *slog.Logger
	opts  Options
	probe func(context.Context, *pool.Server) error // replaced in tests

	mu      sync.Mutex // guards streaks
	streaks map[*pool.Server]*streaks
}

// New returns a Checker for the servers in p.
func New(p *pool.Pool, log *slog.Logger, opts Options) *Checker {
	client := &http.Client{
		// A new connection each time also proves the server still accepts them.
		Transport: &http.Transport{DisableKeepAlives: true},
		// A redirect is not a pass, and following it could leave the server.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Checker{
		pool:    p,
		log:     log,
		opts:    opts,
		streaks: make(map[*pool.Server]*streaks),
		probe: func(ctx context.Context, s *pool.Server) error {
			return httpProbe(ctx, client, s.URL.JoinPath(opts.Path).String())
		},
	}
}

func httpProbe(ctx context.Context, client *http.Client, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("health check returned status %d", res.StatusCode)
	}
	return nil
}

// Run checks every server once per interval until ctx is canceled.
func (c *Checker) Run(ctx context.Context) {
	ticker := time.NewTicker(c.opts.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.CheckAll(ctx)
		}
	}
}

// CheckAll checks all servers at the same time and waits for the results, so a
// slow server cannot delay the checks of the others.
func (c *Checker) CheckAll(ctx context.Context) {
	servers := c.pool.Servers()
	c.forgetRemoved(servers)

	var wg sync.WaitGroup
	for _, s := range servers {
		if s.State() == pool.StateDraining {
			continue // it is leaving whatever the result
		}
		wg.Go(func() {
			probeCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
			defer cancel()
			err := c.probe(probeCtx, s)
			if ctx.Err() == nil { // we are shutting down, so it proves nothing
				c.recordCheck(s, err)
			}
		})
	}
	wg.Wait()
}

// WaitReady checks a new server often until it passes, so that it can start work
// without waiting for the next regular check. It fails when ctx ends.
func (c *Checker) WaitReady(ctx context.Context, s *pool.Server) error {
	for {
		probeCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
		err := c.probe(probeCtx, s)
		cancel()
		if err == nil {
			c.recordCheck(s, nil)
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("server %s did not become ready: %w", s.ID, err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// forgetRemoved drops the counters of servers that have left the pool.
func (c *Checker) forgetRemoved(current []*pool.Server) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.streaks, func(s *pool.Server, _ *streaks) bool {
		return !slices.Contains(current, s)
	})
}

// recordCheck updates s after one active check. A nil err is a pass.
func (c *Checker) recordCheck(s *pool.Server, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k, from := c.streaksFor(s), s.State()

	if err != nil {
		k.checksPassed = 0
		k.checksFailed++
		c.log.Warn(logging.EventHealthCheckFailed,
			"server_id", s.ID, "failures", k.checksFailed, "error", err.Error())
		if k.checksFailed >= c.opts.FailureThreshold && c.pool.MarkUnhealthy(s) {
			c.logChange(s, from, "active", err.Error())
		}
		return
	}

	k.checksFailed = 0
	k.checksPassed++
	needed := c.opts.RecoveryThreshold
	if from == pool.StateStarting {
		needed = 1 // a new server has not failed, so it has nothing to prove
	}
	if k.checksPassed >= needed && c.pool.MarkHealthy(s) {
		k.requestsFailed = 0
		c.logChange(s, from, "active", "health checks passed")
	}
}

// ReportRequest updates s after a real request, which is the passive check.
func (c *Checker) ReportRequest(s *pool.Server, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k, from := c.streaksFor(s), s.State()

	if ok {
		k.requestsFailed = 0
		return
	}
	k.requestsFailed++
	if from != pool.StateHealthy || k.requestsFailed < c.opts.PassiveFailureThreshold {
		return
	}
	if c.pool.Eject(s) {
		// Old passes must not count towards recovery, or one more would do.
		k.checksPassed = 0
		c.logChange(s, from, "passive", fmt.Sprintf("%d requests failed in a row", k.requestsFailed))
	} else if k.requestsFailed == c.opts.PassiveFailureThreshold {
		c.log.Warn(logging.EventEjectionSkipped, "server_id", s.ID, "reason", "last healthy server")
	}
}

// streaksFor returns the counters for s. The caller must hold the lock.
func (c *Checker) streaksFor(s *pool.Server) *streaks {
	k, ok := c.streaks[s]
	if !ok {
		k = &streaks{}
		c.streaks[s] = k
	}
	return k
}

func (c *Checker) logChange(s *pool.Server, from pool.State, source, reason string) {
	c.log.Warn(logging.EventHealthChanged, "server_id", s.ID,
		"from", from.String(), "to", s.State().String(), "source", source, "reason", reason)
}
