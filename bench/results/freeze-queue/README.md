# Benchmark results

Written by `run.py report`; do not edit. Each cell is the median of all runs,
then the lowest and highest run in brackets. The files next to this one hold every run.

```json
{
 "cpu": "12th Gen Intel(R) Core(TM) i5-12450H",
 "logical_cpus": 12,
 "memory_gib": 7.6,
 "system": "Linux 6.18.58.1-microsoft-standard-WSL2",
 "go": "go version go1.27.5 linux/amd64",
 "k6": "k6 v2.4.0 (commit/dd9395906d, go1.26.11, linux/amd64)",
 "commit": "f6c3752608877b201ffd3ca24bb05f651404df13",
 "uncommitted_code": false,
 "date": "2026-12-22"
}
```

| Benchmark | Runs | Recovery s | Removed after s | Took over 1 s | Slowest ms | Failed | Requests | Retries | Not sent |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| freeze-least_connections-new | 10 | 0.00 (0.00–2.75) | 3.99 (3.98–3.99) | 8 (8–26) | 2,022 (2,022–2,199) | 0 | 6,077 (6,073–6,086) | 8 (8–26) | 0 |
| freeze-least_connections-old | 10 | 0.00 | 5.99 (5.02–6.81) | 4 (4–5) | 10,022 (10,021–10,028) | 0 | 6,079 (6,074–6,242) | 4 (4–5) | 0 |
| freeze-round_robin-new | 10 | 2.00 (2.00–2.25) | 2.03 (2.02–2.03) | 205 | 2,023 (2,023–2,024) | 0 | 6,078 (6,071–6,097) | 205 | 0 |
| freeze-round_robin-old | 10 | 6.00 (5.00–7.00) | 5.99 (5.02–6.81) | 601 (504–683) | 10,028 (10,023–10,039) | 0 | 6,078 (6,071–6,211) | 601 (504–683) | 0 |
