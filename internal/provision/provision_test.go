package provision

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/demo"
)

func status(u *url.URL) int {
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Get(u.String())
	if err != nil {
		return 0
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func waitStatus(t *testing.T, u *url.URL, want int) {
	t.Helper()
	got := -1
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got = status(u); got == want {
			return
		}
	}
	t.Fatalf("status = %d, want %d", got, want)
}

// testProvisioner is what every kind of provisioner must do.
func testProvisioner(t *testing.T, p Provisioner) {
	ctx := t.Context()
	a, err := p.Start(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop(context.Background(), "a") })
	b, err := p.Start(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop(context.Background(), "b") })
	waitStatus(t, a, 200)
	waitStatus(t, b, 200)

	if err := p.SetFault(ctx, "a", demo.Fault{ErrorRate: 1}); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, a, 500)
	if got := status(b); got != 200 {
		t.Errorf("a fault on a changed b to %d", got)
	}
	if err := p.SetFault(ctx, "a", demo.Fault{}); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, a, 200)

	if err := p.Kill(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, a, 0)
	if err := p.Stop(ctx, "a"); err != nil {
		t.Errorf("stopping a killed server: %v", err)
	}
	if err := p.Stop(ctx, "b"); err != nil {
		t.Error(err)
	}
	waitStatus(t, b, 0)
	if err := p.Stop(ctx, "b"); !errors.Is(err, ErrUnknownServer) {
		t.Errorf("second stop = %v, want ErrUnknownServer", err)
	}
}

func TestInProcess(t *testing.T) {
	testProvisioner(t, NewInProcess(demo.Options{MaxConcurrent: 5}))
}

// This needs Docker and the demo image, so it only runs when asked for.
func TestDocker(t *testing.T) {
	image := os.Getenv("LOADWEIR_TEST_IMAGE")
	if image == "" {
		t.Skip("LOADWEIR_TEST_IMAGE is not set")
	}
	opts := DockerOptions{Image: image, Instance: "test", Faults: true, Demo: demo.Options{MaxConcurrent: 5}}
	d, err := NewDocker(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	testProvisioner(t, d)

	// Leave one behind, as a crash would. The next start must clean it up.
	left, err := d.Start(t.Context(), "left")
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, left, 200)
	if _, err := NewDocker(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, left, 0)
}
