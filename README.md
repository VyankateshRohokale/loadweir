# Loadweir

An HTTP load balancer in Go, built on the standard library. Work in progress.

**Working now:** reverse proxy, round robin, least connections, smooth weighted
round robin, in-flight counts, YAML config, structured JSON logs, graceful shutdown.

**Planned:** health checks, retries, draining, autoscaling, Prometheus metrics, dashboard, benchmarks.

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

## Algorithms

Set `algorithm` in the config file.

| Name | Picks | Good for |
|---|---|---|
| `round_robin` | each server in turn | equal servers, similar requests |
| `least_connections` | the server with the fewest requests in flight | a slow server, or requests of mixed length |
| `weighted_round_robin` | in proportion to `weight` | servers of known, different sizes |

## Tests

```sh
go test -race ./...
golangci-lint run
```
