package demo

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func get(b *Backend, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	b.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

func TestReply(t *testing.T) {
	b := New("s1", Options{})
	if got, want := get(b, "/x").Body.String(), `{"path":"/x","server":"s1"}`+"\n"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

func TestCapacityLimitMakesRequestsWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // fake clock, so the times are exact
		b := New("s1", Options{ServiceTime: 20 * time.Millisecond, MaxConcurrent: 2})
		start := time.Now()
		for range 5 {
			go get(b, "/")
		}
		time.Sleep(time.Millisecond)
		get(b, "/") // sixth request, two at a time: third round
		if d := time.Since(start); d != 60*time.Millisecond {
			t.Errorf("sixth request finished after %v, want 60ms", d)
		}
	})
}

func TestFaults(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := New("s1", Options{ServiceTime: 10 * time.Millisecond})
		b.SetFault(Fault{DelayMS: 300, ErrorRate: 1})
		start := time.Now()
		w := get(b, "/")
		if w.Code != http.StatusInternalServerError || time.Since(start) != 310*time.Millisecond {
			t.Errorf("status %d after %v, want 500 after 310ms", w.Code, time.Since(start))
		}
		for _, word := range []string{"fault", "inject"} {
			if strings.Contains(strings.ToLower(w.Body.String()), word) {
				t.Errorf("the reply %q gives the fault away", w.Body)
			}
		}
		if w := get(b, "/healthz"); w.Code != http.StatusOK {
			t.Errorf("health check = %d, want 200", w.Code)
		}
		b.SetFault(Fault{})
		if w := get(b, "/"); w.Code != http.StatusOK {
			t.Errorf("status %d after clearing the fault, want 200", w.Code)
		}
	})
}

func TestControlHandler(t *testing.T) {
	tests := map[string]struct {
		method, body string
		want         int
	}{
		"valid":    {"POST", `{"error_rate":1}`, 204},
		"not JSON": {"POST", `x`, 400},
		"bad rate": {"POST", `{"error_rate":2}`, 400},
		"negative": {"POST", `{"delay_ms":-1}`, 400},
		"GET":      {"GET", `{"error_rate":1}`, 400},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			b, w := New("s1", Options{}), httptest.NewRecorder()
			b.ControlHandler().ServeHTTP(w, httptest.NewRequest(tc.method, "/", strings.NewReader(tc.body)))
			if w.Code != tc.want {
				t.Errorf("status = %d, want %d", w.Code, tc.want)
			}
			if applied := get(b, "/").Code == 500; applied != (tc.want == 204) {
				t.Errorf("fault applied = %v", applied)
			}
		})
	}
}
