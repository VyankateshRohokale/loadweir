// Package logtest helps tests wait for and inspect JSON log lines.
package logtest

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

// Buffer collects log output. It is safe to use from many goroutines.
type Buffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *Buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *Buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Find returns every line with this event and these fields, given as pairs:
// Find("health_changed", "server_id", "a").
func (b *Buffer) Find(event string, fields ...any) []map[string]any {
	var found []map[string]any
	for text := range strings.Lines(b.String()) {
		var line map[string]any
		if json.Unmarshal([]byte(text), &line) != nil || line["event"] != event {
			continue
		}
		match := true
		for i := 0; i+1 < len(fields); i += 2 {
			key, _ := fields[i].(string)
			match = match && line[key] == fields[i+1]
		}
		if match {
			found = append(found, line)
		}
	}
	return found
}

// WaitFor is Find for the first match, waiting up to 10 seconds for it. Lines are
// often written just after the thing they describe, so tests may have to wait.
func (b *Buffer) WaitFor(t *testing.T, event string, fields ...any) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if found := b.Find(event, fields...); len(found) > 0 {
			return found[0]
		}
	}
	t.Fatalf("no %q line with %v in the log", event, fields)
	return nil
}
