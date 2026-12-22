// Package pool owns the set of backend servers.
package pool

import (
	"net/url"
	"sync"
)

// Server is one backend.
type Server struct {
	ID  string
	URL *url.URL
}

// Picker chooses one of the servers. The pool never passes an empty slice and
// makes one call at a time, so a Picker needs no locking of its own.
type Picker interface {
	Pick(servers []*Server) *Server
}

// Pool holds the servers and the algorithm that chooses between them.
type Pool struct {
	mu      sync.Mutex // guards the fields below
	servers []*Server
	picker  Picker
}

// New returns a pool that chooses between servers using picker.
func New(picker Picker, servers ...*Server) *Pool {
	return &Pool{picker: picker, servers: servers}
}

// Pick chooses the server for the next request. ok is false if there is none.
func (p *Pool) Pick() (s *Server, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(p.servers) == 0 {
		return nil, false
	}
	return p.picker.Pick(p.servers), true
}
