package demo

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHandler(t *testing.T) {
	w := httptest.NewRecorder()
	start := time.Now()
	Handler("s1", 20*time.Millisecond).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))

	if got, want := w.Body.String(), `{"path":"/x","server":"s1"}`+"\n"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
	if d := time.Since(start); d < 20*time.Millisecond {
		t.Errorf("answered after %v, before the service time", d)
	}
}
