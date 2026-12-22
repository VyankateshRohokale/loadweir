package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Shutdown must let a request that is already running finish.
func TestShutdownFinishesInFlightRequest(t *testing.T) {
	arrived, release := make(chan struct{}), make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(arrived)
		<-release
		_, _ = io.WriteString(w, "done")
	}))
	t.Cleanup(backend.Close)

	path := filepath.Join(t.TempDir(), "config.yaml")
	yaml := fmt.Sprintf("listen: 127.0.0.1:0\nbackends: [{id: a, url: %q}]\n", backend.URL)
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	logs, logOut := io.Pipe()
	stopped := make(chan error, 1)
	go func() {
		stopped <- run(ctx, path, logOut)
		_ = logOut.Close()
	}()

	events := make(chan map[string]any, 16)
	go func() {
		defer close(events)
		for sc := bufio.NewScanner(logs); sc.Scan(); {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				events <- m
			}
		}
	}()
	waitFor := func(name string) map[string]any {
		t.Helper()
		timeout := time.After(5 * time.Second)
		for {
			select {
			case m, ok := <-events:
				if !ok {
					t.Fatalf("log ended before %q", name)
				}
				if m["event"] == name {
					return m
				}
			case <-timeout:
				t.Fatalf("timed out waiting for %q", name)
			}
		}
	}

	address := waitFor("started")["address"]
	reply := make(chan string, 1)
	go func() {
		res, err := http.Get(fmt.Sprintf("http://%v/", address))
		if err != nil {
			reply <- err.Error()
			return
		}
		defer func() { _ = res.Body.Close() }()
		body, _ := io.ReadAll(res.Body)
		reply <- string(body)
	}()

	<-arrived
	cancel()
	waitFor("shutting_down")
	select {
	case err := <-stopped:
		t.Fatalf("stopped while a request was still running: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)

	if got := <-reply; got != "done" {
		t.Errorf("in-flight request got %q, want done", got)
	}
	if err := <-stopped; err != nil {
		t.Errorf("run returned %v", err)
	}
}
