package autoscale

import (
	"slices"
	"sync"
	"time"
)

// maxSamples bounds the memory and the sorting work. Under heavy traffic the
// window then covers the latest maxSamples requests, not the full time span.
const maxSamples = 8192

type sample struct {
	at      time.Time
	latency time.Duration
}

// Latency remembers how long recent requests took.
type Latency struct {
	window time.Duration

	mu      sync.Mutex // guards the fields below
	samples []sample   // a ring: once full, new samples replace the oldest
	next    int
}

// NewLatency returns a tracker that covers the given span of time.
func NewLatency(window time.Duration) *Latency {
	return &Latency{window: window}
}

// Record adds the latency of one request that just finished.
func (l *Latency) Record(d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := sample{at: time.Now(), latency: d}
	if len(l.samples) < maxSamples {
		l.samples = append(l.samples, s)
		return
	}
	l.samples[l.next] = s
	l.next = (l.next + 1) % maxSamples
}

// P95 returns the latency that 95% of recent requests did not exceed, and how
// many requests that is based on.
func (l *Latency) P95() (p95 time.Duration, count int) {
	l.mu.Lock()
	oldest := time.Now().Add(-l.window)
	recent := make([]time.Duration, 0, len(l.samples))
	for _, s := range l.samples {
		if s.at.After(oldest) {
			recent = append(recent, s.latency)
		}
	}
	l.mu.Unlock() // sort without the lock, so requests are not held up

	if len(recent) == 0 {
		return 0, 0
	}
	slices.Sort(recent)
	rank := (len(recent)*95 + 99) / 100 // 95% of the count, rounded up
	return recent[rank-1], len(recent)
}

// Reset forgets everything. Latencies from before a scaling change say nothing
// about how the servers are doing now.
func (l *Latency) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.samples, l.next = nil, 0
}
