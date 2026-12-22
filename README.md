# Loadweir

An HTTP load balancer in Go, built on the standard library. Work in progress.

**Working now:** reverse proxy, round robin, YAML config, structured JSON logs,
graceful shutdown.

**Planned:** least connections, weighted round robin, health checks, retries,
draining, autoscaling, Prometheus metrics, dashboard, benchmarks.

## Quick start

Needs Go 1.27 or newer. Start three demo backends and the load balancer:

```sh
go build -o bin/ ./cmd/...
./bin/demobackend -id s1 -addr 127.0.0.1:9001 &
./bin/demobackend -id s2 -addr 127.0.0.1:9002 &
./bin/demobackend -id s3 -addr 127.0.0.1:9003 &
./bin/loadweir -config configs/local.yaml
```

In another terminal, repeat this and watch the server change:

```sh
curl http://127.0.0.1:8080/hello
```

## Tests

```sh
go test -race ./...
golangci-lint run
```
