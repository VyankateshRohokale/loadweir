package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"github.com/VyankateshRohokale/loadweir/internal/demo"
)

// Ports inside the container. Each is mapped to a free port on this machine.
const (
	servePort   = "8080"
	controlPort = "8081"
)

// Ports on this machine are taken from this range. Docker could choose them, but
// it uses the range that outgoing connections also use (32768 and up on Linux).
// With Docker Desktop on Windows, a port that was used recently then never
// starts working, and under heavy traffic that hit most new containers.
const (
	firstHostPort = 20000
	hostPorts     = 10000
)

// startAttempts covers the case where another program takes a port just before
// Docker does.
const startAttempts = 3

// DockerOptions configures the Docker provisioner.
type DockerOptions struct {
	Image    string
	Instance string // keeps containers of separate load balancers apart
	Faults   bool   // open the port that accepts fault settings
	Demo     demo.Options
}

// Docker runs each server in its own container by calling the docker command.
// That avoids a large client library, at the cost of parsing text output.
type Docker struct {
	opts DockerOptions

	mu         sync.Mutex // guards containers
	containers map[string]dockerContainer
}

type dockerContainer struct {
	id      string // Docker's own ID for the container
	control string // URL for fault settings; empty if disabled
}

// NewDocker returns a provisioner, after removing containers that an earlier
// run of the same instance left behind, for example because it crashed.
func NewDocker(ctx context.Context, opts DockerOptions) (*Docker, error) {
	d := &Docker{opts: opts, containers: make(map[string]dockerContainer)}
	if err := removeAll(ctx, d.label()); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *Docker) label() string { return "loadweir.instance=" + d.opts.Instance }

// Start implements Provisioner.
func (d *Docker) Start(ctx context.Context, id string) (*url.URL, error) {
	var err error
	for range startAttempts {
		var addr string
		var c dockerContainer
		if addr, c, err = d.run(ctx, id); err == nil {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.containers[id] = c
			return &url.URL{Scheme: "http", Host: addr}, nil
		}
		// A failed run can leave a container behind. ctx may be the reason for
		// the failure, so clean up without it.
		if cleanErr := removeAll(context.WithoutCancel(ctx), d.label(), serverLabel(id)); cleanErr != nil {
			return nil, errors.Join(err, cleanErr)
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, err
}

func serverLabel(id string) string { return "loadweir.server=" + id }

// run starts one container and returns its address on this machine.
func (d *Docker) run(ctx context.Context, id string) (addr string, c dockerContainer, err error) {
	addr, err = freeAddr()
	if err != nil {
		return "", c, err
	}
	args := []string{
		"run", "--detach", "--label", d.label(), "--label", serverLabel(id),
		"--publish", addr + ":" + servePort,
		"--memory", "64m", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
	}
	if d.opts.Faults {
		if c.control, err = freeAddr(); err != nil {
			return "", c, err
		}
		args = append(args, "--publish", c.control+":"+controlPort)
	}
	args = append(args, d.opts.Image, "-id", id, "-addr", ":"+servePort,
		"-service-time", d.opts.Demo.ServiceTime.String(),
		"-max-concurrent", strconv.Itoa(d.opts.Demo.MaxConcurrent))
	if d.opts.Faults {
		args = append(args, "-control-addr", ":"+controlPort)
	}
	c.id, err = docker(ctx, args...)
	return addr, c, err
}

// freeAddr finds an unused port. It only listens on 127.0.0.1, which also keeps
// the containers off the network.
func freeAddr() (string, error) {
	var err error
	for range 20 {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(firstHostPort+rand.IntN(hostPorts)))
		var ln net.Listener
		if ln, err = net.Listen("tcp", addr); err == nil {
			return addr, ln.Close()
		}
	}
	return "", fmt.Errorf("no free port found: %w", err)
}

// Stop implements Provisioner.
func (d *Docker) Stop(ctx context.Context, id string) error {
	c, err := d.get(id)
	if err != nil {
		return err
	}
	if err := remove(ctx, c.id); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.containers, id)
	return nil
}

// Kill implements Provisioner.
func (d *Docker) Kill(ctx context.Context, id string) error {
	c, err := d.get(id)
	if err != nil {
		return err
	}
	_, err = docker(ctx, "kill", c.id)
	return err
}

// SetFault implements Provisioner.
func (d *Docker) SetFault(ctx context.Context, id string, f demo.Fault) error {
	c, err := d.get(id)
	if err != nil {
		return err
	}
	if c.control == "" {
		return fmt.Errorf("fault injection is disabled for server %s", id)
	}
	body, err := json.Marshal(f)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+c.control, bytes.NewReader(body))
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("server %s refused the fault with status %d", id, res.StatusCode)
	}
	return nil
}

func (d *Docker) get(id string) (dockerContainer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.containers[id]
	if !ok {
		return dockerContainer{}, ErrUnknownServer
	}
	return c, nil
}

func remove(ctx context.Context, container string) error {
	_, err := docker(ctx, "rm", "--force", container)
	return err
}

// removeAll removes every container that has all of the labels.
func removeAll(ctx context.Context, labels ...string) error {
	args := []string{"ps", "--all", "--quiet", "--no-trunc"}
	for _, l := range labels {
		args = append(args, "--filter", "label="+l)
	}
	out, err := docker(ctx, args...)
	if err != nil {
		return err
	}
	for _, id := range strings.Fields(out) {
		if err := remove(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// docker runs one docker command and returns its trimmed output. No shell is
// involved, so arguments cannot be misread as extra commands.
func docker(ctx context.Context, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
