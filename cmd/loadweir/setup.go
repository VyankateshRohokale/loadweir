package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/autoscale"
	"github.com/VyankateshRohokale/loadweir/internal/config"
	"github.com/VyankateshRohokale/loadweir/internal/dashboard"
	"github.com/VyankateshRohokale/loadweir/internal/demo"
	"github.com/VyankateshRohokale/loadweir/internal/fault"
	"github.com/VyankateshRohokale/loadweir/internal/fleet"
	"github.com/VyankateshRohokale/loadweir/internal/health"
	"github.com/VyankateshRohokale/loadweir/internal/logging"
	"github.com/VyankateshRohokale/loadweir/internal/pool"
	"github.com/VyankateshRohokale/loadweir/internal/provision"
)

const (
	// adminPrefix is where the dashboard lives if it shares the main address.
	adminPrefix = "/_loadweir/"
	tokenEnv    = "LOADWEIR_ADMIN_TOKEN"
	minTokenLen = 16
)

// adminToken reads the admin token from the environment. Without one, admin
// actions are turned off. A short one is refused, because it could be guessed.
func adminToken() (string, error) {
	token := os.Getenv(tokenEnv)
	if token != "" && len(token) < minTokenLen {
		return "", errors.New(tokenEnv + " must have at least 16 characters; for example, use: openssl rand -hex 32")
	}
	return token, nil
}

func dashboardOptions(cfg config.Config, token string, ln net.Listener) dashboard.Options {
	opts := dashboard.Options{
		Algorithm:    cfg.Algorithm,
		Autoscale:    cfg.Autoscale.Enabled,
		MinServers:   cfg.Autoscale.Min,
		MaxServers:   cfg.Autoscale.Max,
		Token:        token,
		Demo:         cfg.Admin.Demo,
		LoadWorkers:  cfg.Admin.LoadWorkers,
		LoadDuration: cfg.Admin.LoadDuration,
	}
	// The main address may be ":8080", meaning every interface, which is not an
	// address one can connect to. This program can always reach itself locally.
	if addr, ok := ln.Addr().(*net.TCPAddr); ok {
		host := "127.0.0.1"
		if !addr.IP.IsUnspecified() {
			host = addr.IP.String()
		}
		opts.LoadTarget = "http://" + net.JoinHostPort(host, fmt.Sprint(addr.Port)) + "/demo"
	}
	return opts
}

// withAdmin serves the dashboard under adminPrefix and everything else with
// next. http.ServeMux is not used, because it would "clean" the paths of
// requests that are only passing through.
func withAdmin(admin, next http.Handler) http.Handler {
	admin = http.StripPrefix(strings.TrimSuffix(adminPrefix, "/"), admin)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, adminPrefix) {
			admin.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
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
func startFleet(ctx context.Context, cfg config.Config, p *pool.Pool, checker *health.Checker, latency *autoscale.Latency, log *slog.Logger) (f *fleet.Fleet, prov provision.Provisioner, stop func(), err error) {
	stop = func() {}
	pc := cfg.Provision
	work := demo.Options{ServiceTime: pc.ServiceTime, MaxConcurrent: pc.MaxConcurrent}

	prov = provision.NewInProcess(work)
	if pc.Kind == config.KindDocker {
		prov, err = provision.NewDocker(ctx, provision.DockerOptions{
			Image: pc.Image, Instance: cfg.Listen, Faults: cfg.Faults.Listen != "", Demo: work,
		})
		if err != nil {
			return nil, nil, stop, err
		}
	}

	f = fleet.New(p, prov, checker, log, fleet.Options{StartTimeout: pc.StartTimeout, DrainTimeout: pc.DrainTimeout})
	stop = func() {
		if err := f.Close(); err != nil {
			log.Error(logging.EventCleanupFailed, "error", err.Error())
		}
	}
	for range pc.Count {
		if _, err := f.Add(ctx); err != nil {
			return nil, nil, stop, err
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
			return nil, nil, stop, err
		}
		stopFleet := stop
		stop = func() { stopFaults(); stopFleet() }
	}
	return f, prov, stop, nil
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
