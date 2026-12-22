// Package proxy forwards HTTP requests to the backends in a pool.
package proxy

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// RequestIDHeader links a client response, a backend request and a log line.
const RequestIDHeader = "X-Request-Id"

// statusClientClosed is nginx's code for a client that left before the answer.
// It is only useful in logs, because nobody is there to receive it.
const statusClientClosed = 499

var errNoServer = errors.New("no server available")

// Options holds the backend timeouts.
type Options struct {
	DialTimeout           time.Duration
	ResponseHeaderTimeout time.Duration
}

// requestInfo collects facts about one request for its log line. Only the
// goroutine serving that request touches it, so it needs no lock.
type requestInfo struct {
	id       string
	serverID string
	release  func() // tells the pool that this request is over
}

// infoKey is a private type, so no other package can clash with this key.
type infoKey struct{}

func infoFrom(ctx context.Context) *requestInfo {
	info, _ := ctx.Value(infoKey{}).(*requestInfo)
	return info
}

// New returns a handler that forwards every request to a server from p.
func New(p *pool.Pool, log *slog.Logger, opts Options) http.Handler {
	rp := &httputil.ReverseProxy{
		// Rewrite drops any X-Forwarded-* headers the client sent, so a client
		// cannot fake its address. SetXForwarded then adds the real ones.
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetXForwarded()
			r.Out.Header.Set(RequestIDHeader, infoFrom(r.In.Context()).id)
		},
		Transport: &balancedTransport{pool: p, next: newTransport(opts)},
		ModifyResponse: func(res *http.Response) error {
			res.Header.Del(RequestIDHeader) // ours is already set; avoid two
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			info, status := infoFrom(r.Context()), statusFor(r, err)
			if status != statusClientClosed {
				log.Error(logging.EventUpstreamError,
					"request_id", info.id, "server_id", info.serverID, "error", err.Error())
			}
			http.Error(w, http.StatusText(status), status)
		},
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelError),
	}
	return withRequestLog(rp, log)
}

// statusFor turns a forwarding error into the status code the client sees.
func statusFor(r *http.Request, err error) int {
	var netErr net.Error
	switch {
	case r.Context().Err() != nil:
		return statusClientClosed
	case errors.Is(err, errNoServer):
		return http.StatusServiceUnavailable
	case errors.As(err, &netErr) && netErr.Timeout():
		return http.StatusGatewayTimeout
	default:
		return http.StatusBadGateway
	}
}

// balancedTransport picks a server, then lets next do the HTTP work.
type balancedTransport struct {
	pool *pool.Pool
	next http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (t *balancedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s, release, ok := t.pool.Acquire()
	if !ok {
		return nil, errNoServer
	}
	info := infoFrom(req.Context())
	info.serverID, info.release = s.ID, release

	// A RoundTripper must not change the request it is given, so use a copy.
	out := req.Clone(req.Context())
	out.URL.Scheme = s.URL.Scheme
	out.URL.Host = s.URL.Host
	return t.next.RoundTrip(out)
}

func newTransport(opts Options) *http.Transport {
	return &http.Transport{
		DialContext: (&net.Dialer{Timeout: opts.DialTimeout, KeepAlive: 30 * time.Second}).DialContext,
		// Go keeps only 2 idle connections per host by default. A proxy sends
		// everything to a few hosts, so that would mean constant reconnecting.
		MaxIdleConns:          1024,
		MaxIdleConnsPerHost:   256,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   opts.DialTimeout,
		ResponseHeaderTimeout: opts.ResponseHeaderTimeout,
		// Pass bodies through exactly as the client and backend agreed.
		DisableCompression: true,
	}
}

// withRequestLog gives each request an ID and logs one line when it ends.
func withRequestLog(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		info := &requestInfo{id: rand.Text(), release: func() {}}
		w.Header().Set(RequestIDHeader, info.id)
		rec := &recorder{ResponseWriter: w}

		// If the backend dies partway through a body, ReverseProxy panics on
		// purpose to cut the client off. Deferring means that is logged too.
		finished := false
		defer func() {
			log.Info(logging.EventRequestCompleted,
				"request_id", info.id,
				"method", r.Method,
				"path", r.URL.Path, // no query string: it may hold secrets
				"server_id", info.serverID,
				"status", rec.status,
				"bytes", rec.bytes,
				"aborted", !finished,
				logging.Milliseconds("duration_ms", time.Since(start)))
		}()

		// Release only when the handler ends. RoundTrip returns as soon as the
		// headers arrive, but the server is still busy sending the body. A defer
		// also covers errors, panics, client disconnects and WebSockets.
		// info.release is read when the defer runs, after RoundTrip has set it.
		defer func() { info.release() }()

		next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), infoKey{}, info)))
		finished = true
	})
}

// recorder remembers the status and size of a response as it passes through.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *recorder) WriteHeader(code int) {
	// 1xx codes are progress messages; the real status comes later. 101 is the
	// exception: it is final because the connection changes protocol.
	if r.status == 0 && (code >= 200 || code == http.StatusSwitchingProtocols) {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

// Hijack hands over the raw connection when the protocol changes, for example
// to WebSocket. No WriteHeader call follows, so the status is noted here.
func (r *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(r.ResponseWriter).Hijack()
	if err == nil && r.status == 0 {
		r.status = http.StatusSwitchingProtocols
	}
	return conn, rw, err
}

// Unwrap lets the standard library reach features such as Flush, which
// streaming responses need.
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
