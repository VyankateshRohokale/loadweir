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
 "commit": "f82f0595ffcca512c3eb56b11ae9a06313004ca2",
 "uncommitted_code": false,
 "date": "2026-12-22"
}
```

| Benchmark | Runs | Recovery s | Removed after s | Took over 1 s | Slowest ms | Failed | Requests | Retries | Not sent |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| freeze-least_connections-new | 10 | 0.00 | 3.99 (3.98–4.00) | 8 | 2,022 (2,022–2,023) | 0 | 6,078 (6,073–6,089) | 8 | 0 |
| freeze-least_connections-old | 10 | 0.00 | 5.99 (5.02–6.81) | 4 (4–5) | 10,022 (10,022–10,023) | 0 | 6,079 (6,073–6,090) | 4 (4–5) | 0 |
| freeze-round_robin-new | 10 | 2.00 | 2.03 (2.02–2.03) | 205 (205–206) | 2,023 (2,023–2,027) | 0 | 6,078 (6,075–6,099) | 205 (205–206) | 0 |
| freeze-round_robin-old | 10 | 6.00 (5.00–7.00) | 5.99 (5.02–6.81) | 601 (504–683) | 10,024 (10,023–10,036) | 0 | 6,075 (6,070–6,085) | 601 (504–683) | 0 |
