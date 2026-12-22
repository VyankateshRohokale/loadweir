// Package pool owns the set of backend servers.
package pool

import (
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
)

// Server is one backend. Always use it through a pointer, so that everyone
// shares the same in-flight counter.
type Server struct {
	ID     string
	URL    *url.URL
	Weight int // share of traffic under weighted round robin; at least 1

	inFlight atomic.Int64
}

// InFlight returns how many requests the server is handling right now. It is
// safe to call from any goroutine without a lock.
func (s *Server) InFlight() int64 { return s.inFlight.Load() }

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

// Acquire chooses a server and counts one more request on it. The caller must
// call release when that request is over; extra calls do nothing. ok is false
// if there is no server.
//
// Choosing and counting happen under one lock. If they were separate steps,
// many requests could see the same "least busy" server before any was counted.
func (p *Pool) Acquire() (s *Server, release func(), ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(p.servers) == 0 {
		return nil, nil, false
	}
	s = p.picker.Pick(p.servers)
	s.inFlight.Add(1)
	return s, sync.OnceFunc(func() { s.inFlight.Add(-1) }), true
}

// Servers returns the current servers. The slice is a copy, so the caller can
// loop over it without holding the lock.
func (p *Pool) Servers() []*Server {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.servers)
}
