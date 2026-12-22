package logging

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// gate is a writer that blocks while it is locked.
type gate struct {
	sync.Mutex
	buf bytes.Buffer
}

func (g *gate) Write(p []byte) (int, error) {
	g.Lock()
	defer g.Unlock()
	return g.buf.Write(p)
}

func TestQueueKeepsOrderAndFlushes(t *testing.T) {
	var out bytes.Buffer
	q := NewQueue(&out)
	var want strings.Builder
	line := make([]byte, 0, 32) // reused, as slog does
	for i := range 5000 {
		line = fmt.Appendf(line[:0], "line %d\n", i)
		want.Write(line)
		_, _ = q.Write(line)
	}
	if left := q.Close(5 * time.Second); left != 0 {
		t.Errorf("%d lines left", left)
	}
	if out.String() != want.String() || q.Dropped() != 0 {
		t.Errorf("lines are missing, changed or out of order; %d dropped", q.Dropped())
	}
	_, _ = q.Write([]byte("late\n")) // must not panic
	if q.Dropped() != 1 {
		t.Error("a line after Close was not counted as dropped")
	}
}

func TestFullQueueDropsAndCounts(t *testing.T) {
	for name, tc := range map[string]struct{ size, send, minDropped int }{
		"too many lines": {10, maxQueuedLines + 100, 99}, // one line may already be on its way
		"too many bytes": {1 << 20, 20, 11},
	} {
		t.Run(name, func(t *testing.T) {
			g := &gate{}
			g.Lock()
			q := NewQueue(g)
			line := []byte(strings.Repeat("x", tc.size-1) + "\n")
			for range tc.send {
				_, _ = q.Write(line)
			}
			dropped := int(q.Dropped())
			if dropped < tc.minDropped || dropped > tc.minDropped+1 {
				t.Errorf("%d dropped, want %d or one more", dropped, tc.minDropped)
			}
			g.Unlock()
			if left := q.Close(5 * time.Second); left != 0 {
				t.Errorf("%d lines left", left)
			}
			out := g.buf.String()
			if got := strings.Count(out, string(line)); got != tc.send-dropped {
				t.Errorf("%d lines written, want %d", got, tc.send-dropped)
			}
			if want := fmt.Sprintf(`"event":"log_lines_dropped","count":%d,"total":%d`, dropped, dropped); !strings.Contains(out, want) {
				t.Errorf("the log does not say %s", want)
			}
		})
	}
}

// blocked never finishes a write until release is closed.
type blocked struct{ release chan struct{} }

func (b blocked) Write(p []byte) (int, error) { <-b.release; return len(p), nil }

func TestCloseHasATimeLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // a fake clock, so this takes no time
		b := blocked{make(chan struct{})}
		q := NewQueue(b)
		for range 3 {
			_, _ = q.Write([]byte("x\n"))
		}
		synctest.Wait()
		begin := time.Now()
		if left := q.Close(2 * time.Second); left != 3 {
			t.Errorf("%d lines left, want 3", left)
		}
		if d := time.Since(begin); d != 2*time.Second {
			t.Errorf("Close took %v, want 2s", d)
		}
		close(b.release)
	})
}

type broken struct{}

func (broken) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestFailedWritesAreCounted(t *testing.T) {
	q := NewQueue(broken{})
	New(q, slog.LevelInfo).Info("x")
	q.Close(5 * time.Second)
	if q.Dropped() != 1 {
		t.Errorf("%d dropped, want 1", q.Dropped())
	}
}
