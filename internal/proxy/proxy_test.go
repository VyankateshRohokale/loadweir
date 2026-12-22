package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/balancer"
	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// logBuffer is a buffer that is safe to write and read from different goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// waitFor returns the first log line with the given event. The line is written
// just after the client gets its response, so the test may have to wait.
func (b *logBuffer) waitFor(t *testing.T, event string) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		b.mu.Lock()
		text := b.buf.String()
		b.mu.Unlock()
		for line := range strings.Lines(text) {
			var m map[string]any
			if json.Unmarshal([]byte(line), &m) == nil && m["event"] == event {
				return m
			}
		}
	}
	t.Fatalf("no %q event in the log", event)
	return nil
}

func start(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

func startProxy(t *testing.T, backends ...string) (string, *logBuffer) {
	t.Helper()
	proxyURL, logs, _ := startProxyPool(t, backends...)
	return proxyURL, logs
}

func startProxyPool(t *testing.T, backends ...string) (string, *logBuffer, *pool.Pool) {
	t.Helper()
	var servers []*pool.Server
	for i, raw := range backends {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		servers = append(servers, &pool.Server{ID: string(rune('a' + i)), URL: u})
	}
	logs := &logBuffer{}
	p := pool.New(&balancer.RoundRobin{}, servers...)
	h := New(p, logging.New(logs, slog.LevelInfo),
		Options{DialTimeout: time.Second, ResponseHeaderTimeout: 200 * time.Millisecond})
	return start(t, h).URL, logs, p
}

func get(t *testing.T, url string) (status int, body string) {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(b)
}

func TestRequestsRotateBetweenBackends(t *testing.T) {
	name := func(s string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, s) })
	}
	proxy, _ := startProxy(t, start(t, name("1")).URL, start(t, name("2")).URL)
	var got string
	for range 4 {
		_, body := get(t, proxy)
		got += body
	}
	if got != "1212" {
		t.Errorf("got order %q, want 1212", got)
	}
}

func TestRequestAndResponsePassThrough(t *testing.T) {
	seen := make(chan *http.Request, 1)
	backend := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r
		w.Header().Set("X-Custom", "yes")
		w.Header().Set(RequestIDHeader, "from-backend")
		w.WriteHeader(http.StatusTeapot)
		_, _ = io.Copy(w, r.Body)
	}))
	proxy, logs := startProxy(t, backend.URL)

	req, err := http.NewRequest(http.MethodPost, proxy+"/a%2Fb?token=secret", strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-For", "6.6.6.6")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)

	if res.StatusCode != http.StatusTeapot || string(body) != "hello" || res.Header.Get("X-Custom") != "yes" {
		t.Errorf("response changed: %d %q", res.StatusCode, body)
	}
	in := <-seen
	if in.Method != http.MethodPost || in.URL.EscapedPath() != "/a%2Fb" || in.URL.RawQuery != "token=secret" {
		t.Errorf("request changed: %s %s", in.Method, in.URL)
	}
	if got := in.Header.Get("X-Forwarded-For"); got != "127.0.0.1" {
		t.Errorf("X-Forwarded-For = %q, want the real client only", got)
	}

	ids := res.Header.Values(RequestIDHeader)
	line := logs.waitFor(t, logging.EventRequestCompleted)
	if len(ids) != 1 || ids[0] != in.Header.Get(RequestIDHeader) || line["request_id"] != ids[0] {
		t.Errorf("request IDs differ: client %v, backend %q, log %v", ids, in.Header.Get(RequestIDHeader), line["request_id"])
	}
	if line["server_id"] != "a" || line["status"] != 418.0 || line["bytes"] != 5.0 || line["aborted"] != false {
		t.Errorf("unexpected log line: %v", line)
	}
	if s, _ := json.Marshal(line); strings.Contains(string(s), "secret") {
		t.Errorf("query string leaked into the log: %s", s)
	}
}

func TestFailuresBecomeStatusCodes(t *testing.T) {
	release := make(chan struct{})
	slow := start(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() { close(release) }) // runs before slow.Close, which waits for it
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()

	tests := map[string]struct {
		backends []string
		want     int
	}{
		"no servers":         {nil, http.StatusServiceUnavailable},
		"connection refused": {[]string{dead.URL}, http.StatusBadGateway},
		"too slow":           {[]string{slow.URL}, http.StatusGatewayTimeout},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			proxy, logs := startProxy(t, tc.backends...)
			if status, _ := get(t, proxy); status != tc.want {
				t.Errorf("status = %d, want %d", status, tc.want)
			}
			logs.waitFor(t, logging.EventUpstreamError)
		})
	}
}

func TestClientDisconnectIsNotAnUpstreamError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	backend := start(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	}))
	proxy, logs := startProxy(t, backend.URL)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, proxy, nil)
	if res, err := http.DefaultClient.Do(req); err == nil {
		_ = res.Body.Close()
		t.Fatal("expected the request to be canceled")
	}
	if line := logs.waitFor(t, logging.EventRequestCompleted); line["status"] != 499.0 {
		t.Errorf("status = %v, want 499", line["status"])
	}
	logs.mu.Lock()
	defer logs.mu.Unlock()
	if strings.Contains(logs.buf.String(), logging.EventUpstreamError) {
		t.Error("a client disconnect was blamed on the backend")
	}
}

func TestBackendDyingMidBodyIsLoggedAsAborted(t *testing.T) {
	backend := start(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "partial")
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}))
	proxy, logs := startProxy(t, backend.URL)
	res, err := http.Get(proxy)
	if err == nil {
		_, err = io.ReadAll(res.Body)
		_ = res.Body.Close()
	}
	if err == nil {
		t.Error("client was not told that the body is incomplete")
	}
	if line := logs.waitFor(t, logging.EventRequestCompleted); line["aborted"] != true {
		t.Errorf("aborted = %v, want true", line["aborted"])
	}
}

func TestStreamingIsNotBuffered(t *testing.T) {
	release := make(chan struct{})
	backend := start(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "first\n")
		_ = http.NewResponseController(w).Flush()
		<-release
	}))
	t.Cleanup(func() { close(release) })
	proxy, _ := startProxy(t, backend.URL)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, proxy, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	// The backend is still blocked, so this only works if the proxy flushed.
	if line, err := bufio.NewReader(res.Body).ReadString('\n'); err != nil || line != "first\n" {
		t.Errorf("got %q, %v", line, err)
	}
}
