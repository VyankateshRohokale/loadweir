package pool

import (
	"sync"
	"testing"
)

type first struct{}

func (first) Pick(s []*Server) *Server { return s[0] }

func TestAcquireCountsUntilRelease(t *testing.T) {
	p := New(first{}, &Server{ID: "a"})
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
	p := New(first{}, &Server{ID: "a"})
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
	if got := p.Servers()[0].InFlight(); got != 0 {
		t.Errorf("in flight = %d, want 0", got)
	}
}

func TestEmptyPool(t *testing.T) {
	if s, _, ok := New(first{}).Acquire(); ok || s != nil {
		t.Errorf("got %v, %v from an empty pool", s, ok)
	}
}

func TestServersReturnsACopy(t *testing.T) {
	p := New(first{}, &Server{ID: "a"})
	p.Servers()[0] = nil
	if p.Servers()[0] == nil {
		t.Error("changing the returned slice changed the pool")
	}
}
