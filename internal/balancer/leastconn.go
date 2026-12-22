package balancer

import "github.com/VyankateshRohokale/loadweir/internal/pool"

// LeastConnections picks the server with the fewest requests in flight. A slow
// server finishes less often, so it naturally receives less. Weights are ignored.
type LeastConnections struct {
	start int
}

// Pick starts looking one place further along on each call. Ties go to the
// first server seen, so without this an idle system would send everything to
// the first server in the list.
func (l *LeastConnections) Pick(servers []*pool.Server) *pool.Server {
	n := len(servers)
	l.start %= n

	best := servers[l.start]
	fewest := best.InFlight()
	for i := 1; i < n; i++ {
		s := servers[(l.start+i)%n]
		// Read the count once: requests can finish while we are looking.
		if c := s.InFlight(); c < fewest {
			best, fewest = s, c
		}
	}
	l.start++
	return best
}
