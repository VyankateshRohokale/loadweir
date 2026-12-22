// Command loadweir is an HTTP load balancer.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/balancer"
	"github.com/VyankateshRohokale/loadweir/internal/config"
	"github.com/VyankateshRohokale/loadweir/internal/health"
	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
	"github.com/VyankateshRohokale/loadweir/internal/proxy"
)

func main() {
	path := flag.String("config", "configs/local.yaml", "path to the config file")
	flag.Parse()

	// ctx is canceled by Ctrl+C or by "docker stop".
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, *path, os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "loadweir:", err)
		os.Exit(1)
	}
}

// run starts the load balancer and blocks until ctx is canceled. It is separate
// from main so tests can call it, and so deferred calls always run.
func run(ctx context.Context, configPath string, logOut io.Writer) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	log := logging.New(logOut, cfg.LogLevel)

	servers := make([]*pool.Server, 0, len(cfg.Backends))
	for _, b := range cfg.Backends {
		u, err := url.Parse(b.URL)
		if err != nil {
			return fmt.Errorf("backend %s: %w", b.ID, err)
		}
		servers = append(servers, &pool.Server{ID: b.ID, URL: u, Weight: *b.Weight})
	}

	picker, err := balancer.New(cfg.Algorithm)
	if err != nil {
		return err
	}
	p := pool.New(picker, servers...)
	checker := health.New(p, log, health.Options(cfg.Health))
	// Check once before listening, so the first clients do not get a 503.
	checker.CheckAll(ctx)
	go checker.Run(ctx)

	srv := &http.Server{
		Handler:           proxy.New(p, checker, log, proxy.Options(cfg.Proxy)),
		ReadHeaderTimeout: 5 * time.Second, // stops clients that send headers very slowly
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelError),
	}

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	log.Info(logging.EventStarted,
		"address", ln.Addr().String(), "algorithm", cfg.Algorithm, "servers", len(servers))

	// Serve blocks, so it runs in its own goroutine and reports back on a channel.
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	select {
	case err := <-serveErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	log.Info(logging.EventShuttingDown)
	// ctx is already canceled, so the shutdown deadline needs a fresh context.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return errors.Join(fmt.Errorf("shutdown: %w", err), srv.Close())
	}
	log.Info(logging.EventStopped)
	return nil
}
