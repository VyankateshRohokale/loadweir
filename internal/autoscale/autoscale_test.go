package autoscale

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/balancer"
	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/logging/logtest"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// fakeFleet takes one second to start a server and can be told to fail.
type fakeFleet struct {
	pool *pool.Pool
	mu   sync.Mutex
	last int
	fail bool
}

func (f *fakeFleet) setFail(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = v
}

func (f *fakeFleet) Add(ctx context.Context) (*pool.Server, error) {
	select {
	case <-time.After(time.Second):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("no room")
	}
	f.last++
	s := &pool.Server{ID: fmt.Sprintf("s%d", f.last), Weight: 1}
	f.pool.Add(s)
	f.pool.MarkHealthy(s)
	return s, nil
}

func (f *fakeFleet) Remove(ctx context.Context, s *pool.Server) error {
	idle, ok := f.pool.Drain(s)
	if !ok {
		return errors.New("already leaving")
	}
	select {
	case <-idle:
	case <-ctx.Done():
	}
	f.pool.Remove(s)
	return nil
}

// run starts a scaler on a fake clock. test may sleep for minutes at no cost.
func run(t *testing.T, test func(t *testing.T, p *pool.Pool, f *fakeFleet, s *Scaler, logs *logtest.Buffer, stop func())) {
	synctest.Test(t, func(t *testing.T) {
		logs := &logtest.Buffer{}
		p := pool.New(&balancer.LeastConnections{})
		f := &fakeFleet{pool: p}
		opts := rules
		opts.Interval, opts.Window, opts.ReplaceAfter = time.Second, 10*time.Second, 10*time.Second
		s := New(p, f, NewLatency(opts.Window), logging.New(logs, slog.LevelInfo), opts)
		ctx, cancel := context.WithCancel(t.Context())
		s.Start(ctx)
		defer s.Close() // also after t.Fatal, or synctest would wait forever
		test(t, p, f, s, logs, cancel)
	})
}

func wantServers(t *testing.T, p *pool.Pool, want int) {
	t.Helper()
	synctest.Wait()
	if got := len(p.Servers()); got != want {
		t.Fatalf("%d servers, want %d", got, want)
	}
}

func TestScalerFollowsLoad(t *testing.T) {
	run(t, func(t *testing.T, p *pool.Pool, _ *fakeFleet, _ *Scaler, logs *logtest.Buffer, _ func()) {
		time.Sleep(20 * time.Second)
		wantServers(t, p, 2) // reaches the minimum by itself

		var releases []func()
		for range 60 {
			_, release, _ := p.Acquire()
			releases = append(releases, release)
		}
		time.Sleep(time.Minute)
		// The 60 requests stay on the first two servers, so this fake load never
		// spreads out and the count climbs to the maximum.
		wantServers(t, p, 5)
		if n := len(logs.Find(logging.EventScaleBlocked)); n != 1 {
			t.Errorf("logged %d times that the maximum was reached, want 1", n)
		}

		for _, release := range releases {
			release()
		}
		time.Sleep(20 * time.Second)
		wantServers(t, p, 5) // still cooling down
		time.Sleep(3 * time.Minute)
		wantServers(t, p, 2)
	})
}

// Traffic that comes in bursts must not add and remove servers all the time.
func TestShortLullsDoNotRemoveServers(t *testing.T) {
	run(t, func(t *testing.T, p *pool.Pool, f *fakeFleet, _ *Scaler, logs *logtest.Buffer, _ func()) {
		time.Sleep(20 * time.Second)
		if _, err := f.Add(t.Context()); err != nil {
			t.Fatal(err)
		}
		for range 20 { // 15 busy seconds, then 15 quiet ones
			var releases []func()
			for range 15 {
				_, release, _ := p.Acquire()
				releases = append(releases, release)
			}
			time.Sleep(15 * time.Second)
			for _, release := range releases {
				release()
			}
			time.Sleep(15 * time.Second)
		}
		wantServers(t, p, 3)
		if len(logs.Find(logging.EventScaleDown)) != 0 {
			t.Error("scaled down during a short lull")
		}
	})
}

func TestScalerReplacesADeadServer(t *testing.T) {
	run(t, func(t *testing.T, p *pool.Pool, _ *fakeFleet, _ *Scaler, logs *logtest.Buffer, _ func()) {
		time.Sleep(20 * time.Second)
		dead := p.Servers()[0]
		p.MarkUnhealthy(dead)
		time.Sleep(8 * time.Second)
		wantServers(t, p, 2) // it gets time to recover first
		if len(logs.Find(logging.EventScaleReplace)) != 0 {
			t.Fatal("replaced too early")
		}
		time.Sleep(10 * time.Second)
		wantServers(t, p, 2)
		for _, s := range p.Servers() {
			if s == dead || s.State() != pool.StateHealthy {
				t.Errorf("%s is %v, want two healthy servers without %s", s.ID, s.State(), dead.ID)
			}
		}
	})
}

func TestScalerWaitsAfterAFailedStart(t *testing.T) {
	run(t, func(t *testing.T, p *pool.Pool, f *fakeFleet, _ *Scaler, logs *logtest.Buffer, _ func()) {
		f.setFail(true)
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if n := len(logs.Find(logging.EventScaleFailed)); n < 2 || n > 6 {
			t.Errorf("%d attempts in 30s, want a few and not one per second", n)
		}
		f.setFail(false)
		time.Sleep(20 * time.Second)
		wantServers(t, p, 2)
	})
}

// During shutdown, requests on a draining server must still get to finish.
func TestShutdownDoesNotCutADrainShort(t *testing.T) {
	run(t, func(t *testing.T, p *pool.Pool, f *fakeFleet, s *Scaler, logs *logtest.Buffer, stop func()) {
		time.Sleep(20 * time.Second)
		if _, err := f.Add(t.Context()); err != nil {
			t.Fatal(err)
		}
		var releases []func()
		for range 3 { // one on each, so whichever is removed is still busy
			_, release, _ := p.Acquire()
			releases = append(releases, release)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(logs.Find(logging.EventScaleDown)) != 1 {
			t.Fatal("no scale down happened")
		}

		stop() // Ctrl+C
		time.Sleep(time.Second)
		wantServers(t, p, 3) // still draining
		for _, release := range releases {
			release()
		}
		wantServers(t, p, 2)
		s.Close()
	})
}
