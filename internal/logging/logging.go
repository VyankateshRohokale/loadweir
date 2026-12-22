// Package logging sets up structured JSON logs: one object per line, each with
// a UTC timestamp and an event name.
package logging

import (
	"context"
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
	EventLogLinesDropped   = "log_lines_dropped"
	EventAdminAction       = "admin_action"
	EventEjectionSkipped   = "ejection_skipped"
)

// Event is one log line, before it is turned into text.
type Event struct {
	Time   time.Time
	Name   string
	Fields map[string]any // whole numbers are int64
}

// Observer is called for every event, at any level. The log is the one place
// where everything is reported, so metrics and the dashboard listen here and do
// not need their own hooks all over the code. It must be fast and must not log.
type Observer func(Event)

// New returns a logger that writes JSON lines to w and tells each observer.
func New(w io.Writer, level slog.Level, observers ...Observer) *slog.Logger {
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{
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
	})
	if len(observers) == 0 {
		return slog.New(h)
	}
	return slog.New(&observedHandler{Handler: h, observers: observers})
}

// observedHandler passes each event to the observers and then to the embedded
// handler. Loggers made with With are not observed; this program has none.
type observedHandler struct {
	slog.Handler
	observers []Observer
}

// Enabled is always true: raising the log level must not change the metrics.
func (h *observedHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *observedHandler) Handle(ctx context.Context, r slog.Record) error {
	e := Event{Time: r.Time, Name: r.Message, Fields: make(map[string]any, r.NumAttrs())}
	r.Attrs(func(a slog.Attr) bool {
		e.Fields[a.Key] = a.Value.Any()
		return true
	})
	for _, observe := range h.observers {
		observe(e)
	}
	if !h.Handler.Enabled(ctx, r.Level) {
		return nil
	}
	return h.Handler.Handle(ctx, r)
}

// Milliseconds is a duration attribute that is easy to read and to graph.
func Milliseconds(key string, d time.Duration) slog.Attr {
	return slog.Float64(key, float64(d.Microseconds())/1000)
}
