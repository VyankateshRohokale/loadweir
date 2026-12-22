package fleet

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/autoscale"
	"github.com/VyankateshRohokale/loadweir/internal/balancer"
	"github.com/VyankateshRohokale/loadweir/internal/demo"
	"github.com/VyankateshRohokale/loadweir/internal/health"
	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/logging/logtest"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
	"github.com/VyankateshRohokale/loadweir/internal/provision"
	"github.com/VyankateshRohokale/loadweir/internal/proxy"
)

type setup struct {
	fleet   *Fleet
	pool    *pool.Pool
	logs    *logtest.Buffer
	url     string
	servers []*pool.Server
}

func start(t *testing.T, count int, serviceTime, drainTimeout time.Duration) *setup {
	t.Helper()
	logs := &logtest.Buffer{}
	log := logging.New(logs, slog.LevelInfo)
	p := pool.New(&balancer.RoundRobin{})
	checker := health.New(p, log, health.Options{Path: "/healthz", Timeout: time.Second,
		FailureThreshold: 3, RecoveryThreshold: 2, PassiveFailureThreshold: 5})
	prov := provision.NewInProcess(demo.Options{ServiceTime: serviceTime, MaxConcurrent: 100})
	f := New(p, prov, checker, log, Options{StartTimeout: 5 * time.Second, DrainTimeout: drainTimeout})
	lb := httptest.NewServer(proxy.New(p, checker, autoscale.NewLatency(time.Second), log, proxy.Options{
		DialTimeout: time.Second, ResponseHeaderTimeout: 5 * time.Second}))
	t.Cleanup(func() { lb.Close(); _ = f.Close() })

	s := &setup{fleet: f, pool: p, logs: logs, url: lb.URL}
	for range count {
		srv, err := f.Add(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		s.servers = append(s.servers, srv)
	}
	return s
}

// POST is used because it is never retried: a retry would hide a dropped request.
func post(url string) (int, error) {
	res, err := http.Post(url, "text/plain", strings.NewReader("x"))
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()
	_, err = io.Copy(io.Discard, res.Body)
	return res.StatusCode, err
}

func TestScaleDownDropsNoRequests(t *testing.T) {
	s := start(t, 4, 5*time.Millisecond, 10*time.Second)
	var total, failed atomic.Int64
	quit := make(chan struct{})
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for {
				select {
				case <-quit:
					return
				default:
				}
				total.Add(1)
				if code, err := post(s.url); err != nil || code != http.StatusOK {
					failed.Add(1)
				}
			}
		})
	}
	for _, srv := range s.servers[:3] {
		time.Sleep(50 * time.Millisecond)
		if err := s.fleet.Remove(t.Context(), srv); err != nil {
			t.Error(err)
		}
	}
	time.Sleep(50 * time.Millisecond)
	close(quit)
	wg.Wait()

	if failed.Load() != 0 {
		t.Errorf("%d of %d requests failed", failed.Load(), total.Load())
	}
	if n := len(s.logs.Find(logging.EventDrainFinished, "cut_off", 0.0)); n != 3 {
		t.Errorf("%d clean drains, want 3", n)
	}
	if n := len(s.pool.Servers()); n != 1 {
		t.Errorf("%d servers left, want 1", n)
	}
	t.Logf("%d requests, %d failed", total.Load(), failed.Load())
}

func TestDrainTimeoutCutsOffRequests(t *testing.T) {
	s := start(t, 1, time.Minute, 50*time.Millisecond)
	result := make(chan int, 1)
	go func() { code, _ := post(s.url); result <- code }()
	for s.servers[0].InFlight() == 0 {
		time.Sleep(time.Millisecond)
	}
	if err := s.fleet.Remove(t.Context(), s.servers[0]); err != nil {
		t.Fatal(err)
	}
	s.logs.WaitFor(t, logging.EventDrainFinished, "cut_off", 1.0)
	if code := <-result; code != http.StatusBadGateway {
		t.Errorf("the request that was cut off got %d, want 502", code)
	}
}

func TestAddedServerGetsANewID(t *testing.T) {
	s := start(t, 2, 0, time.Second)
	if err := s.fleet.Remove(t.Context(), s.servers[1]); err != nil {
		t.Fatal(err)
	}
	if err := s.fleet.Remove(t.Context(), s.servers[1]); err == nil {
		t.Error("the same server was removed twice")
	}
	srv, err := s.fleet.Add(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if srv.ID != "s3" || srv.State() != pool.StateHealthy {
		t.Errorf("got %s in state %v, want a healthy s3", srv.ID, srv.State())
	}
}

// neverReady also checks that the server is not in the pool while it starts.
type neverReady struct {
	t    *testing.T
	pool *pool.Pool
}

func (n neverReady) WaitReady(context.Context, *pool.Server) error {
	if len(n.pool.Servers()) != 0 {
		n.t.Error("a server that is still starting is already in the pool")
	}
	return errors.New("not ready")
}

func TestServerThatNeverStartsIsCleanedUp(t *testing.T) {
	s := start(t, 0, 0, time.Second)
	s.fleet.ready = neverReady{t, s.pool}
	if _, err := s.fleet.Add(t.Context()); err == nil {
		t.Fatal("expected an error")
	}
	if n := len(s.pool.Servers()); n != 0 {
		t.Errorf("%d servers left in the pool, want 0", n)
	}
	s.logs.WaitFor(t, logging.EventServerRemoved, "server_id", "s1")
}
