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

	"github.com/VyankateshRohokale/loadweir/internal/autoscale"
	"github.com/VyankateshRohokale/loadweir/internal/balancer"
	"github.com/VyankateshRohokale/loadweir/internal/config"
	"github.com/VyankateshRohokale/loadweir/internal/demo"
	"github.com/VyankateshRohokale/loadweir/internal/fault"
	"github.com/VyankateshRohokale/loadweir/internal/fleet"
	"github.com/VyankateshRohokale/loadweir/internal/health"
	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
	"github.com/VyankateshRohokale/loadweir/internal/provision"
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
	picker, err := balancer.New(cfg.Algorithm)
	if err != nil {
		return err
	}
	p := pool.New(picker)
	checker := health.New(p, log, health.Options(cfg.Health))
	latency := autoscale.NewLatency(cfg.Autoscale.Window)

	// Take the port before starting any servers: a second copy started by
	// mistake must fail here, not after touching the first copy's containers.
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer func() { _ = ln.Close() }() // harmless if the server closed it already

	if cfg.Provision.Kind == config.KindStatic {
		if err := addStatic(p, cfg.Backends); err != nil {
			return err
		}
		checker.CheckAll(ctx) // so the first clients do not get a 503
	} else {
		stop, err := startFleet(ctx, cfg, p, checker, latency, log)
		defer stop()
		if err != nil {
			return err
		}
	}
	go checker.Run(ctx)

	return serve(ctx, ln, proxy.New(p, checker, latency, log, proxy.Options(cfg.Proxy)), log, cfg, len(p.Servers()))
}

func addStatic(p *pool.Pool, backends []config.Backend) error {
	for _, b := range backends {
		u, err := url.Parse(b.URL)
		if err != nil {
			return fmt.Errorf("backend %s: %w", b.ID, err)
		}
		p.Add(&pool.Server{ID: b.ID, URL: u, Weight: *b.Weight})
	}
	return nil
}

// startFleet starts the configured number of servers and, if enabled, the
// autoscaler and fault injection. stop undoes everything and must be called even after an error.
func startFleet(ctx context.Context, cfg config.Config, p *pool.Pool, checker *health.Checker, latency *autoscale.Latency, log *slog.Logger) (stop func(), err error) {
	stop = func() {}
	pc := cfg.Provision
	work := demo.Options{ServiceTime: pc.ServiceTime, MaxConcurrent: pc.MaxConcurrent}

	var prov provision.Provisioner = provision.NewInProcess(work)
	if pc.Kind == config.KindDocker {
		prov, err = provision.NewDocker(ctx, provision.DockerOptions{
			Image: pc.Image, Instance: cfg.Listen, Faults: cfg.Faults.Listen != "", Demo: work,
		})
		if err != nil {
			return stop, err
		}
	}

	f := fleet.New(p, prov, checker, log, fleet.Options{StartTimeout: pc.StartTimeout, DrainTimeout: pc.DrainTimeout})
	stop = func() {
		if err := f.Close(); err != nil {
			log.Error(logging.EventCleanupFailed, "error", err.Error())
		}
	}
	for range pc.Count {
		if _, err := f.Add(ctx); err != nil {
			return stop, err
		}
	}

	if cfg.Autoscale.Enabled {
		scaler := autoscale.New(p, f, latency, log, autoscale.Options(cfg.Autoscale))
		scaler.Start(ctx)
		stopFleet := stop
		stop = func() { scaler.Close(); stopFleet() } // first, so it cannot add more
	}

	if cfg.Faults.Listen != "" {
		stopFaults, err := startFaults(cfg.Faults, prov)
		if err != nil {
			return stop, err
		}
		stopFleet := stop
		stop = func() { stopFaults(); stopFleet() }
	}
	return stop, nil
}

// startFaults serves the fault injection API. It writes nothing to the normal
// log, not even that it is running: see package fault.
func startFaults(cfg config.Faults, prov provision.Provisioner) (stop func(), err error) {
	record, err := os.OpenFile(cfg.Record, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("fault record: %w", err)
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		_ = record.Close()
		return nil, fmt.Errorf("faults: %w", err)
	}
	srv := &http.Server{Handler: fault.Handler(prov, record), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return func() { _ = srv.Close(); _ = record.Close() }, nil
}

// serve handles requests until ctx is canceled, then lets running ones finish.
func serve(ctx context.Context, ln net.Listener, h http.Handler, log *slog.Logger, cfg config.Config, servers int) error {
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second, // stops clients that send headers very slowly
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelError),
	}
	log.Info(logging.EventStarted,
		"address", ln.Addr().String(), "algorithm", cfg.Algorithm, "servers", servers)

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
