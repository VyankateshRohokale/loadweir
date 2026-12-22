package dashboard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// killEvery is how often visitors may kill a server.
const killEvery = 15 * time.Second

// limiter allows one use per period, shared by all visitors. A limit per
// address would be easy to get around: behind a hosting provider the address
// comes from a header that the client can partly choose.
type limiter struct {
	every time.Duration

	mu   sync.Mutex // guards last
	last time.Time
}

// allow reports whether to go ahead and, if not, how long to wait.
func (l *limiter) allow() (ok bool, wait time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if wait := l.every - time.Since(l.last); wait > 0 && !l.last.IsZero() {
		return false, wait
	}
	l.last = time.Now()
	return true, 0
}

// limited wraps a handler that anyone may call.
func limited(l *limiter, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ok, wait := l.allow()
		if !ok {
			seconds := int(math.Ceil(wait.Seconds()))
			w.Header().Set("Retry-After", strconv.Itoa(seconds))
			fail(w, http.StatusTooManyRequests, fmt.Sprintf("Used a moment ago. Try again in %d seconds.", seconds))
			return
		}
		next(w, r)
	}
}

// startLoad sends requests through the load balancer for a while.
func (d *Dashboard) startLoad(w http.ResponseWriter, _ *http.Request) {
	d.history.AddNote(time.Now(), "info", fmt.Sprintf("Demo load started: %d clients for %v", d.opts.LoadWorkers, d.opts.LoadDuration))
	ctx, cancel := context.WithTimeout(d.workCtx, d.opts.LoadDuration)
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{MaxIdleConnsPerHost: d.opts.LoadWorkers},
	}
	d.work.Go(func() {
		defer cancel()
		defer client.CloseIdleConnections()
		var wg sync.WaitGroup
		for range d.opts.LoadWorkers {
			wg.Go(func() {
				for ctx.Err() == nil {
					// workCtx, so the last requests finish when the time is up.
					visit(d.workCtx, client, d.opts.LoadTarget)
				}
			})
		}
		wg.Wait()
	})
	w.WriteHeader(http.StatusAccepted)
}

func visit(ctx context.Context, client *http.Client, url string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return
	}
	res, err := client.Do(req)
	if err != nil {
		select { // do not spin if the load balancer cannot be reached
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
		}
		return
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
}

var errLastServer = errors.New("only one healthy server is left")

// killServer crashes the busiest server, but never the last healthy one.
func (d *Dashboard) killServer(w http.ResponseWriter, r *http.Request) {
	id, err := d.killOne(r.Context())
	switch {
	case errors.Is(err, errLastServer):
		fail(w, http.StatusConflict, "Only one healthy server is left. Wait for a replacement.")
	case err != nil:
		fail(w, http.StatusBadGateway, "The server could not be killed.")
	default:
		// Only shown here. The log must show just the symptoms: see package fault.
		d.history.AddNote(time.Now(), "bad", fmt.Sprintf("A visitor killed %s", id))
		w.WriteHeader(http.StatusAccepted)
	}
}

func (d *Dashboard) killOne(ctx context.Context) (id string, err error) {
	d.killMu.Lock()
	defer d.killMu.Unlock()

	// A killed server still counts as healthy until a check notices, so
	// remember them. Otherwise two quick kills could take the last two.
	var alive []*pool.Server
	stillThere := make(map[*pool.Server]bool)
	for _, s := range d.pool.Servers() {
		if d.killed[s] {
			stillThere[s] = true
		} else if s.State() == pool.StateHealthy {
			alive = append(alive, s)
		}
	}
	d.killed = stillThere
	if len(alive) < 2 {
		return "", errLastServer
	}
	victim := alive[0]
	for _, s := range alive[1:] {
		if s.InFlight() > victim.InFlight() {
			victim = s
		}
	}
	if err := d.opts.Killer.Kill(ctx, victim.ID); err != nil {
		return "", err
	}
	d.killed[victim] = true
	return victim.ID, nil
}
