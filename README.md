# Loadweir

An HTTP load balancer in Go, built on the standard library. It spreads requests over
servers, notices broken ones, retries safely, and starts or removes servers as the load
changes. It is a learning project and not meant for production.

**[Live demo](https://loadweir.onrender.com/_loadweir/)**: press **Send load**, then **Kill a server**. It sleeps when
nobody uses it, so the first visit can take about a minute.

- Round robin, least connections and smooth weighted round robin
- Active and passive health checks, safe retries, and a timeout for frozen servers
- An autoscaler that drains servers before removing them
- Servers in Docker containers, or inside the program for a demo without Docker
- Prometheus metrics, structured JSON logs, and a live dashboard
- Two dependencies: the Prometheus client and a YAML parser

## Architecture

```mermaid
flowchart TD
  client[Clients] --> proxy[Reverse proxy<br/>retries, timeouts]
  proxy <-->|pick a server| pool[Server pool<br/>algorithm, in-flight counts]
  proxy -->|requests| servers[Servers<br/>Docker or in-process]
  proxy -->|results| health[Health checker]
  proxy -->|latency| scaler[Autoscaler]
  health -->|probes| servers
  health -->|healthy or not| pool
  pool -->|in-flight| scaler
  scaler --> fleet[Fleet]
  fleet -->|start, drain, stop| servers
```

Every part reports its events to one log. Metrics and the dashboard count these events,
and a bounded queue writes them out as JSON lines.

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

## Live demo

<https://loadweir.onrender.com/_loadweir/> runs on Render's free plan, set up by
[`configs/demo.yaml`](configs/demo.yaml) and [`render.yaml`](render.yaml): one port,
in-process servers, no admin token and no fault injection.
To try it locally, run this and open <http://127.0.0.1:10000/_loadweir/>:

```sh
go run ./cmd/loadweir -config configs/demo.yaml
```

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

If one server is slow for a reason that more servers do not fix, p95 can still push
the count to `max`.

## Logging

One JSON object per line on standard output. Requests never wait for the log: lines go
into a queue in memory (at most 8,192 lines or 8 MiB) and one goroutine writes them.

- If the queue is full, new lines are dropped, not the requests. They are counted in
  `loadweir_log_lines_dropped_total`, and a `log_lines_dropped` line marks the gap.
- Metrics and the dashboard count events before the queue, so they stay exact.
- On shutdown the queue is flushed for at most 2 s.
- The tradeoff: a crash or `kill -9` can lose the lines that are still in the queue.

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

## Design decisions

| Decision | Why | Cost |
|---|---|---|
| The pool chooses a server and counts the request under one lock | Otherwise many requests could pick the same "least busy" server at once | All requests share a short lock |
| Retry only idempotent requests without a body, and only if there was no response | The first server may already have done the work | A failed POST is reported to the client |
| A 500 is passed on and not retried | It is an answer, and the next server would often give the same one | Clients see errors of a broken server until passive checks remove it |
| Health checks never remove the last healthy server because of failed requests | A bad server is better than none | Clients may keep getting its errors |
| The autoscaler's decision is a pure function | Every rule can be tested without servers or waiting | Measuring and acting live in separate code |
| A new server joins only after a passed health check | No client meets a server that is still starting | Capacity arrives slightly later |
| The log is the one place where events are reported | Metrics and the dashboard cannot disagree with it | Event names must stay stable |
| Log lines are dropped rather than requests delayed | A slow disk must not slow clients | A crash or a long stall can lose lines |

## Benchmarks

All numbers come from one laptop (i5-12450H, WSL2), where k6, Loadweir and the servers
share the CPU, and the servers only sleep. They show how Loadweir behaves, not how fast
it would be elsewhere. Method, rules and limits: [`bench/README.md`](bench/README.md).

### Algorithms, overhead and scaling

3 runs each, shown as median (lowest–highest). Measured before `attempt_timeout` and the
log queue were added ([all tables and raw data](bench/results/before/README.md)).

One of three servers is 4 times slower, and clients ask for 600 requests/s:

| Algorithm | p50 ms | p95 ms | p99 ms | Requests/s reached |
|---|---:|---:|---:|---:|
| Round robin | 21.5 | **7,850** (7,828–7,871) | 8,688 (8,638–8,707) | 545 |
| Weighted round robin, 4:4:1 | 21.3 | 81.4 (81.3–81.6) | 120.4 (81.9–362.4) | 600 |
| Least connections | 21.2 | 81.2 (81.2–81.6) | 81.6 (81.6–311.1) | 600 |

| Question | Result |
|---|---|
| Added latency at 1,000 requests/s, p50 | 0.17 ms direct, 0.38 ms through Loadweir |
| Highest rate with 50 clients | 76,504 requests/s direct, **18,816** through Loadweir |
| One of 3 servers crashes at 300 requests/s | 0 failed requests, 5 retries, no slow period |
| Load jumps from 200 to 1,200 requests/s: first request on a new server | 0.87 s in-process, 1.21 s (1.15–1.48) with Docker |
| The same: p95 back to normal | 1.75 s in-process, 2.50 s (2.25–3.00) with Docker |

The comparison with equal servers was disturbed by other work on the machine, so it is
not used to rank the algorithms.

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

**Set 3**, on disk again, after the log queue was added ([data](bench/results/freeze-queue/README.md)).
"Before" is the same old version as above, so "after" now includes both changes:

| | RR before | RR after | LC before | LC after |
|---|---:|---:|---:|---:|
| Recovery, s | 6.00 (7.00) | 2.00 (2.25) | 0 (0) | 0 (2.75) |
| Server removed after, s | 5.99 (6.81) | 2.03 (2.03) | 5.99 (6.81) | 3.99 (3.99) |
| Requests over 1 s | 601 (683) | 205 (205) | 4 (5) | 8 (26) |
| Slowest request, ms | 10,028 (10,039) | 2,023 (2,024) | 10,022 (10,028) | 2,022 (2,199) |
| Failed requests | 0 (0) | 0 (0) | 0 (0) | 0 (0) |

No run stalled, **not even with the old version, which still waits for its log**. So these
results do not show that logging caused the stalls in set 1. The cause is unknown. That a
blocked log delayed replies, and no longer does, is shown by a separate test
(`TestBlockedLogDoesNotDelayReplies`).

With least connections the change has a cost: more requests take over 1 s than before,
although each waits about 2 s and not 10 s. In the worst run of set 3 it was 26. During a
short slowdown the healthy servers had more requests in flight, so the frozen one probably
looked idle more often.

## Known limits

- A server that passes `/healthz` but fails real requests will be removed and
  brought back repeatedly.
- If a server stalls after sending its headers, no timeout cuts it off.
- **Least connections goes back to a frozen server.** It picks the server with the
  fewest requests in flight. A frozen server first looks busy, because its requests
  never finish. After `attempt_timeout` they are cut off and moved elsewhere, so the
  server has none left, looks idle and is picked again. This repeats until 5 failures
  in a row remove it.

  Measured, and the same in all three sets above: median of 10
  runs at 300 requests/s with one of 3 servers frozen: 8 requests took over 1 s,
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
- The autoscaler adds one server at a time, so a sudden spike takes several steps. It also
  assumes that more servers help.
- No TLS, so the admin token travels as plain text unless a TLS proxy is in front.
- One visitor can use up the shared limit of a demo button for everyone.
- Everything runs in one process on one machine. If it stops, traffic stops.

## Tests

```sh
go test -race ./...
golangci-lint run
(cd bench && python3 -m unittest)
```

GitHub Actions runs the same checks, including a test with real Docker containers. The
tests cover a server dying and recovering under load, a frozen server, a total outage,
scaling up, and scaling down without dropping requests.
