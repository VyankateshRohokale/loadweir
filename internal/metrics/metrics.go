// Package metrics exposes the load balancer's state to Prometheus.
package metrics

import (
	"net/http"
	"slices"
	"strconv"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// Metrics counts log events and reads the pool. Pass Observe to logging.New.
type Metrics struct {
	pool    *pool.Pool
	handler http.Handler

	requests *prometheus.CounterVec
	duration prometheus.Histogram
	retries  prometheus.Counter
	scaling  *prometheus.CounterVec

	// These have a "server" label. See forgetRemoved.
	serverRequests *prometheus.CounterVec
	serverErrors   *prometheus.CounterVec
	serverLatency  *prometheus.HistogramVec
	healthChanges  *prometheus.CounterVec

	mu   sync.Mutex // guards seen
	seen map[string]bool
}

// New returns the metrics for p. droppedLines returns how many log lines were lost.
func New(p *pool.Pool, droppedLines func() int64) *Metrics {
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
	}
	m := &Metrics{
		pool:     p,
		seen:     make(map[string]bool),
		requests: counter("loadweir_requests_total", "Finished client requests by the status code sent.", "code"),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "loadweir_request_duration_seconds", Help: "Time from receiving a request to finishing its response.",
		}),
		retries: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "loadweir_retries_total", Help: "Attempts repeated on another server.",
		}),
		scaling:        counter("loadweir_scaling_events_total", "Autoscaler decisions and failures.", "action"),
		serverRequests: counter("loadweir_server_requests_total", "Requests whose final attempt went to this server.", "server"),
		serverErrors:   counter("loadweir_server_errors_total", "Failed attempts on this server, including ones that were retried.", "server"),
		serverLatency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "loadweir_server_latency_seconds", Help: "Time until this server began its response.",
		}, []string{"server"}),
		healthChanges: counter("loadweir_health_changes_total", "Changes of health state.", "server", "to"),
	}
	for _, action := range scalingActions { // so that a rate can be computed from the start
		m.scaling.WithLabelValues(action)
	}

	// Our own registry holds only what is listed here, unlike the global default.
	reg := prometheus.NewRegistry()
	reg.MustRegister(m.requests, m.duration, m.retries, m.scaling, m.serverRequests,
		m.serverErrors, m.serverLatency, m.healthChanges, poolCollector{p}, collectors.NewGoCollector(),
		prometheus.NewCounterFunc(prometheus.CounterOpts{
			Name: "loadweir_log_lines_dropped_total", Help: "Log lines lost because the log could not be written fast enough.",
		}, func() float64 { return float64(droppedLines()) }))
	m.handler = promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
	return m
}

var scalingActions = map[string]string{
	logging.EventScaleUp:      "up",
	logging.EventScaleDown:    "down",
	logging.EventScaleReplace: "replace",
	logging.EventScaleBlocked: "blocked",
	logging.EventScaleFailed:  "failed",
}

// ServeHTTP serves the metrics page.
func (m *Metrics) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.forgetRemoved()
	m.handler.ServeHTTP(w, r)
}

// Observe is a logging.Observer.
func (m *Metrics) Observe(e logging.Event) {
	server, _ := e.Fields["server_id"].(string)
	switch e.Name {
	case logging.EventRequestCompleted:
		status, _ := e.Fields["status"].(int64)
		m.requests.WithLabelValues(strconv.FormatInt(status, 10)).Inc()
		m.duration.Observe(seconds(e.Fields["duration_ms"]))
		if server == "" {
			return
		}
		m.remember(server)
		m.serverRequests.WithLabelValues(server).Inc()
		if status >= 500 || e.Fields["aborted_by"] == "server" {
			m.serverErrors.WithLabelValues(server).Inc()
		}
		if s := seconds(e.Fields["server_ms"]); s > 0 { // 0 means it never answered
			m.serverLatency.WithLabelValues(server).Observe(s)
		}
	case logging.EventRetry:
		m.retries.Inc()
		if from, ok := e.Fields["from_server"].(string); ok {
			m.remember(from)
			m.serverErrors.WithLabelValues(from).Inc()
		}
	case logging.EventHealthChanged:
		to, _ := e.Fields["to"].(string)
		m.remember(server)
		m.healthChanges.WithLabelValues(server, to).Inc()
	default:
		if action, ok := scalingActions[e.Name]; ok {
			m.scaling.WithLabelValues(action).Inc()
		}
	}
}

func seconds(ms any) float64 {
	v, _ := ms.(float64)
	return v / 1000
}

func (m *Metrics) remember(server string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seen[server] = true
}

// forgetRemoved deletes the series of servers that have left. Every server gets
// a new ID, so without this the number of series would grow forever.
func (m *Metrics) forgetRemoved() {
	current := m.pool.Servers()
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.seen {
		if slices.ContainsFunc(current, func(s *pool.Server) bool { return s.ID == id }) {
			continue
		}
		label := prometheus.Labels{"server": id}
		m.serverRequests.DeletePartialMatch(label)
		m.serverErrors.DeletePartialMatch(label)
		m.serverLatency.DeletePartialMatch(label)
		m.healthChanges.DeletePartialMatch(label)
		delete(m.seen, id)
	}
}

// poolCollector reads the pool each time Prometheus asks, so these values can
// never be out of date.
type poolCollector struct{ pool *pool.Pool }

var (
	serversDesc = prometheus.NewDesc("loadweir_servers",
		"Number of servers in each state.", []string{"state"}, nil)
	inFlightDesc = prometheus.NewDesc("loadweir_server_in_flight",
		"Requests this server is handling now.", []string{"server"}, nil)
)

func (c poolCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- serversDesc
	ch <- inFlightDesc
}

func (c poolCollector) Collect(ch chan<- prometheus.Metric) {
	counts := map[pool.State]int{
		pool.StateStarting: 0, pool.StateHealthy: 0, pool.StateUnhealthy: 0, pool.StateDraining: 0,
	}
	for _, s := range c.pool.Servers() {
		counts[s.State()]++
		ch <- prometheus.MustNewConstMetric(inFlightDesc, prometheus.GaugeValue, float64(s.InFlight()), s.ID)
	}
	for state, n := range counts {
		ch <- prometheus.MustNewConstMetric(serversDesc, prometheus.GaugeValue, float64(n), state.String())
	}
}
