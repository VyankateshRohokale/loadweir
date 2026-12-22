package logging

import (
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxQueuedLines = 8192
	maxQueuedBytes = 8 << 20 // a request path, and so a line, can be very long
)

// Queue is an io.Writer that never waits. Lines go into a bounded queue in
// memory, and one goroutine writes them to the real destination. So a slow disk
// cannot delay requests. If the queue is full, new lines are dropped and counted.
type Queue struct {
	out   io.Writer
	lines chan []byte
	done  chan struct{} // closed when the writing goroutine has ended

	bytes   atomic.Int64 // in the queue now
	dropped atomic.Int64

	mu     sync.RWMutex // guards closed, so that nothing is sent on a closed channel
	closed bool
}

// NewQueue starts the writing goroutine. Call Close to flush and stop it.
func NewQueue(out io.Writer) *Queue {
	q := &Queue{out: out, lines: make(chan []byte, maxQueuedLines), done: make(chan struct{})}
	go q.run()
	return q
}

// Write puts one line in the queue. It never fails, because the caller could do
// nothing about it: see Dropped.
func (q *Queue) Write(line []byte) (int, error) {
	q.mu.RLock() // many writers may hold this at once; only Close excludes them
	defer q.mu.RUnlock()

	size := int64(len(line))
	if q.closed || q.bytes.Add(size) > maxQueuedBytes {
		if !q.closed {
			q.bytes.Add(-size)
		}
		q.dropped.Add(1)
		return len(line), nil
	}
	select {
	case q.lines <- append([]byte(nil), line...): // slog reuses its buffer
	default:
		q.bytes.Add(-size)
		q.dropped.Add(1)
	}
	return len(line), nil
}

// Dropped returns how many lines were lost.
func (q *Queue) Dropped() int64 { return q.dropped.Load() }

func (q *Queue) run() {
	defer close(q.done)
	// The gap is reported by a logger of its own, straight to the output. It must
	// not go through the queue that has just been full.
	direct := New(q.out, slog.LevelInfo)
	var reported int64
	for line := range q.lines {
		_, err := q.out.Write(line)
		q.bytes.Add(-int64(len(line)))
		if err != nil {
			q.dropped.Add(1)
			continue
		}
		if n := q.Dropped(); n > reported && len(q.lines) == 0 {
			direct.Warn(EventLogLinesDropped, "count", n-reported, "total", n)
			reported = n
		}
	}
}

// Close writes what is left, for at most timeout. It returns how many lines were
// still waiting when it gave up. Lines written after Close are dropped.
func (q *Queue) Close(timeout time.Duration) (left int) {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		close(q.lines)
	}
	q.mu.Unlock()

	select {
	case <-q.done:
		return 0
	case <-time.After(timeout):
		// The goroutine may be stuck in Write, which cannot be interrupted. The
		// program is about to exit, which ends it.
		return len(q.lines) + 1 // and the one being written
	}
}
