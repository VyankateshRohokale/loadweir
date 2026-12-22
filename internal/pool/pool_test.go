package pool

import (
	"slices"
	"sync"
	"testing"
)

type first struct{}

func (first) Pick(servers, tried []*Server) *Server {
	for _, s := range servers {
		if !slices.Contains(tried, s) {
			return s
		}
	}
	return nil
}

func healthyPool(ids ...string) (*Pool, []*Server) {
	var s []*Server
	for _, id := range ids {
		s = append(s, &Server{ID: id})
	}
	p := New(first{}, s...)
	for _, srv := range s {
		p.MarkHealthy(srv)
	}
	return p, s
}

func TestAcquireCountsUntilRelease(t *testing.T) {
	p, _ := healthyPool("a")
	s, release1, _ := p.Acquire()
	_, release2, _ := p.Acquire()
	if got := s.InFlight(); got != 2 {
		t.Fatalf("in flight = %d, want 2", got)
	}
	release1()
	release1() // a second call must not count twice
	if got := s.InFlight(); got != 1 {
		t.Errorf("in flight = %d, want 1", got)
	}
	release2()
	if got := s.InFlight(); got != 0 {
		t.Errorf("in flight = %d, want 0", got)
	}
}

func TestInFlightReturnsToZeroUnderConcurrency(t *testing.T) {
	p, s := healthyPool("a")
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			for range 100 {
				_, release, _ := p.Acquire()
				release()
			}
		})
	}
	wg.Wait()
	if got := s[0].InFlight(); got != 0 {
		t.Errorf("in flight = %d, want 0", got)
	}
}

func TestOnlyHealthyServersAreChosen(t *testing.T) {
	a, b := &Server{ID: "a"}, &Server{ID: "b"}
	p := New(first{}, a, b)
	if _, _, ok := p.Acquire(); ok {
		t.Fatal("a starting server received a request")
	}
	p.MarkHealthy(a)
	p.MarkHealthy(b)
	p.MarkUnhealthy(a)
	if s, _, ok := p.Acquire(); !ok || s != b {
		t.Errorf("got %v, want b", s)
	}
	if n := len(p.Servers()); n != 2 {
		t.Errorf("Servers() has %d entries, want both", n)
	}
}

func TestAcquireSkipsTriedServers(t *testing.T) {
	p, s := healthyPool("a", "b")
	if got, _, _ := p.Acquire(s[0]); got != s[1] {
		t.Errorf("got %v, want b", got)
	}
	if _, _, ok := p.Acquire(s...); ok {
		t.Error("got a server although all were tried")
	}
	if got, _, _ := p.Acquire(); got != s[0] {
		t.Error("skipping a server once changed the pool")
	}
}

func TestStateChangesAreReportedOnce(t *testing.T) {
	p, s := healthyPool("a")
	if !p.MarkUnhealthy(s[0]) || p.MarkUnhealthy(s[0]) {
		t.Error("want true for the first call and false for the second")
	}
}

func TestEjectKeepsOneServerUnderConcurrency(t *testing.T) {
	p, s := healthyPool("a", "b", "c", "d")
	var wg sync.WaitGroup
	for _, srv := range s {
		wg.Go(func() { p.Eject(srv) })
	}
	wg.Wait()
	if _, _, ok := p.Acquire(); !ok {
		t.Error("every server was ejected")
	}
}

func TestServersReturnsACopy(t *testing.T) {
	p, _ := healthyPool("a")
	p.Servers()[0] = nil
	if p.Servers()[0] == nil {
		t.Error("changing the returned slice changed the pool")
	}
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func TestDrainWaitsForInFlightRequests(t *testing.T) {
	p, s := healthyPool("a", "b")
	_, release1, _ := p.Acquire()
	_, release2, _ := p.Acquire()
	idle, ok := p.Drain(s[0])
	if !ok {
		t.Fatal("drain was refused")
	}
	if got, release, _ := p.Acquire(); got != s[1] {
		t.Error("a draining server got a new request")
	} else {
		release()
	}
	release1()
	if isClosed(idle) {
		t.Fatal("idle although one request is still running")
	}
	release2()
	if !isClosed(idle) {
		t.Error("not idle after the last request ended")
	}
	p.Remove(s[0])
	if left := p.Servers(); len(left) != 1 || left[0] != s[1] {
		t.Errorf("servers left = %v, want only b", left)
	}
}

func TestDrainingAnIdleServerFinishesAtOnce(t *testing.T) {
	p, s := healthyPool("a")
	if idle, ok := p.Drain(s[0]); !ok || !isClosed(idle) {
		t.Error("an idle server was not idle at once")
	}
	if _, ok := p.Drain(s[0]); ok {
		t.Error("a second drain was accepted")
	}
	if _, ok := p.Drain(&Server{ID: "stranger"}); ok {
		t.Error("drained a server that is not in the pool")
	}
}

func TestDrainingIsFinal(t *testing.T) {
	p, s := healthyPool("a")
	p.Drain(s[0])
	if p.MarkHealthy(s[0]) || p.MarkUnhealthy(s[0]) || p.Eject(s[0]) || s[0].State() != StateDraining {
		t.Errorf("a health result changed a draining server to %v", s[0].State())
	}
}

// Requests race with Drain. Whoever wins, idle must mean nothing is running.
func TestDrainUnderConcurrency(t *testing.T) {
	for range 200 {
		p, s := healthyPool("a")
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for range 20 {
					if _, release, ok := p.Acquire(); ok {
						release()
					}
				}
			})
		}
		idle, _ := p.Drain(s[0])
		<-idle
		if n := s[0].InFlight(); n != 0 {
			t.Fatalf("idle with %d requests in flight", n)
		}
		wg.Wait()
	}
}
