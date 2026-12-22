package proxy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// balancedTransport picks a server, lets next do the HTTP work, and tries
// another server if that fails and it is safe to do so.
type balancedTransport struct {
	pool       *pool.Pool
	health     Reporter
	latency    LatencyRecorder
	log        *slog.Logger
	maxRetries int
	next       http.RoundTripper
}

// RoundTrip implements http.RoundTripper. It retries only when a server gave no
// response at all. A 500 is a response, so it goes to the client as it is.
func (t *balancedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	info := infoFrom(req.Context())
	var tried []*pool.Server
	var lastErr error
	for {
		s, release, ok := t.pool.Acquire(tried...)
		if !ok && lastErr != nil {
			return nil, lastErr // nobody left to ask, so report the real problem
		}
		if !ok {
			return nil, errNoServer
		}
		if lastErr != nil {
			t.log.Warn(logging.EventRetry, "request_id", info.id, "from_server", info.serverID(),
				"to_server", s.ID, "attempt", info.attempts+1, "error", lastErr.Error())
		}
		info.server, info.release = s, release
		info.attempts++

		begin := time.Now()
		res, err := t.next.RoundTrip(outgoing(req, s))
		if err == nil {
			info.status = res.StatusCode
			info.latency = time.Since(begin)
			if res.StatusCode < 500 { // a quick error would look like a fast server
				t.latency.Record(info.latency)
			}
			// After 101 the body is the raw connection, which ReverseProxy must
			// be able to write to, so it cannot be wrapped.
			if res.StatusCode != http.StatusSwitchingProtocols {
				res.Body = &watchedBody{ReadCloser: res.Body, ctx: req.Context(), info: info}
			}
			return res, nil
		}

		release()
		if req.Context().Err() != nil {
			return nil, err // the client left, which is not the server's fault
		}
		t.health.ReportRequest(s, false)
		if !canRetry(req) || info.attempts > t.maxRetries {
			return nil, err
		}
		tried, lastErr = append(tried, s), err
	}
}

// outgoing copies req and points it at s. A RoundTripper must not change the
// request it is given, and each attempt needs a clean one.
func outgoing(req *http.Request, s *pool.Server) *http.Request {
	out := req.Clone(req.Context())
	out.URL.Scheme = s.URL.Scheme
	out.URL.Host = s.URL.Host
	return out
}

// canRetry reports whether sending req twice is safe. The server may have done
// the work before it failed, so the method must be idempotent: doing it twice
// has the same effect as once. A body can only be read once, so that rules out
// a retry too.
func canRetry(req *http.Request) bool {
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace,
		http.MethodPut, http.MethodDelete:
		return req.Body == nil || req.Body == http.NoBody
	default:
		return false
	}
}

// watchedBody notices when a server fails partway through its response. It is
// too late to retry then, because the client already has the first part.
type watchedBody struct {
	io.ReadCloser
	ctx  context.Context
	info *requestInfo
}

func (b *watchedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && b.ctx.Err() == nil {
		b.info.bodyErr = err
	}
	return n, err
}
