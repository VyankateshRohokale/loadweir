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

// Options holds the settings for sending requests to backends.
type Options struct {
	DialTimeout           time.Duration
	ResponseHeaderTimeout time.Duration
	AttemptTimeout        time.Duration // see balancedTransport.send; 0 disables
	MaxRetries            int           // other servers to try after the first one fails
}

// Reporter is told how each request to a server turned out. Results that say
// nothing about the server, such as the client leaving, are not reported.
type Reporter interface {
	ReportRequest(s *pool.Server, ok bool)
}

// LatencyRecorder is told how long a server took to start answering. The time to
// send the body is left out, because it depends on how fast the client reads.
type LatencyRecorder interface {
	Record(d time.Duration)
}

// requestInfo collects facts about one request. Only the goroutine serving that
// request touches it, so it needs no lock.
type requestInfo struct {
	id       string
	server   *pool.Server // the latest server tried; nil if there was none
	release  func()       // tells the pool that the latest attempt is over
	attempts int
	latency  time.Duration // until the latest response began
	status   int           // the server's response status; 0 if it did not respond
	bodyErr  error         // set if the server failed while sending the body
}

func (i *requestInfo) serverID() string {
	if i.server == nil {
		return ""
	}
	return i.server.ID
}

// infoKey is a private type, so no other package can clash with this key.
type infoKey struct{}

func infoFrom(ctx context.Context) *requestInfo {
	info, _ := ctx.Value(infoKey{}).(*requestInfo)
	return info
}

// New returns a handler that forwards every request to a server from p.
func New(p *pool.Pool, health Reporter, latency LatencyRecorder, log *slog.Logger, opts Options) http.Handler {
	rp := &httputil.ReverseProxy{
		// Rewrite drops any X-Forwarded-* headers the client sent, so a client
		// cannot fake its address. SetXForwarded then adds the real ones.
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetXForwarded()
			r.Out.Header.Set(RequestIDHeader, infoFrom(r.In.Context()).id)
		},
		Transport: &balancedTransport{
			pool: p, health: health, latency: latency, log: log, next: newTransport(opts),
			maxRetries: opts.MaxRetries, attemptTimeout: opts.AttemptTimeout,
		},
		ModifyResponse: func(res *http.Response) error {
			res.Header.Del(RequestIDHeader) // ours is already set; avoid two
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			info, status := infoFrom(r.Context()), statusFor(r, err)
			if status != statusClientClosed {
				log.Error(logging.EventUpstreamError,
					"request_id", info.id, "server_id", info.serverID(), "error", err.Error())
			}
			http.Error(w, http.StatusText(status), status)
		},
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelError),
	}
	return withRequestLog(rp, health, log)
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

// withRequestLog gives each request an ID. When the request ends, however it
// ends, it frees the server, reports the result and logs one line.
func withRequestLog(next http.Handler, health Reporter, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		info := &requestInfo{id: rand.Text(), release: func() {}}
		w.Header().Set(RequestIDHeader, info.id)
		rec := &recorder{ResponseWriter: w}

		// If a body is cut short, ReverseProxy panics on purpose to disconnect
		// the client. A deferred function still runs, so nothing is missed.
		finished := false
		defer func() {
			// Release here and not in RoundTrip, which returns as soon as the
			// headers arrive, while the server is still busy sending the body.
			info.release()

			abortedBy := ""
			switch {
			case info.bodyErr != nil:
				abortedBy = "server"
				health.ReportRequest(info.server, false)
			case !finished:
				abortedBy = "client"
			case info.status != 0:
				health.ReportRequest(info.server, info.status < 500)
			}

			log.Info(logging.EventRequestCompleted,
				"request_id", info.id,
				"method", r.Method,
				"path", r.URL.Path, // no query string: it may hold secrets
				"server_id", info.serverID(),
				"attempts", info.attempts,
				"status", rec.status,
				"bytes", rec.bytes,
				"aborted_by", abortedBy,
				logging.Milliseconds("server_ms", info.latency),
				logging.Milliseconds("duration_ms", time.Since(start)))
		}()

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
