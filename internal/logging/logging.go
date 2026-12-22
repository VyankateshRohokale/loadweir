// Package logging sets up structured JSON logs: one object per line, each with
// a UTC timestamp and an event name.
package logging

import (
	"io"
	"log/slog"
	"time"
)

// Event names. Tools read these logs, so treat them as a stable format.
const (
	EventStarted           = "started"
	EventShuttingDown      = "shutting_down"
	EventStopped           = "stopped"
	EventScaleUp           = "scale_up"
	EventScaleDown         = "scale_down"
	EventScaleReplace      = "scale_replace"
	EventScaleBlocked      = "scale_blocked"
	EventScaleFailed       = "scale_failed"
	EventCleanupFailed     = "cleanup_failed"
	EventRequestCompleted  = "request_completed"
	EventUpstreamError     = "upstream_error"
	EventRetry             = "retry"
	EventHealthCheckFailed = "health_check_failed"
	EventHealthChanged     = "health_changed"
	EventServerAdded       = "server_added"
	EventServerRemoved     = "server_removed"
	EventDrainStarted      = "drain_started"
	EventDrainFinished     = "drain_finished"
	EventEjectionSkipped   = "ejection_skipped"
)

// New returns a logger that writes JSON lines to w.
func New(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) > 0 {
				return a
			}
			switch a.Key {
			case slog.TimeKey:
				a.Value = slog.TimeValue(a.Value.Time().UTC())
			case slog.MessageKey:
				a.Key = "event"
			}
			return a
		},
	}))
}

// Milliseconds is a duration attribute that is easy to read and to graph.
func Milliseconds(key string, d time.Duration) slog.Attr {
	return slog.Float64(key, float64(d.Microseconds())/1000)
}
