// Package demo is a small backend for trying out the load balancer.
package demo

import (
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"sync/atomic"
	"time"
)

// Fault makes a backend misbehave on purpose. The zero value means no fault.
type Fault struct {
	DelayMS   int     `json:"delay_ms"`   // extra time per request
	ErrorRate float64 `json:"error_rate"` // share of requests that get a 500, 0 to 1
}

// Validate rejects values that make no sense.
func (f Fault) Validate() error {
	if f.DelayMS < 0 || f.DelayMS > 60_000 {
		return errors.New("delay_ms must be between 0 and 60000")
	}
	if !(f.ErrorRate >= 0 && f.ErrorRate <= 1) { // written this way to reject NaN
		return errors.New("error_rate must be between 0 and 1")
	}
	return nil
}

// Options describes how much work a backend can do. Its best possible rate is
// MaxConcurrent divided by ServiceTime.
type Options struct {
	ServiceTime   time.Duration // simulated work per request
	MaxConcurrent int           // requests worked on at once; others wait their turn
}

// Backend answers every request with its ID.
type Backend struct {
	id          string
	serviceTime time.Duration
	slots       chan struct{}
	fault       atomic.Pointer[Fault]
}

// New returns a backend with no fault.
func New(id string, opts Options) *Backend {
	b := &Backend{
		id:          id,
		serviceTime: opts.ServiceTime,
		slots:       make(chan struct{}, max(1, opts.MaxConcurrent)),
	}
	b.SetFault(Fault{})
	return b
}

// SetFault replaces the current fault.
func (b *Backend) SetFault(f Fault) { b.fault.Store(&f) }

// ServeHTTP implements http.Handler. Health checks on /healthz are answered at
// once and ignore both the limit and the fault. The replies never mention that
// a fault was injected, because it should look like a real one.
func (b *Backend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		w.WriteHeader(http.StatusOK)
		return
	}

	// A buffered channel works as a semaphore: sending blocks when it is full.
	select {
	case b.slots <- struct{}{}:
		defer func() { <-b.slots }()
	case <-r.Context().Done():
		return
	}

	fault := *b.fault.Load()
	select {
	case <-time.After(b.serviceTime + time.Duration(fault.DelayMS)*time.Millisecond):
	case <-r.Context().Done(): // the caller gave up, so stop working
		return
	}
	if rand.Float64() < fault.ErrorRate {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"server": b.id, "path": r.URL.Path})
}

// ControlHandler lets another process set the fault with a JSON POST.
func (b *Backend) ControlHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var f Fault
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&f)
		if err == nil {
			err = f.Validate()
		}
		if r.Method != http.MethodPost || err != nil {
			http.Error(w, "want a POST with a valid fault", http.StatusBadRequest)
			return
		}
		b.SetFault(f)
		w.WriteHeader(http.StatusNoContent)
	})
}
