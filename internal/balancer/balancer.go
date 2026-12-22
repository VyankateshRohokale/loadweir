// Package balancer contains the load balancing algorithms.
//
// None of them lock anything: pool.Pool makes one Pick call at a time.
package balancer

import (
	"fmt"

	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// Algorithm names, as written in the config file.
const (
	NameRoundRobin         = "round_robin"
	NameLeastConnections   = "least_connections"
	NameWeightedRoundRobin = "weighted_round_robin"
)

// New returns a fresh picker for the named algorithm.
func New(name string) (pool.Picker, error) {
	switch name {
	case NameRoundRobin:
		return &RoundRobin{}, nil
	case NameLeastConnections:
		return &LeastConnections{}, nil
	case NameWeightedRoundRobin:
		return &WeightedRoundRobin{}, nil
	default:
		return nil, fmt.Errorf("unknown algorithm %q (want %s, %s or %s)",
			name, NameRoundRobin, NameLeastConnections, NameWeightedRoundRobin)
	}
}
