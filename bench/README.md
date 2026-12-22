# Benchmarks

`run.py` starts real processes, sends load with [k6](https://k6.io) and saves
every run in `results/latest/`, or in the folder given with `--out`.

Saved results: [`results/before`](results/before/README.md), from before the work on
frozen servers. Its `machine.json` names the exact commit.

```sh
python3 bench/run.py algorithms overhead failures scaleup
```

Needs Linux, Go, k6 and Python 3.11 or newer. Set `LOADWEIR_TEST_IMAGE` to the
demo image to include Docker in `scaleup`.

| Benchmark | Question | Setup |
|---|---|---|
| `algorithms` | Which algorithm copes best with a slow server? | 3 servers, each 10 requests at a time, 20 ms each. `equal`: 900 requests/s. `slow-light` and `slow-heavy`: one server needs 80 ms, at 300 and 600 requests/s |
| `overhead` | What does the load balancer cost? | 1 server that answers at once, reached directly and through Loadweir |
| `failures` | How long do clients notice a failure? | 300 requests/s, then one of 3 servers crashes (`SIGKILL`) or freezes (`SIGSTOP`) |
| `freeze` | Did `attempt_timeout` help with a frozen server? | As in `failures`, but the server freezes at a random point of the 2 s health check cycle. The version before the change and the current one get the same points (seed in `run.py` and in each result), in alternating order, 10 runs each |
| `scaleup` | How fast does new capacity arrive? | 200, then 1,200 requests/s, starting with 2 servers that can do 1,000 |

## Rules, written before the first run

- Requests are sent at a fixed rate, except in `overhead-max-rate`. Clients that
  wait for a slow server would send less and hide the problem.
- Each benchmark runs 3 times, and `freeze` 10 times. The tables show the median, lowest and highest
  run, and no run is left out.
- The first 3 seconds of `algorithms` and `overhead` are a warm-up and not counted.
- The autoscaler is on only in `scaleup`.
- **Recovery time** starts at the failure. Requests are grouped by start time into
  windows of 0.25 s. A window is bad if any request failed or if its p95 is over
  1.5 times the p95 from before the failure. Recovery is the end of the last bad
  window before 3 good seconds in a row; 0 means that no window was bad.
- Recovery time looks at p95, so it can miss a few very slow requests. "Took over
  1 s" counts those. (Added after a trial run, whose results were discarded.)
- **Scale-up time** goes from the jump in load to the start of the first request
  that the new server handled.
- "Not sent" counts requests that k6 was too busy to send. If it is not 0, the
  real load was lower than asked for.

## Notes on the saved results

- `algorithms-equal` is noisy: two of the three rounds had p99 up to 1.2 s and up
  to 511 requests not sent, while the first round was clean for every algorithm.
  Something else used the CPU, possibly progress checks made during the run. Do not
  use these runs to rank the algorithms on equal servers.
- In `algorithms-slow-heavy-round_robin`, 817 to 847 requests per run were not sent,
  so the real load was about 545 requests/s and not 600.

- `results/freeze` has 40 runs. In 8 of them, 4 of each version, at least 90% of the
  requests in some half second took over 100 ms, also on healthy servers and sometimes
  long before or after the freeze. So its worst cases are not only about the freeze.
  One possible cause: Loadweir waited for its log to be written, so a slow disk could
  delay replies. A separate test showed that this can happen, not that it did here.
- `results/freeze-memory` repeats all 40 runs with the same seed and with the working
  files in memory (`--work /dev/shm`). It was added after seeing the first set. None of
  its runs stalled. That fits a slow disk but does not prove it: the sets ran at
  different times, and all working files moved, not only the log.

- `results/freeze-queue` repeats them once more on disk, after the log queue was added.
  Nothing stalled, not even the old version, which has no queue. So the cause of the
  stalls in `results/freeze` is unknown.

## Limits

- k6, the load balancer and the servers share one computer and compete for its CPU.
- The network is the computer itself, so there is almost no network delay.
- The servers only sleep. The results show how the load balancer behaves, not how
  fast a real application would be.
- Weighted round robin gets weights that match the slow server exactly. In real
  life someone has to know and update them.
- The failure always comes at the same moment of the 2 s health check cycle, so the
  freeze results agree more closely than they would in real life. By the settings
  (every 2 s, 1 s timeout, 3 failures), detection takes between 5 and 7 s. These
  runs are near the slow end.
