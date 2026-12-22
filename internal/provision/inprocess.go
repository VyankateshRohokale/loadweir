package provision

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/demo"
)

// InProcess runs demo servers inside this program, each on its own port. It
// suits hosts without Docker.
type InProcess struct {
	opts demo.Options

	mu      sync.Mutex // guards servers
	servers map[string]*inProcessServer
}

type inProcessServer struct {
	http    *http.Server
	backend *demo.Backend
}

// NewInProcess returns a provisioner for in-process demo servers.
func NewInProcess(opts demo.Options) *InProcess {
	return &InProcess{opts: opts, servers: make(map[string]*inProcessServer)}
}

// Start implements Provisioner.
func (p *InProcess) Start(_ context.Context, id string) (*url.URL, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, exists := p.servers[id]; exists {
		return nil, fmt.Errorf("server %s already exists", id)
	}
	// Port 0 asks the operating system for any free port.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	b := demo.New(id, p.opts)
	srv := &http.Server{Handler: b, ReadHeaderTimeout: 5 * time.Second}
	p.servers[id] = &inProcessServer{http: srv, backend: b}
	go func() { _ = srv.Serve(ln) }() // returns when the server is closed
	return &url.URL{Scheme: "http", Host: ln.Addr().String()}, nil
}

// Stop implements Provisioner.
func (p *InProcess) Stop(_ context.Context, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, ok := p.servers[id]
	if !ok {
		return ErrUnknownServer
	}
	delete(p.servers, id)
	return s.http.Close()
}

// Kill implements Provisioner. Close drops open connections without waiting.
func (p *InProcess) Kill(_ context.Context, id string) error {
	s, err := p.get(id)
	if err != nil {
		return err
	}
	return s.http.Close()
}

// SetFault implements Provisioner.
func (p *InProcess) SetFault(_ context.Context, id string, f demo.Fault) error {
	s, err := p.get(id)
	if err != nil {
		return err
	}
	s.backend.SetFault(f)
	return nil
}

func (p *InProcess) get(id string) (*inProcessServer, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, ok := p.servers[id]
	if !ok {
		return nil, ErrUnknownServer
	}
	return s, nil
}
