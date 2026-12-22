package balancer

import (
	"slices"

	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// RoundRobin gives each server a turn in order.
type RoundRobin struct {
	next int
}

// Pick returns the next server that is not in tried. The remainder is taken on
// every call because the number of servers can change between calls.
func (r *RoundRobin) Pick(servers, tried []*pool.Server) *pool.Server {
	for offset := range servers {
		i := (r.next + offset) % len(servers)
		if !slices.Contains(tried, servers[i]) {
			r.next = i + 1
			return servers[i]
		}
	}
	return nil
}
