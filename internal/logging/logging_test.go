package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestLogLineFormat(t *testing.T) {
	var buf bytes.Buffer
	log := New(&buf, slog.LevelInfo)
	log.Debug("hidden")
	log.Info(EventStarted, "path", "/a\n{\"event\":\"forged\"}", Milliseconds("duration_ms", 1500*time.Microsecond))

	if n := strings.Count(buf.String(), "\n"); n != 1 {
		t.Fatalf("got %d lines, want 1: input must not be able to forge a line", n)
	}
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	if line["event"] != EventStarted || line["duration_ms"] != 1.5 {
		t.Errorf("unexpected line: %v", line)
	}
	ts, _ := line["time"].(string)
	if _, err := time.Parse(time.RFC3339Nano, ts); err != nil || !strings.HasSuffix(ts, "Z") {
		t.Errorf("time %q is not a UTC RFC 3339 timestamp", ts)
	}
}

func TestObserversSeeEverything(t *testing.T) {
	var buf bytes.Buffer
	var seen []Event
	log := New(&buf, slog.LevelError, func(e Event) { seen = append(seen, e) })
	log.Info("something", "count", 3, "name", "x")
	if len(seen) != 1 || seen[0].Name != "something" || seen[0].Fields["count"] != int64(3) || seen[0].Fields["name"] != "x" {
		t.Errorf("observed %+v", seen)
	}
	if buf.Len() != 0 {
		t.Errorf("wrote a line below the log level: %s", &buf)
	}
}
