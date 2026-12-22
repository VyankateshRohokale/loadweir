package main

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func fetch(t *testing.T, method, url, token string) (status int, body string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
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

func TestAdminOnItsOwnPort(t *testing.T) {
	const token = "only-for-this-test"
	t.Setenv(tokenEnv, token)
	l := startLB(t, "provision: {kind: in_process, count: 2, service_time: 1ms}")
	admin := fmt.Sprintf("http://%v", l.logs.WaitFor(t, "started")["admin_address"])

	for range 4 {
		fetch(t, "GET", l.url, "")
	}
	if _, body := fetch(t, "GET", admin+"/metrics", ""); !strings.Contains(body, `loadweir_requests_total{code="200"} 4`) ||
		!strings.Contains(body, `loadweir_servers{state="healthy"} 2`) {
		t.Errorf("unexpected metrics:\n%.500s", body)
	}
	// On the main port these paths belong to the backends.
	if _, body := fetch(t, "GET", l.url+"metrics", ""); !strings.Contains(body, `"server"`) {
		t.Errorf("the main port served %.80q instead of a backend's reply", body)
	}
	if status, _ := fetch(t, "POST", admin+"/api/servers", ""); status != http.StatusUnauthorized {
		t.Errorf("add without a token: status %d, want 401", status)
	}
	if status, _ := fetch(t, "POST", admin+"/api/servers", token); status != http.StatusCreated {
		t.Errorf("add with the token: status %d, want 201", status)
	}
	l.logs.WaitFor(t, "admin_action", "server_id", "s3")
	if status, _ := fetch(t, "DELETE", admin+"/api/servers/s1", token); status != http.StatusAccepted {
		t.Errorf("remove: status %d, want 202", status)
	}
	l.logs.WaitFor(t, "server_removed", "server_id", "s1")
	if strings.Contains(l.logs.String(), token) {
		t.Error("the token is in the log")
	}
}

func TestAdminOnTheMainPort(t *testing.T) {
	l := startLB(t, `
provision: {kind: in_process, count: 3, service_time: 1ms}
admin: {listen: "", demo: true, load_workers: 5, load_duration: 300ms}
`)
	admin := l.url + "_loadweir/"
	if status, body := fetch(t, "GET", admin, ""); status != 200 || !strings.Contains(body, "<title>Loadweir") {
		t.Errorf("dashboard: status %d", status)
	}
	if status, _ := fetch(t, "POST", admin+"api/demo/load", ""); status != http.StatusAccepted {
		t.Errorf("load: status %d", status)
	}
	l.logs.WaitFor(t, "request_completed", "path", "/demo", "status", 200.0)
	if status, _ := fetch(t, "POST", admin+"api/demo/kill", ""); status != http.StatusAccepted {
		t.Errorf("kill: status %d", status)
	}
	if strings.Contains(l.logs.String(), "kill") {
		t.Error("the log says that a server was killed on purpose")
	}
	if _, body := fetch(t, "GET", l.url+"other", ""); !strings.Contains(body, `"path":"/other"`) {
		t.Errorf("a normal request got %.80q", body)
	}
	l.stop()
	if err := <-l.stopped; err != nil {
		t.Error(err)
	}
}

func TestShortTokenIsRefused(t *testing.T) {
	t.Setenv(tokenEnv, "short")
	err := run(t.Context(), "unused.yaml", io.Discard)
	if err == nil {
		t.Fatal("expected an error")
	}
	if _, err := adminToken(); err == nil || strings.Contains(err.Error(), "short") {
		t.Errorf("want an error that does not repeat the token, got %v", err)
	}
}
