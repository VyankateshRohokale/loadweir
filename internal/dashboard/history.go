package dashboard

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

const (
	maxPoints    = 300  // five minutes, one point per second
	maxNotes     = 30   // entries in the event list
	maxDurations = 5000 // per second, to bound memory under heavy load
)

// Point is one second of traffic.
type Point struct {
	Time     int64    `json:"t"` // Unix seconds
	Requests int      `json:"requests"`
	Errors   int      `json:"errors"`
	P95      *float64 `json:"p95_ms"` // nil if there were no requests
	Healthy  int      `json:"healthy"`
}

// Note is one entry in the event list.
type Note struct {
	Time time.Time `json:"time"`
	Kind string    `json:"kind"` // good, bad or info
	Text string    `json:"text"`
}

type serverCount struct{ requests, errors int64 }

// History collects what the dashboard shows. Pass Observe to logging.New.
type History struct {
	pool *pool.Pool

	mu        sync.Mutex // guards the fields below
	points    []Point
	notes     []Note // newest first
	servers   map[string]*serverCount
	current   Point // the second that is not over yet
	durations []float64
}

// NewHistory returns an empty History. Call Run to fill it.
func NewHistory(p *pool.Pool) *History {
	return &History{pool: p, servers: make(map[string]*serverCount)}
}

// Run closes one point per second until ctx ends.
func (h *History) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			h.roll(now)
		}
	}
}

func (h *History) roll(now time.Time) {
	servers := h.pool.Servers()
	h.mu.Lock()
	defer h.mu.Unlock()

	point := h.current
	point.Time = now.Unix()
	if n := len(h.durations); n > 0 {
		slices.Sort(h.durations)
		p95 := h.durations[(n*95+99)/100-1]
		point.P95 = &p95
	}
	left := make(map[string]*serverCount) // forget servers that are gone
	for _, s := range servers {
		if s.State() == pool.StateHealthy {
			point.Healthy++
		}
		if c, ok := h.servers[s.ID]; ok {
			left[s.ID] = c
		}
	}
	h.servers = left
	if h.points = append(h.points, point); len(h.points) > maxPoints {
		h.points = slices.Delete(h.points, 0, len(h.points)-maxPoints)
	}
	h.current, h.durations = Point{}, h.durations[:0]
}

// Observe is a logging.Observer.
func (h *History) Observe(e logging.Event) {
	if e.Name == logging.EventRequestCompleted {
		h.countRequest(e)
		return
	}
	if kind, text := describe(e); text != "" {
		h.AddNote(e.Time, kind, text)
	}
}

func (h *History) countRequest(e logging.Event) {
	status, _ := e.Fields["status"].(int64)
	failed := status >= 500 || e.Fields["aborted_by"] == "server"
	ms, _ := e.Fields["duration_ms"].(float64)
	id, _ := e.Fields["server_id"].(string)

	h.mu.Lock()
	defer h.mu.Unlock()
	c, ok := h.servers[id]
	if !ok {
		c = &serverCount{}
		h.servers[id] = c
	}
	c.requests++
	h.current.Requests++
	if failed {
		c.errors++
		h.current.Errors++
	}
	if len(h.durations) < maxDurations {
		h.durations = append(h.durations, ms)
	}
}

// AddNote puts an entry at the top of the event list.
func (h *History) AddNote(at time.Time, kind, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notes = slices.Insert(h.notes, 0, Note{Time: at, Kind: kind, Text: text})
	if len(h.notes) > maxNotes {
		h.notes = h.notes[:maxNotes]
	}
}

// describe turns an event into a sentence, or returns "" for one that is not
// worth showing.
func describe(e logging.Event) (kind, text string) {
	id, reason := e.Fields["server_id"], e.Fields["reason"]
	switch e.Name {
	case logging.EventScaleUp:
		return "info", fmt.Sprintf("Scaling up: %v", reason)
	case logging.EventScaleDown:
		return "info", fmt.Sprintf("Scaling down, removing %v: %v", id, reason)
	case logging.EventScaleReplace:
		return "info", fmt.Sprintf("Replacing %v: %v", id, reason)
	case logging.EventScaleBlocked:
		return "bad", fmt.Sprintf("Already at the maximum number of servers: %v", reason)
	case logging.EventScaleFailed:
		return "bad", "A scaling step failed; see the log"
	case logging.EventServerAdded:
		return "good", fmt.Sprintf("%v started and is taking traffic", id)
	case logging.EventDrainStarted:
		return "info", fmt.Sprintf("%v is draining with %v requests in flight", id, e.Fields["in_flight"])
	case logging.EventServerRemoved:
		return "info", fmt.Sprintf("%v stopped", id)
	case logging.EventHealthChanged:
		switch {
		case e.Fields["to"] == "unhealthy":
			return "bad", fmt.Sprintf("%v became unhealthy", id)
		case e.Fields["from"] == "unhealthy":
			return "good", fmt.Sprintf("%v recovered", id)
		}
	}
	return "", ""
}

// serverView is one row of the server table.
type serverView struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	InFlight int64  `json:"in_flight"`
	Requests int64  `json:"requests"`
	Errors   int64  `json:"errors"`
}

// view returns the points after since, all notes, and one row per server.
func (h *History) view(since int64) ([]Point, []Note, []serverView) {
	servers := h.pool.Servers()
	h.mu.Lock()
	defer h.mu.Unlock()

	first := slices.IndexFunc(h.points, func(p Point) bool { return p.Time > since })
	points := []Point{} // not nil, so that it becomes [] and not null in JSON
	if first >= 0 {
		points = slices.Clone(h.points[first:])
	}
	rows := make([]serverView, 0, len(servers))
	for _, s := range servers {
		row := serverView{ID: s.ID, State: s.State().String(), InFlight: s.InFlight()}
		if c, ok := h.servers[s.ID]; ok {
			row.Requests, row.Errors = c.requests, c.errors
		}
		rows = append(rows, row)
	}
	return points, append([]Note{}, h.notes...), rows
}
