package proxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

func inFlight(p *pool.Pool) int64 { return p.Servers()[0].InFlight() }

// A request counts until its whole body is sent, not just its headers.
func TestInFlightCoversTheBody(t *testing.T) {
	release := make(chan struct{})
	backend := start(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "start")
		_ = http.NewResponseController(w).Flush()
		<-release
	}))
	proxy, logs, p, _ := startProxyPool(t, backend.URL)

	res, err := http.Get(proxy) // returns once the headers have arrived
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if got := inFlight(p); got != 1 {
		t.Errorf("in flight during body = %d, want 1", got)
	}
	close(release)
	_, _ = io.Copy(io.Discard, res.Body)
	logs.WaitFor(t, logging.EventRequestCompleted)
	if got := inFlight(p); got != 0 {
		t.Errorf("in flight after body = %d, want 0", got)
	}
}

// Every way a request can go wrong must still give its count back.
func TestInFlightIsReleasedOnFailure(t *testing.T) {
	tests := map[string]http.HandlerFunc{
		"backend times out": func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		},
		"backend closes connection": func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		},
		"backend dies mid-body": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "partial")
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		},
		"uninvited protocol switch": func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: odd\r\n\r\n")
		},
	}
	for name, h := range tests {
		t.Run(name, func(t *testing.T) {
			proxy, logs, p, _ := startProxyPool(t, start(t, h).URL)
			if res, err := http.Get(proxy); err == nil {
				_, _ = io.Copy(io.Discard, res.Body)
				_ = res.Body.Close()
			}
			logs.WaitFor(t, logging.EventRequestCompleted)
			if got := inFlight(p); got != 0 {
				t.Errorf("in flight = %d, want 0", got)
			}
		})
	}
}

func TestInFlightIsReleasedWhenClientLeaves(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	backend := start(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	}))
	proxy, logs, p, _ := startProxyPool(t, backend.URL)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, proxy, nil)
	if res, err := http.DefaultClient.Do(req); err == nil {
		_ = res.Body.Close()
	}
	logs.WaitFor(t, logging.EventRequestCompleted)
	if got := inFlight(p); got != 0 {
		t.Errorf("in flight = %d, want 0", got)
	}
}

// An upgraded connection (as used by WebSockets) works in both directions and
// counts for as long as it stays open.
func TestUpgradedConnection(t *testing.T) {
	backend := start(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
		_, _ = io.Copy(conn, rw)
	}))
	proxy, logs, p, _ := startProxyPool(t, backend.URL)
	u, _ := url.Parse(proxy)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")

	br := bufio.NewReader(conn)
	if line, err := br.ReadString('\n'); err != nil || !strings.Contains(line, "101") {
		t.Fatalf("got %q, %v, want status 101", line, err)
	}
	for line := ""; line != "\r\n"; {
		if line, err = br.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = io.WriteString(conn, "ping\n")
	if got, err := br.ReadString('\n'); err != nil || got != "ping\n" {
		t.Fatalf("echo = %q, %v", got, err)
	}
	if got := inFlight(p); got != 1 {
		t.Errorf("in flight while open = %d, want 1", got)
	}
	_ = conn.Close()
	if line := logs.WaitFor(t, logging.EventRequestCompleted); line["status"] != 101.0 {
		t.Errorf("status = %v, want 101", line["status"])
	}
	if got := inFlight(p); got != 0 {
		t.Errorf("in flight after close = %d, want 0", got)
	}
}
