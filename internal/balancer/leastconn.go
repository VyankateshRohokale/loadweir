package balancer

import (
	"slices"

	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// LeastConnections picks the server with the fewest requests in flight. A slow
// server finishes less often, so it naturally receives less. Weights are ignored.
type LeastConnections struct {
	start int
}

// Pick starts looking one place further along on each call. Ties go to the
// first server seen, so without this an idle system would send everything to
// the first server in the list.
func (l *LeastConnections) Pick(servers, tried []*pool.Server) *pool.Server {
	var best *pool.Server
	var fewest int64
	for offset := range servers {
		s := servers[(l.start+offset)%len(servers)]
		if slices.Contains(tried, s) {
			continue
		}
		// Read the count once: requests can finish while we are looking.
		if n := s.InFlight(); best == nil || n < fewest {
			best, fewest = s, n
		}
	}
	if best != nil {
		l.start = (l.start + 1) % len(servers)
	}
	return best
}
