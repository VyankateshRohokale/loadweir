package balancer

import (
	"maps"
	"slices"

	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// WeightedRoundRobin shares traffic in proportion to each server's weight,
// using the "smooth" method that nginx uses. With weights 5, 1, 1 it gives
// a a b a c a a, not a a a a a b c, so the big server gets no bursts.
type WeightedRoundRobin struct {
	credit map[*pool.Server]int
}

// Pick gives every untried server credit equal to its weight, picks the server with the
// most credit, then charges the winner the total weight. The same amount is
// handed out as is charged, so over time each server wins its exact share. When
// servers change, turns already owed are kept, which evens out within a few picks.
func (w *WeightedRoundRobin) Pick(servers, tried []*pool.Server) *pool.Server {
	if w.credit == nil {
		w.credit = make(map[*pool.Server]int)
	}
	var best *pool.Server
	total := 0
	for _, s := range servers {
		if slices.Contains(tried, s) {
			continue
		}
		w.credit[s] += s.Weight
		total += s.Weight
		if best == nil || w.credit[s] > w.credit[best] {
			best = s
		}
	}
	if best == nil {
		return nil
	}
	w.credit[best] -= total

	// Forget servers that are gone, so the map cannot grow forever.
	if len(w.credit) > len(servers) {
		maps.DeleteFunc(w.credit, func(s *pool.Server, _ int) bool {
			return !slices.Contains(servers, s)
		})
	}
	return best
}
