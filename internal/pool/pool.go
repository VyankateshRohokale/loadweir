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
	StateDraining // finishing its current requests before removal; final
)

func (s State) String() string {
	switch s {
	case StateStarting:
		return "starting"
	case StateHealthy:
		return "healthy"
	case StateUnhealthy:
		return "unhealthy"
	case StateDraining:
		return "draining"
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

	// Pool changes these only while holding its lock. They are atomic so that
	// other code can read them without one.
	inFlight atomic.Int64
	state    atomic.Int32

	idle chan struct{} // created by Drain, closed when the last request ends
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
	// Copy the slice. Otherwise the pool and the caller would share its memory,
	// and Remove would change the caller's list too.
	p := &Pool{picker: picker, servers: slices.Clone(servers)}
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
	return s, sync.OnceFunc(func() { p.release(s) }), true
}

// HasOther reports whether a healthy server exists that is not in tried.
func (p *Pool) HasOther(tried ...*Server) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.ContainsFunc(p.healthy, func(s *Server) bool { return !slices.Contains(tried, s) })
}

func (p *Pool) release(s *Server) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s.inFlight.Add(-1) == 0 && s.State() == StateDraining {
		close(s.idle)
	}
}

// Add puts a new server in the pool. It gets no requests until it is healthy.
func (p *Pool) Add(s *Server) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.servers = append(p.servers, s)
	p.refresh()
}

// Drain stops new requests to s for good. The returned channel closes once its
// current requests are done. ok is false if s is not in the pool or is already
// draining.
//
// Acquire uses the same lock, so no request can slip in after the state changes.
// From then on the in-flight count only falls, and it reaches zero exactly once.
func (p *Pool) Drain(s *Server) (idle <-chan struct{}, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !slices.Contains(p.servers, s) || s.State() == StateDraining {
		return nil, false
	}
	s.idle = make(chan struct{})
	p.setState(s, StateDraining)
	if s.InFlight() == 0 {
		close(s.idle)
	}
	return s.idle, true
}

// Remove takes s out of the pool. Drain it first.
func (p *Pool) Remove(s *Server) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.servers = slices.DeleteFunc(p.servers, func(x *Server) bool { return x == s })
	p.refresh()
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

// setState changes the state of s. Draining is final, so that a health check
// cannot bring back a server that is on its way out. The caller must hold the lock.
func (p *Pool) setState(s *Server, to State) bool {
	if s.State() == to || s.State() == StateDraining {
		return false
	}
	s.state.Store(int32(to))
	p.refresh()
	return true
}
