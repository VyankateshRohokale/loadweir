// Package fleet adds servers to a running load balancer and takes them away.
package fleet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
	"github.com/VyankateshRohokale/loadweir/internal/provision"
)

// stopTimeout limits how long removing one server may take after it is drained.
const stopTimeout = 10 * time.Second

// ReadyWaiter blocks until a server passes a health check or ctx ends.
type ReadyWaiter interface {
	WaitReady(ctx context.Context, s *pool.Server) error
}

// Options holds the time limits.
type Options struct {
	StartTimeout time.Duration // for a new server to become ready
	DrainTimeout time.Duration // for current requests before they are cut off
}

// Fleet joins a provisioner, which runs servers, to a pool, which uses them.
type Fleet struct {
	pool  *pool.Pool
	prov  provision.Provisioner
	ready ReadyWaiter
	log   *slog.Logger
	opts  Options

	mu     sync.Mutex // guards lastID
	lastID int
}

// New returns a Fleet that manages the servers in p.
func New(p *pool.Pool, prov provision.Provisioner, ready ReadyWaiter, log *slog.Logger, opts Options) *Fleet {
	return &Fleet{pool: p, prov: prov, ready: ready, log: log, opts: opts}
}

// nextID never repeats an ID, so log lines about s4 always mean the same server.
func (f *Fleet) nextID() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastID++
	return fmt.Sprintf("s%d", f.lastID)
}

// Add starts one server and returns once it can receive requests.
func (f *Fleet) Add(ctx context.Context) (*pool.Server, error) {
	begin := time.Now()
	ctx, cancel := context.WithTimeout(ctx, f.opts.StartTimeout)
	defer cancel()

	id := f.nextID()
	u, err := f.prov.Start(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("start server %s: %w", id, err)
	}
	s := &pool.Server{ID: id, URL: u, Weight: 1}
	// Join the pool only when ready. Otherwise the regular health checks could
	// call a slow starter unhealthy, and the autoscaler would try to replace it
	// while it is still being started here.
	if err := f.ready.WaitReady(ctx, s); err != nil {
		return nil, errors.Join(err, f.discard(s))
	}
	f.pool.Add(s)
	f.log.Info(logging.EventServerAdded, "server_id", id, logging.Milliseconds("duration_ms", time.Since(begin)))
	return s, nil
}

// Remove drains s and then stops it. If the drain takes too long, or ctx ends,
// the requests that are still running are cut off.
func (f *Fleet) Remove(ctx context.Context, s *pool.Server) error {
	begin := time.Now()
	idle, ok := f.pool.Drain(s)
	if !ok {
		return fmt.Errorf("server %s is already leaving", s.ID)
	}
	f.log.Info(logging.EventDrainStarted, "server_id", s.ID, "in_flight", s.InFlight())

	timeout := time.NewTimer(f.opts.DrainTimeout)
	defer timeout.Stop()
	select {
	case <-idle:
	case <-timeout.C:
	case <-ctx.Done():
	}
	f.log.Info(logging.EventDrainFinished, "server_id", s.ID, "cut_off", s.InFlight(),
		logging.Milliseconds("duration_ms", time.Since(begin)))
	return f.discard(s)
}

// Close stops every server at once. Call it when no more requests can arrive.
func (f *Fleet) Close() error {
	var wg sync.WaitGroup
	servers := f.pool.Servers()
	errs := make([]error, len(servers)) // one slot each, so no lock is needed
	for i, s := range servers {
		wg.Go(func() { errs[i] = f.discard(s) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// discard stops s and forgets it. It does not take the caller's ctx: when that
// has already ended, the server must still be cleaned up.
func (f *Fleet) discard(s *pool.Server) error {
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	f.pool.Remove(s)
	if err := f.prov.Stop(ctx, s.ID); err != nil {
		return fmt.Errorf("stop server %s: %w", s.ID, err)
	}
	f.log.Info(logging.EventServerRemoved, "server_id", s.ID)
	return nil
}
