// Package balancer contains the load balancing algorithms.
package balancer

import "github.com/VyankateshRohokale/loadweir/internal/pool"

// RoundRobin gives each server a turn in order.
type RoundRobin struct {
	next int
}

// Compile-time check that *RoundRobin satisfies pool.Picker.
var _ pool.Picker = (*RoundRobin)(nil)

// Pick returns the next server. The remainder is taken on every call because
// the number of servers can change between calls.
func (r *RoundRobin) Pick(servers []*pool.Server) *pool.Server {
	i := r.next % len(servers)
	r.next = i + 1
	return servers[i]
}
