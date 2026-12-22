# Loadweir

An HTTP load balancer in Go, built on the standard library. Work in progress.

**Working now:** reverse proxy, round robin, least connections, smooth weighted
round robin, in-flight counts, active and passive
health checks, safe retries, graceful draining, in-process and Docker servers,
autoscaling, Prometheus metrics, a live dashboard, local
fault injection, YAML config, structured JSON logs, graceful shutdown.

**Planned:** live demo.

## Quick start

Needs Go 1.27 or newer. This runs demo servers inside the program:

```sh
go run ./cmd/loadweir -config configs/inprocess.yaml
```

In another terminal, repeat this and watch the server change:

```sh
curl http://127.0.0.1:8080/hello
```

Then open <http://127.0.0.1:9090> for the dashboard and press **Send load**.

## Dashboard, metrics and admin actions

`admin.listen` serves three things on an address of their own:

- `/`: the live dashboard
- `/metrics`: Prometheus metrics, all starting with `loadweir_`
- `/api/...`: what the dashboard uses

| Action | Who can use it |
|---|---|
| Send load, kill a server | anyone, if `admin.demo` is true. One use at a time for all visitors together, and never the last healthy server |
| Add a server, remove a server | only with the admin token |

The token comes from an environment variable, never from a file in the repo.
Without it, admin actions are off:

```sh
export LOADWEIR_ADMIN_TOKEN="$(openssl rand -hex 32)"
```

The token is sent as plain text, because TLS is out of scope. Keep
`admin.listen` private, or put a TLS proxy or host in front of it.

If a host allows only one port, set `admin.listen: ""`. Everything then moves to
`/_loadweir/` on the main address, where visitors can also see the metrics.

## Where servers come from

Set `provision.kind` in the config file.

| Kind | Servers | Example |
|---|---|---|
| `static` | ones you already run, listed under `backends` | `configs/local.yaml` |
| `in_process` | demo servers inside this program | `configs/inprocess.yaml` |
| `docker` | demo servers in containers | `configs/docker.yaml` |

For Docker, build the image first. It holds one static program and has no base
image to download:

```sh
sh deploy/build-demo-image.sh
```

Demo servers simulate a fixed capacity: `max_concurrent` requests at a time,
each taking `service_time`. They all share one machine, so results show how the
load balancer behaves, not how fast real servers would be.

**Draining:** a server being removed gets no new requests and finishes its
current ones. After `drain_timeout`, whatever is still running is cut off and
the number is logged.

## Autoscaling

Works with `in_process` and `docker` servers. Once per `interval` it looks at two
signals: requests in flight per healthy server, and p95 latency (the time until a
server starts to answer).

- **Up** by one server if *either* signal is above its `up_` threshold.
- **Down** by one server if *both* have been below their `down_` thresholds for
  all of `down_cooldown`. The least busy server is drained.
- **Replace** a server that stays unhealthy for `replace_after`.

What stops it from flapping: the up and down thresholds are apart, there is a
cooldown after each change, and old latencies are forgotten after each change.
Settings that must flap are rejected at startup.

Known limits: it adds one server at a time, so a sudden spike takes several
steps. It assumes that more servers help; if one server is slow for another
reason, p95 can push the count to `max` without fixing anything.

## Fault injection

For local experiments only. It is off unless `faults.listen` is set, and that
must be a loopback address.

```sh
curl -d '{"server_id":"s1","delay_ms":500,"error_rate":0.3}' http://127.0.0.1:8081/faults
curl -d '{"server_id":"s1"}' http://127.0.0.1:8081/faults              # clear
curl -d '{"server_id":"s2","kill":true}' http://127.0.0.1:8081/faults
```

Injected faults are written to `faults.jsonl` and never to the normal log, which
shows only the symptoms.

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

- **Attempt timeout:** a frozen server accepts requests but never answers. After
  `attempt_timeout` (2 s) the request moves to another server and counts as failed
  in the passive checks. This applies only while the request may be retried and
  another healthy server is left. Otherwise the wait is `response_header_timeout`
  (10 s), so slow POST requests are not cut off early.

  The tradeoff: too short, and slow but valid requests are done twice and healthy
  servers can be removed. Too long, and clients wait for a frozen server. Set it
  above the p99.9 of your slowest endpoint that is safe to retry, and below the
  time the active checks need (5 to 7 s with the default settings).

### Known limits

- A server that passes `/healthz` but fails real requests will be removed and
  brought back repeatedly.
- If a server stalls after sending its headers, no timeout cuts it off.
- **Least connections goes back to a frozen server.** It picks the server with the
  fewest requests in flight. A frozen server first looks busy, because its requests
  never finish. After `attempt_timeout` they are cut off and moved elsewhere, so the
  server has none left, looks idle and is picked again. This repeats until 5 failures
  in a row remove it.

  Measured, and the same in both sets below: median of 10 runs at 300 requests/s with one of 3 servers frozen: 8 requests took over 1 s,
  against 4 before `attempt_timeout` existed. The slowest took 2.0 s instead of
  10.0 s, and the server was removed after 4.0 s instead of 6.0 s. No request failed.

  Possible future fix: a penalty, so that least connections avoids a server for a few
  seconds after a cut-off unless no other is left. It is not built, because an avoided
  server gets no requests, so it cannot reach the 5 failures and only the slower
  active checks would remove it. One slow but valid request would also push a healthy
  server's traffic onto the others.
- If *every* server becomes slower than `attempt_timeout`, one request can turn into
  up to `1 + max_retries` and add to the load. A retry budget would prevent that.
- A frozen server that gets only a few requests, or only ones that cannot be
  retried, is still found by the active checks, which take longer.
- Retries have a per-request limit but no overall budget, so a wide outage can
  multiply traffic by up to `1 + max_retries`.

## Logging

One JSON object per line on standard output. Requests never wait for the log: lines go
into a queue in memory (at most 8,192 lines or 8 MiB) and one goroutine writes them.

- If the queue is full, new lines are dropped, not the requests. They are counted in
  `loadweir_log_lines_dropped_total`, and a `log_lines_dropped` line marks the gap.
- Metrics and the dashboard count events before the queue, so they stay exact.
- On shutdown the queue is flushed for at most 2 s.
- The tradeoff: a crash or `kill -9` can lose the lines that are still in the queue.

## Benchmarks

Method, rules and limits: [`bench/README.md`](bench/README.md). Tables and raw data of
the general benchmarks: [`bench/results/before`](bench/results/before/README.md).

### A frozen server, before and after `attempt_timeout`

300 requests/s to 3 servers, and one freezes at a random moment. 10 runs per column,
shown as median (worst). RR is round robin, LC is least connections. "Recovery" uses
p95, so 0 can still hide a few slow requests; the third row counts them.

**Set 1**, working files on disk ([data](bench/results/freeze/README.md)):

| | RR before | RR after | LC before | LC after |
|---|---:|---:|---:|---:|
| Recovery, s | 6.62 (9.50) | 2.00 (4.25) | 0 (0) | 0 (5.75) |
| Server removed after, s | 6.18 (6.81) | 2.02 (2.03) | 5.99 (6.81) | 3.99 (5.90) |
| Requests over 1 s | 621 (930) | 205.5 (735) | 4 (477) | 8 (1,294) |
| Slowest request, ms | 10,031 (10,108) | 2,025 (6,343) | 10,022 (10,023) | 2,023 (5,937) |
| Failed requests | 0 (0) | 0 (0) | 0 (0) | 0 (0) |

**Set 2**, working files in memory ([data](bench/results/freeze-memory/README.md)):

| | RR before | RR after | LC before | LC after |
|---|---:|---:|---:|---:|
| Recovery, s | 6.00 (7.00) | 2.00 (2.00) | 0 (0) | 0 (0) |
| Server removed after, s | 5.99 (6.81) | 2.03 (2.03) | 5.99 (6.81) | 3.99 (4.00) |
| Requests over 1 s | 601 (683) | 205 (206) | 4 (5) | 8 (8) |
| Slowest request, ms | 10,024 (10,036) | 2,023 (2,027) | 10,022 (10,023) | 2,022 (2,023) |
| Failed requests | 0 (0) | 0 (0) | 0 (0) | 0 (0) |

**Why two sets:** in 8 of the 40 runs of set 1, 4 before and 4 after the change, nearly
every request stalled for a second or more, also on healthy servers. Those stalls make
up its worst cases. Set 2 repeats all 40 runs with the same seed and rules, but keeps the
working files in memory. It was added after seeing set 1, and it had no stalls.

This fits a slow disk as the cause but does not prove it. The sets ran at different
times, and every working file moved, not only the log.

## Tests

```sh
go test -race ./...
golangci-lint run
(cd bench && python3 -m unittest)
```
