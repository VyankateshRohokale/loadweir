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
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/autoscale"
	"github.com/VyankateshRohokale/loadweir/internal/balancer"
	"github.com/VyankateshRohokale/loadweir/internal/config"
	"github.com/VyankateshRohokale/loadweir/internal/dashboard"
	"github.com/VyankateshRohokale/loadweir/internal/health"
	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/metrics"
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

// logFlushTimeout limits how long a stuck log can delay the exit.
const logFlushTimeout = 2 * time.Second

// run starts the load balancer and blocks until ctx is canceled. It is separate
// from main so tests can call it, and so deferred calls always run. Deferred
// calls run last to first, so everything stops in the reverse order of starting.
func run(ctx context.Context, configPath string, logOut io.Writer) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	token, err := adminToken()
	if err != nil {
		return err
	}
	picker, err := balancer.New(cfg.Algorithm)
	if err != nil {
		return err
	}
	p := pool.New(picker)
	queue := logging.NewQueue(logOut)
	defer func() { // the first defer, so the last to run: everything else may still log
		if left := queue.Close(logFlushTimeout); left > 0 {
			fmt.Fprintf(os.Stderr, "loadweir: %d log lines were not written\n", left)
		}
	}()
	stats, history := metrics.New(p, queue.Dropped), dashboard.NewHistory(p)
	log := logging.New(queue, cfg.LogLevel, stats.Observe, history.Observe)
	checker := health.New(p, log, health.Options(cfg.Health))
	latency := autoscale.NewLatency(cfg.Autoscale.Window)

	// Take the ports before starting any servers: a second copy started by
	// mistake must fail here, not after touching the first copy's containers.
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer func() { _ = ln.Close() }() // harmless if the server closed it already
	var adminLn net.Listener
	if cfg.Admin.Listen != "" {
		if adminLn, err = net.Listen("tcp", cfg.Admin.Listen); err != nil {
			return fmt.Errorf("admin: %w", err)
		}
		defer func() { _ = adminLn.Close() }()
	}

	opts := dashboardOptions(cfg, token, ln)
	if cfg.Provision.Kind == config.KindStatic {
		if err := addStatic(p, cfg.Backends); err != nil {
			return err
		}
		checker.CheckAll(ctx) // so the first clients do not get a 503
	} else {
		servers, prov, stop, err := startFleet(ctx, cfg, p, checker, latency, log)
		defer stop()
		if err != nil {
			return err
		}
		opts.Fleet, opts.Killer = servers, prov
	}
	go checker.Run(ctx)
	go history.Run(ctx)

	dash := dashboard.New(p, history, stats, log, opts)
	defer dash.Close()
	h := proxy.New(p, checker, latency, log, proxy.Options(cfg.Proxy))
	adminAddr := ln.Addr().String() + adminPrefix
	if adminLn != nil {
		adminAddr = adminLn.Addr().String()
		srv := newServer(dash, log)
		go func() { _ = srv.Serve(adminLn) }()
		defer func() { _ = srv.Close() }()
	} else {
		h = withAdmin(dash, h)
	}

	log.Info(logging.EventStarted, "address", ln.Addr().String(), "admin_address", adminAddr,
		"algorithm", cfg.Algorithm, "servers", len(p.Servers()))
	return serve(ctx, ln, h, log, cfg.ShutdownTimeout)
}

// serve handles requests until ctx is canceled, then lets running ones finish.
func serve(ctx context.Context, ln net.Listener, h http.Handler, log *slog.Logger, timeout time.Duration) error {
	srv := newServer(h, log)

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
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return errors.Join(fmt.Errorf("shutdown: %w", err), srv.Close())
	}
	log.Info(logging.EventStopped)
	return nil
}

func newServer(h http.Handler, log *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second, // stops clients that send headers very slowly
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelError),
	}
}
