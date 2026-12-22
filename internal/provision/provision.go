// Package provision starts and stops backend servers.
package provision

import (
	"context"
	"errors"
	"net/url"

	"github.com/VyankateshRohokale/loadweir/internal/demo"
)

// ErrUnknownServer means the provisioner did not start a server with that ID.
var ErrUnknownServer = errors.New("unknown server")

// Provisioner starts and stops servers of one kind. It knows nothing about
// load balancing. Its methods are safe to call from many goroutines.
type Provisioner interface {
	// Start launches a server. It may not be ready for requests yet.
	Start(ctx context.Context, id string) (*url.URL, error)
	// Stop ends a server at once and forgets it. Drain it first.
	Stop(ctx context.Context, id string) error

	// Kill crashes a server without cleaning up, to simulate a failure.
	Kill(ctx context.Context, id string) error
	// SetFault makes a server slow or faulty. The zero Fault clears it.
	SetFault(ctx context.Context, id string, f demo.Fault) error
}
