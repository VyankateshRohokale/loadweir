package metrics

import (
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/balancer"
	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

func scrape(m *Metrics) string {
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	return w.Body.String()
}

func TestMetrics(t *testing.T) {
	a, b := &pool.Server{ID: "a"}, &pool.Server{ID: "b"}
	p := pool.New(&balancer.RoundRobin{}, a, b)
	p.MarkHealthy(a)
	p.Acquire()
	m := New(p, func() int64 { return 7 })
	log := logging.New(io.Discard, slog.LevelError, m.Observe)

	done := func(server string, status int, abortedBy string) {
		log.Info(logging.EventRequestCompleted, "server_id", server, "status", status, "aborted_by", abortedBy,
			logging.Milliseconds("duration_ms", 30*time.Millisecond), logging.Milliseconds("server_ms", 20*time.Millisecond))
	}
	done("a", 200, "")
	done("a", 200, "server")
	done("b", 500, "")
	done("", 503, "")
	log.Warn(logging.EventRetry, "from_server", "b", "to_server", "a")
	log.Warn(logging.EventHealthChanged, "server_id", "b", "to", "unhealthy")
	log.Info(logging.EventScaleUp)

	page := scrape(m)
	for _, want := range []string{
		`loadweir_requests_total{code="200"} 2`,
		`loadweir_requests_total{code="503"} 1`,
		`loadweir_request_duration_seconds_count 4`,
		`loadweir_request_duration_seconds_bucket{le="0.025"} 0`,
		`loadweir_request_duration_seconds_bucket{le="0.05"} 4`,
		`loadweir_retries_total 1`,
		`loadweir_log_lines_dropped_total 7`,
		`loadweir_scaling_events_total{action="up"} 1`,
		`loadweir_scaling_events_total{action="down"} 0`,
		`loadweir_server_requests_total{server="a"} 2`,
		`loadweir_server_errors_total{server="a"} 1`,
		`loadweir_server_errors_total{server="b"} 2`,
		`loadweir_server_latency_seconds_count{server="a"} 2`,
		`loadweir_health_changes_total{server="b",to="unhealthy"} 1`,
		`loadweir_servers{state="healthy"} 1`,
		`loadweir_servers{state="starting"} 1`,
		`loadweir_servers{state="draining"} 0`,
		`loadweir_server_in_flight{server="a"} 1`,
	} {
		if !strings.Contains(page, want+"\n") {
			t.Errorf("missing %s", want)
		}
	}

	p.Remove(b)
	page = scrape(m)
	if strings.Contains(page, `server="b"`) {
		t.Error("a removed server still has metrics")
	}
	if !strings.Contains(page, `loadweir_server_requests_total{server="a"} 2`) {
		t.Error("removing b also removed a")
	}
}
