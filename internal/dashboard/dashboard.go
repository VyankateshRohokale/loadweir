// Package dashboard serves the live web page, its data, and the buttons on it.
//
// There are two kinds of button. Demo buttons are for any visitor: they are
// rate limited and off by default. Admin actions change the servers for good
// and need a token.
package dashboard

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// The page is compiled into the program, so there are no files to deploy.
//
//go:embed web
var webFiles embed.FS

// Fleet starts and removes servers.
type Fleet interface {
	Add(ctx context.Context) (*pool.Server, error)
	Remove(ctx context.Context, s *pool.Server) error
}

// Killer crashes a server.
type Killer interface {
	Kill(ctx context.Context, id string) error
}

// Options configures the dashboard.
type Options struct {
	Algorithm  string `json:"algorithm"`
	Autoscale  bool   `json:"autoscale"`
	MinServers int    `json:"min_servers"`
	MaxServers int    `json:"max_servers"` // also the limit for adding by hand

	Token string `json:"-"` // for admin actions; empty turns them off
	Fleet Fleet  `json:"-"` // nil if servers cannot be started here

	Demo         bool          `json:"demo"` // show the demo buttons
	Killer       Killer        `json:"-"`
	LoadTarget   string        `json:"-"` // URL that demo load is sent to
	LoadWorkers  int           `json:"load_workers"`
	LoadDuration time.Duration `json:"-"`
}

// Dashboard is an http.Handler. Call Close after its last request.
type Dashboard struct {
	pool    *pool.Pool
	history *History
	log     *slog.Logger
	opts    Options
	handler http.Handler

	// Work that goes on after its request was answered.
	work     sync.WaitGroup
	workCtx  context.Context
	stopWork context.CancelFunc

	killMu sync.Mutex // guards killed
	killed map[*pool.Server]bool
}

// New returns a Dashboard. metrics serves /metrics.
func New(p *pool.Pool, h *History, metrics http.Handler, log *slog.Logger, opts Options) *Dashboard {
	d := &Dashboard{pool: p, history: h, log: log, opts: opts}
	d.workCtx, d.stopWork = context.WithCancel(context.Background())

	web, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err) // impossible: the folder is compiled in
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(web))
	mux.Handle("GET /metrics", metrics)
	mux.HandleFunc("GET /api/state", d.state)
	if opts.Demo {
		mux.HandleFunc("POST /api/demo/load", limited(&limiter{every: opts.LoadDuration + 5*time.Second}, d.startLoad))
		mux.HandleFunc("POST /api/demo/kill", limited(&limiter{every: killEvery}, d.killServer))
	}
	mux.HandleFunc("GET /api/admin", d.admin(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent) // lets the page check a token
	}))
	if opts.Fleet != nil {
		mux.HandleFunc("POST /api/servers", d.admin(d.addServer))
		mux.HandleFunc("DELETE /api/servers/{id}", d.admin(d.removeServer))
	}
	// Other websites must not be able to press the buttons through a visitor's
	// browser, and the page must not run code from anywhere else.
	d.handler = http.NewCrossOriginProtection().Handler(secureHeaders(mux))
	return d
}

func (d *Dashboard) ServeHTTP(w http.ResponseWriter, r *http.Request) { d.handler.ServeHTTP(w, r) }

// Close stops demo load, ends drains that were started by hand, and waits.
func (d *Dashboard) Close() {
	d.stopWork()
	d.work.Wait()
}

func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// admin lets a request through only with the right token. The token is sent in
// a header and never in a cookie, so a browser cannot attach it by itself.
func (d *Dashboard) admin(next http.HandlerFunc) http.HandlerFunc {
	want := sha256.Sum256([]byte(d.opts.Token))
	return func(w http.ResponseWriter, r *http.Request) {
		if d.opts.Token == "" {
			fail(w, http.StatusForbidden, "Admin actions are turned off on this server.")
			return
		}
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		got := sha256.Sum256([]byte(token))
		// A plain == stops at the first difference, and that timing could help
		// someone guess. Hashing first also hides the length.
		if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			fail(w, http.StatusUnauthorized, "Wrong token.")
			return
		}
		next(w, r)
	}
}

func (d *Dashboard) state(w http.ResponseWriter, r *http.Request) {
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64) // 0 means everything
	points, notes, servers := d.history.view(since)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"options":      d.opts,
		"load_seconds": d.opts.LoadDuration.Seconds(),
		"admin":        d.opts.Token != "" && d.opts.Fleet != nil,
		"points":       points,
		"events":       notes,
		"servers":      servers,
	})
}

func (d *Dashboard) addServer(w http.ResponseWriter, r *http.Request) {
	if len(d.pool.Servers()) >= d.opts.MaxServers {
		fail(w, http.StatusConflict, "Already at the maximum number of servers.")
		return
	}
	s, err := d.opts.Fleet.Add(r.Context())
	if err != nil {
		d.log.Error(logging.EventScaleFailed, "error", err.Error())
		fail(w, http.StatusBadGateway, "The server could not be started; see the log.")
		return
	}
	d.log.Info(logging.EventAdminAction, "action", "add_server", "server_id", s.ID)
	w.WriteHeader(http.StatusCreated)
}

func (d *Dashboard) removeServer(w http.ResponseWriter, r *http.Request) {
	var target *pool.Server
	healthyOthers := 0
	for _, s := range d.pool.Servers() {
		if s.ID == r.PathValue("id") {
			target = s
		} else if s.State() == pool.StateHealthy {
			healthyOthers++
		}
	}
	switch {
	case target == nil || target.State() == pool.StateDraining:
		fail(w, http.StatusNotFound, "No such server, or it is already draining.")
		return
	case healthyOthers == 0:
		fail(w, http.StatusConflict, "This is the last healthy server.")
		return
	}
	d.log.Info(logging.EventAdminAction, "action", "remove_server", "server_id", target.ID)
	d.work.Go(func() { // draining can take a while, so answer now
		if err := d.opts.Fleet.Remove(d.workCtx, target); err != nil {
			d.log.Error(logging.EventScaleFailed, "server_id", target.ID, "error", err.Error())
		}
	})
	w.WriteHeader(http.StatusAccepted)
}

// fail sends an error message that the page can show.
func fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
