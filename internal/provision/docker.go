package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"github.com/VyankateshRohokale/loadweir/internal/demo"
)

// Ports inside the container. Docker maps each to a free port on this machine.
const (
	servePort   = "8080"
	controlPort = "8081"
)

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
	old, err := docker(ctx, "ps", "--all", "--quiet", "--no-trunc", "--filter", "label="+d.label())
	if err != nil {
		return nil, err
	}
	for _, id := range strings.Fields(old) {
		if err := remove(ctx, id); err != nil {
			return nil, err
		}
	}
	return d, nil
}

func (d *Docker) label() string { return "loadweir.instance=" + d.opts.Instance }

// Start implements Provisioner.
func (d *Docker) Start(ctx context.Context, id string) (*url.URL, error) {
	args := []string{
		"run", "--detach", "--label", d.label(), "--label", "loadweir.server=" + id,
		// The leading 127.0.0.1 keeps the ports off the network, and the empty
		// part between the colons means any free port.
		"--publish", "127.0.0.1::" + servePort,
		"--memory", "64m", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
	}
	if d.opts.Faults {
		args = append(args, "--publish", "127.0.0.1::"+controlPort)
	}
	args = append(args, d.opts.Image, "-id", id, "-addr", ":"+servePort,
		"-service-time", d.opts.Demo.ServiceTime.String(),
		"-max-concurrent", strconv.Itoa(d.opts.Demo.MaxConcurrent))
	if d.opts.Faults {
		args = append(args, "-control-addr", ":"+controlPort)
	}

	container, err := docker(ctx, args...)
	if err != nil {
		return nil, err
	}
	c := dockerContainer{id: container}
	addr, err := hostAddr(ctx, container, servePort)
	if err == nil && d.opts.Faults {
		c.control, err = hostAddr(ctx, container, controlPort)
	}
	if err != nil {
		// ctx may be the reason for the failure, so clean up without it.
		_ = remove(context.WithoutCancel(ctx), container)
		return nil, err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	d.containers[id] = c
	return &url.URL{Scheme: "http", Host: addr}, nil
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

// hostAddr returns the address on this machine for a port in the container.
func hostAddr(ctx context.Context, container, port string) (string, error) {
	out, err := docker(ctx, "port", container, port+"/tcp")
	if err != nil {
		return "", err
	}
	addr, _, _ := strings.Cut(out, "\n")
	return strings.TrimSpace(addr), nil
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
