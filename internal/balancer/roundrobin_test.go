package balancer

import (
	"slices"
	"sync"
	"testing"

	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

func servers(ids ...string) []*pool.Server {
	var out []*pool.Server
	for _, id := range ids {
		out = append(out, &pool.Server{ID: id, Weight: 1})
	}
	return out
}

// healthyPool returns a pool in which every server may be picked.
func healthyPool(p pool.Picker, s []*pool.Server) *pool.Pool {
	pl := pool.New(p, s...)
	for _, srv := range s {
		pl.MarkHealthy(srv)
	}
	return pl
}

func TestRoundRobinOrder(t *testing.T) {
	rr, s := &RoundRobin{}, servers("a", "b", "c")
	var got []string
	for range 7 {
		got = append(got, rr.Pick(s, nil).ID)
	}
	if want := []string{"a", "b", "c", "a", "b", "c", "a"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestRoundRobinSurvivesShrinkingList(t *testing.T) {
	rr, s := &RoundRobin{}, servers("a", "b", "c")
	for range 3 {
		rr.Pick(s, nil)
	}
	if got := rr.Pick(s[:1], nil).ID; got != "a" {
		t.Errorf("got %q, want a", got)
	}
}

func TestPoolIsFairUnderConcurrency(t *testing.T) {
	const workers, picks = 30, 100
	p := healthyPool(&RoundRobin{}, servers("a", "b", "c"))

	var mu sync.Mutex
	counts := map[string]int{}
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range picks {
				s, release, ok := p.Acquire()
				if !ok {
					t.Error("no server picked")
					return
				}
				release()
				mu.Lock()
				counts[s.ID]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	for _, id := range []string{"a", "b", "c"} {
		if counts[id] != workers*picks/3 {
			t.Errorf("server %s got %d picks, want %d", id, counts[id], workers*picks/3)
		}
	}
}
