# Loadweir

An HTTP load balancer in Go, built on the standard library. Work in progress.

**Working now:** reverse proxy, round robin, least connections, smooth weighted
round robin, in-flight counts, active and passive
health checks, safe retries, YAML config, structured JSON logs, graceful shutdown.

**Planned:** draining, autoscaling, Prometheus metrics, dashboard, benchmarks.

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

## Health checks and retries

- **Active:** every server's `/healthz` is checked on a timer. A new server gets
  no traffic until its first check passes.
- **Passive:** failed client requests (no response, a cut-off response, or any
  5xx) also count. This never removes the last healthy server.
- **Retries:** a request moves to a different server only if the first gave no
  response, the method is idempotent, and there is no body to resend.

### Known limits

- A server that passes `/healthz` but fails real requests will be removed and
  brought back repeatedly.
- If a server stalls after sending its headers, no timeout cuts it off.
- Retries have a per-request limit but no overall budget, so a wide outage can
  multiply traffic by up to `1 + max_retries`.

## Tests

```sh
go test -race ./...
golangci-lint run
```
