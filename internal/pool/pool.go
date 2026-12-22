// Package pool owns the set of backend servers and their states.
package pool

import (
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
)

// State says whether a server may receive requests.
type State int32

// A server begins in StateStarting, the zero value, so it gets no traffic until
// a health check has passed.
const (
	StateStarting State = iota
	StateHealthy
	StateUnhealthy
)

func (s State) String() string {
	switch s {
	case StateStarting:
		return "starting"
	case StateHealthy:
		return "healthy"
	case StateUnhealthy:
		return "unhealthy"
	default:
		return "unknown"
	}
}

// Server is one backend. Always use it through a pointer, so that everyone
// shares the same counter and state.
type Server struct {
	ID     string
	URL    *url.URL
	Weight int // share of traffic under weighted round robin; at least 1

	inFlight atomic.Int64
	state    atomic.Int32 // changed only by Pool, while holding its lock
}

// InFlight returns how many requests the server is handling right now. It is
// safe to call from any goroutine without a lock.
func (s *Server) InFlight() int64 { return s.inFlight.Load() }

// State returns the server's current state, also without a lock.
func (s *Server) State() State { return State(s.state.Load()) }

// Picker chooses one of the servers that is not in tried, or returns nil if there
// is none. tried is empty except on a retry. The pool makes one call at a time,
// so a Picker needs no locking of its own.
//
// tried is separate, instead of being removed from servers first, so that a
// Picker which remembers its position in the list does not lose its place.
type Picker interface {
	Pick(servers, tried []*Server) *Server
}

// Pool holds the servers and the algorithm that chooses between them.
type Pool struct {
	mu      sync.Mutex // guards the fields below and every state change
	servers []*Server
	healthy []*Server // the servers in StateHealthy, kept ready for Acquire
	picker  Picker
}

// New returns a pool that chooses between servers using picker.
func New(picker Picker, servers ...*Server) *Pool {
	p := &Pool{picker: picker, servers: servers}
	p.refresh()
	return p
}

// refresh rebuilds the healthy list. The caller must hold the lock.
func (p *Pool) refresh() {
	p.healthy = nil
	for _, s := range p.servers {
		if s.State() == StateHealthy {
			p.healthy = append(p.healthy, s)
		}
	}
}

// Acquire chooses a healthy server that is not in tried, and counts one more
// request on it. The caller must call release when that request is over; extra
// calls do nothing. ok is false if there is no such server.
//
// Choosing and counting happen under one lock. If they were separate steps,
// many requests could see the same "least busy" server before any was counted.
func (p *Pool) Acquire(tried ...*Server) (s *Server, release func(), ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	s = p.picker.Pick(p.healthy, tried)
	if s == nil {
		return nil, nil, false
	}
	s.inFlight.Add(1)
	return s, sync.OnceFunc(func() { s.inFlight.Add(-1) }), true
}

// Servers returns every server in any state. The slice is a copy, so the caller
// can loop over it without holding the lock.
func (p *Pool) Servers() []*Server {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.servers)
}

// MarkHealthy lets s receive requests. It reports whether the state changed.
func (p *Pool) MarkHealthy(s *Server) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.setState(s, StateHealthy)
}

// MarkUnhealthy stops new requests to s. It reports whether the state changed.
func (p *Pool) MarkUnhealthy(s *Server) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.setState(s, StateUnhealthy)
}

// Eject is MarkUnhealthy, except that it never removes the last healthy server.
// The check and the change share one lock, so two servers ejected at the same
// moment cannot both think the other one is staying.
func (p *Pool) Eject(s *Server) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.healthy) == 1 && p.healthy[0] == s {
		return false
	}
	return p.setState(s, StateUnhealthy)
}

// setState changes the state of s. The caller must hold the lock.
func (p *Pool) setState(s *Server, to State) bool {
	if s.State() == to {
		return false
	}
	s.state.Store(int32(to))
	p.refresh()
	return true
}
