package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/balancer"
	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

const testToken = "only-for-this-test"

// fakeServers stands in for the fleet and the provisioner.
type fakeServers struct {
	pool   *pool.Pool
	mu     sync.Mutex
	killed []string
}

func (f *fakeServers) Add(context.Context) (*pool.Server, error) {
	s := &pool.Server{ID: "new"}
	f.pool.Add(s)
	f.pool.MarkHealthy(s)
	return s, nil
}

func (f *fakeServers) Remove(_ context.Context, s *pool.Server) error {
	f.pool.Drain(s)
	f.pool.Remove(s)
	return nil
}

func (f *fakeServers) Kill(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.killed = append(f.killed, id)
	return nil
}

func setup(t *testing.T, change func(*Options), ids ...string) (*Dashboard, *pool.Pool, *fakeServers) {
	t.Helper()
	p := pool.New(&balancer.RoundRobin{})
	for _, id := range ids {
		s := &pool.Server{ID: id}
		p.Add(s)
		p.MarkHealthy(s)
	}
	f := &fakeServers{pool: p}
	opts := Options{MaxServers: 3, Token: testToken, Fleet: f, Demo: true, Killer: f,
		LoadWorkers: 2, LoadDuration: 50 * time.Millisecond}
	if change != nil {
		change(&opts)
	}
	d := New(p, NewHistory(p), http.NotFoundHandler(), logging.New(io.Discard, slog.LevelInfo), opts)
	return d, p, f
}

func do(d *Dashboard, method, path string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	d.ServeHTTP(w, r)
	return w
}

func TestAdminActionsNeedTheToken(t *testing.T) {
	actions := [][2]string{{"GET", "/api/admin"}, {"POST", "/api/servers"}, {"DELETE", "/api/servers/a"}}
	for _, a := range actions {
		d, p, _ := setup(t, nil, "a", "b")
		for name, header := range map[string]string{
			"none": "", "wrong": "Bearer nope", "empty": "Bearer ", "prefix only": "Bearer " + testToken[:5],
		} {
			if w := do(d, a[0], a[1], "Authorization", header); w.Code != http.StatusUnauthorized {
				t.Errorf("%s %s with %s token: status %d, want 401", a[0], a[1], name, w.Code)
			}
		}
		if n := len(p.Servers()); n != 2 {
			t.Errorf("%s %s changed the servers without a token", a[0], a[1])
		}
		if w := do(d, a[0], a[1], "Authorization", "Bearer "+testToken); w.Code >= 300 {
			t.Errorf("%s %s with the token: status %d", a[0], a[1], w.Code)
		}
		d.Close()

		off, _, _ := setup(t, func(o *Options) { o.Token = "" }, "a", "b")
		if w := do(off, a[0], a[1], "Authorization", "Bearer "); w.Code != http.StatusForbidden {
			t.Errorf("%s %s without a configured token: status %d, want 403", a[0], a[1], w.Code)
		}
	}
}

func TestAdminLimits(t *testing.T) {
	auth := []string{"Authorization", "Bearer " + testToken}
	d, p, _ := setup(t, nil, "a", "b")
	if w := do(d, "POST", "/api/servers", auth...); w.Code != http.StatusCreated {
		t.Errorf("add: status %d, want 201", w.Code)
	}
	if w := do(d, "POST", "/api/servers", auth...); w.Code != http.StatusConflict {
		t.Errorf("add above the maximum: status %d, want 409", w.Code)
	}
	for id, want := range map[string]int{"nope": 404, "a": 202} {
		if w := do(d, "DELETE", "/api/servers/"+id, auth...); w.Code != want {
			t.Errorf("remove %s: status %d, want %d", id, w.Code, want)
		}
	}
	d.Close() // waits for the drain
	if n := len(p.Servers()); n != 2 {
		t.Errorf("%d servers, want 2", n)
	}

	last, _, _ := setup(t, nil, "a")
	if w := do(last, "DELETE", "/api/servers/a", auth...); w.Code != http.StatusConflict {
		t.Errorf("remove the last server: status %d, want 409", w.Code)
	}
}

func TestDemoButtonsAreLimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, f := setup(t, nil, "a", "b", "c")
		if w := do(d, "POST", "/api/demo/kill"); w.Code != http.StatusAccepted {
			t.Fatalf("first kill: status %d", w.Code)
		}
		w := do(d, "POST", "/api/demo/kill")
		if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "15" {
			t.Errorf("second kill: status %d, Retry-After %q", w.Code, w.Header().Get("Retry-After"))
		}
		time.Sleep(killEvery)
		do(d, "POST", "/api/demo/kill")
		time.Sleep(killEvery)
		// The pool still calls all three healthy, but two were killed.
		if w := do(d, "POST", "/api/demo/kill"); w.Code != http.StatusConflict {
			t.Errorf("killing the last server: status %d, want 409", w.Code)
		}
		if len(f.killed) != 2 || f.killed[0] == f.killed[1] {
			t.Errorf("killed %v, want two different servers", f.killed)
		}
	})
}

func TestDemoCanBeTurnedOff(t *testing.T) {
	d, _, f := setup(t, func(o *Options) { o.Demo = false }, "a", "b")
	for _, path := range []string{"/api/demo/kill", "/api/demo/load"} {
		if w := do(d, "POST", path); w.Code < 400 {
			t.Errorf("%s: status %d although the demo is off", path, w.Code)
		}
	}
	if len(f.killed) != 0 {
		t.Error("a server was killed")
	}
}

func TestDemoLoadStopsByItself(t *testing.T) {
	var hits, cutOff atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(20 * time.Millisecond)
		if r.Context().Err() != nil {
			cutOff.Add(1)
		}
	}))
	defer target.Close()
	d, _, _ := setup(t, func(o *Options) { o.LoadTarget = target.URL }, "a")
	if w := do(d, "POST", "/api/demo/load"); w.Code != http.StatusAccepted {
		t.Fatalf("status %d", w.Code)
	}
	d.work.Wait() // returns only because the load ends
	if hits.Load() == 0 {
		t.Error("no load was sent")
	}
	if n := cutOff.Load(); n != 0 {
		t.Errorf("%d requests were cut off", n)
	}
}

func TestOtherWebsitesCannotPressButtons(t *testing.T) {
	d, _, f := setup(t, nil, "a", "b")
	if w := do(d, "POST", "/api/demo/kill", "Sec-Fetch-Site", "cross-site"); w.Code != http.StatusForbidden {
		t.Errorf("status %d, want 403", w.Code)
	}
	if len(f.killed) != 0 {
		t.Error("a server was killed")
	}
}

func TestStateShowsTrafficAndNeverTheToken(t *testing.T) {
	d, p, _ := setup(t, nil, "a", "b")
	log := logging.New(io.Discard, slog.LevelInfo, d.history.Observe)
	begin := time.Unix(1000, 0)
	for i := range 20 {
		status := 200
		if i == 0 {
			status = 502
		}
		log.Info(logging.EventRequestCompleted, "server_id", "a", "status", status, "aborted_by", "",
			logging.Milliseconds("duration_ms", time.Duration(i+1)*time.Millisecond))
	}
	log.Warn(logging.EventHealthChanged, "server_id", "b", "from", "healthy", "to", "unhealthy")
	d.history.roll(begin)
	d.history.roll(begin.Add(time.Second))

	w := do(d, "GET", "/api/state?since=0")
	if strings.Contains(w.Body.String(), testToken) {
		t.Fatal("the state contains the admin token")
	}
	var got struct {
		Points  []Point
		Events  []Note
		Servers []serverView
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Points) != 2 {
		t.Fatalf("%d points, want 2", len(got.Points))
	}
	if first := got.Points[0]; first.Requests != 20 || first.Errors != 1 || first.P95 == nil || *first.P95 != 19 || first.Healthy != 2 {
		t.Errorf("first point = %+v", first)
	}
	if got.Points[1].Requests != 0 || got.Points[1].P95 != nil {
		t.Errorf("the quiet second = %+v", got.Points[1])
	}
	if len(got.Servers) != 2 || got.Servers[0].Requests != 20 || got.Servers[0].Errors != 1 {
		t.Errorf("servers = %+v", got.Servers)
	}
	if len(got.Events) != 1 || got.Events[0].Text != "b became unhealthy" {
		t.Errorf("events = %+v", got.Events)
	}

	if w := do(d, "GET", "/api/state?since=1000"); strings.Count(w.Body.String(), `"t":`) != 1 {
		t.Error("since did not leave out the older point")
	}
	for i := range int64(maxPoints + 10) {
		d.history.roll(begin.Add(time.Duration(i) * time.Second))
	}
	if points, _, _ := d.history.view(0); len(points) != maxPoints {
		t.Errorf("%d points kept, want %d", len(points), maxPoints)
	}
	_ = p
}

func TestPageIsServed(t *testing.T) {
	d, _, _ := setup(t, nil, "a")
	w := do(d, "GET", "/")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Loadweir") {
		t.Errorf("status %d", w.Code)
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'self'") {
		t.Error("no content security policy")
	}
}
