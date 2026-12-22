// Package autoscale changes the number of servers to match the load.
//
// Decide holds the rules and is a pure function. Scaler measures, asks Decide,
// and carries out the answer.
package autoscale

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// samplesPerDecision is how often in-flight requests are counted between two
// decisions. One reading can be far off by chance; the average is steadier.
const samplesPerDecision = 10

// Fleet starts and removes servers.
type Fleet interface {
	Add(ctx context.Context) (*pool.Server, error)
	Remove(ctx context.Context, s *pool.Server) error
}

// Scaler runs the autoscaling loop. The loop goroutine alone uses the fields
// after "loop state", so they need no lock. Slow work happens in other
// goroutines, which send their result back over a channel.
type Scaler struct {
	pool    *pool.Pool
	fleet   Fleet
	latency *Latency
	log     *slog.Logger
	opts    Options

	wg       sync.WaitGroup
	stopLoop context.CancelFunc
	stopWork context.CancelFunc
	added    chan error // the result of each fleet.Add

	// loop state
	pending        int
	blocked        bool
	lastChange     time.Time
	quietSince     time.Time // the load has been low since then
	retryAt        time.Time // after a failed start, wait until then
	unhealthySince map[*pool.Server]time.Time
}

// New returns a Scaler. Call Start to run it.
func New(p *pool.Pool, f Fleet, l *Latency, log *slog.Logger, opts Options) *Scaler {
	return &Scaler{pool: p, fleet: f, latency: l, log: log, opts: opts,
		added: make(chan error), unhealthySince: make(map[*pool.Server]time.Time)}
}

// Start runs the loop in the background until ctx ends or Close is called.
func (s *Scaler) Start(ctx context.Context) {
	loopCtx, stopLoop := context.WithCancel(ctx)
	// When ctx ends the load balancer still finishes its current requests, and
	// some may be on a draining server. So removals must not stop with ctx.
	workCtx, stopWork := context.WithCancel(context.WithoutCancel(ctx))
	s.stopLoop, s.stopWork = stopLoop, stopWork
	s.wg.Go(func() { s.loop(loopCtx, workCtx) })
}

// Close stops the loop, ends any drains, and waits until all work is finished.
// Call it after the last request is done.
func (s *Scaler) Close() {
	s.stopLoop()
	s.stopWork()
	s.wg.Wait()
}

func (s *Scaler) loop(ctx, workCtx context.Context) {
	s.lastChange = time.Now()
	s.quietSince = s.lastChange
	ticker := time.NewTicker(s.opts.Interval / samplesPerDecision)
	defer ticker.Stop()

	var inFlight int64
	samples := 0
	for {
		select {
		case <-ctx.Done():
			return
		case err := <-s.added:
			s.finishAdd(err)
		case <-ticker.C:
			for _, srv := range s.pool.Servers() {
				if srv.State() == pool.StateHealthy {
					inFlight += srv.InFlight()
				}
			}
			if samples++; samples == samplesPerDecision {
				s.step(ctx, workCtx, float64(inFlight)/samplesPerDecision)
				inFlight, samples = 0, 0
			}
		}
	}
}

// step makes one decision and starts carrying it out.
func (s *Scaler) step(ctx, workCtx context.Context, inFlight float64) {
	now := time.Now()
	snap, healthy, dead := s.measure(now, inFlight)
	d := s.opts.Decide(snap)

	if d.Action == Blocked && !s.blocked { // log the start of it, not every second
		s.log.Warn(logging.EventScaleBlocked, "servers", snap.Healthy+snap.Unhealthy, "reason", d.Reason)
	}
	s.blocked = d.Action == Blocked

	switch d.Action {
	case Up:
		if now.Before(s.retryAt) {
			return
		}
		s.log.Info(logging.EventScaleUp, "healthy", snap.Healthy, "reason", d.Reason)
		s.pending++
		s.wg.Go(func() {
			_, err := s.fleet.Add(ctx)
			select {
			case s.added <- err:
			case <-ctx.Done(): // the loop is gone, so nobody would receive it
			}
		})
	case Down:
		victim := leastBusy(healthy)
		s.log.Info(logging.EventScaleDown, "server_id", victim.ID, "healthy", snap.Healthy, "reason", d.Reason)
		s.remove(workCtx, victim)
		s.changed(now)
	case Replace:
		s.log.Warn(logging.EventScaleReplace, "server_id", dead.ID, "reason", d.Reason)
		s.remove(workCtx, dead)
	case Hold, Blocked:
	}
}

// measure takes a snapshot. dead is one server to replace, or nil.
func (s *Scaler) measure(now time.Time, inFlight float64) (snap Snapshot, healthy []*pool.Server, dead *pool.Server) {
	snap = Snapshot{Pending: s.pending, InFlight: inFlight, SinceChange: now.Sub(s.lastChange)}
	snap.P95, snap.Samples = s.latency.P95()

	stillUnhealthy := make(map[*pool.Server]time.Time)
	for _, srv := range s.pool.Servers() {
		switch srv.State() {
		case pool.StateHealthy:
			snap.Healthy++
			healthy = append(healthy, srv)
		case pool.StateUnhealthy:
			snap.Unhealthy++
			since, known := s.unhealthySince[srv]
			if !known {
				since = now
			}
			stillUnhealthy[srv] = since
			if now.Sub(since) >= s.opts.ReplaceAfter {
				snap.Dead++
				dead = srv
			}
		case pool.StateStarting, pool.StateDraining: // starting ones are in Pending
		}
	}
	s.unhealthySince = stillUnhealthy

	if !s.opts.quiet(snap) {
		s.quietSince = now
	}
	snap.QuietFor = now.Sub(s.quietSince)
	return snap, healthy, dead
}

func (s *Scaler) finishAdd(err error) {
	s.pending--
	now := time.Now()
	if err != nil {
		s.retryAt = now.Add(s.opts.UpCooldown)
		s.log.Error(logging.EventScaleFailed, "error", err.Error())
		return
	}
	s.changed(now)
}

func (s *Scaler) changed(now time.Time) {
	s.lastChange = now
	s.latency.Reset()
}

// remove drains srv in the background, so that a long drain cannot stop the
// loop from reacting to new load.
func (s *Scaler) remove(ctx context.Context, srv *pool.Server) {
	s.wg.Go(func() {
		if err := s.fleet.Remove(ctx, srv); err != nil {
			s.log.Error(logging.EventScaleFailed, "server_id", srv.ID, "error", err.Error())
		}
	})
}

// leastBusy returns the server with the fewest requests, as it drains fastest.
// Among equals it picks the newest, so the longest-running servers stay.
func leastBusy(servers []*pool.Server) *pool.Server {
	best := servers[0]
	for _, s := range servers[1:] {
		if s.InFlight() <= best.InFlight() {
			best = s
		}
	}
	return best
}
