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
 "commit": "a5d57df4f109ff5b658708d958bde0637c0396b8",
 "uncommitted_code": false,
 "date": "2026-12-22"
}
```

| Benchmark | Runs | Recovery s | Removed after s | Took over 1 s | Slowest ms | Failed | Requests | Retries | Not sent |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| freeze-least_connections-new | 10 | 0.00 (0.00–5.75) | 3.99 (3.98–5.90) | 8 (8–1,294) | 2,023 (2,022–5,937) | 0 | 6,077 (5,996–6,163) | 8 (8–16) | 0 (0–86) |
| freeze-least_connections-old | 10 | 0.00 | 5.99 (5.02–6.81) | 4 (4–477) | 10,022 (10,022–10,023) | 0 | 6,080 (6,073–7,202) | 4 (4–5) | 0 |
| freeze-round_robin-new | 10 | 2.00 (2.00–4.25) | 2.02 (2.02–2.03) | 206 (204–735) | 2,025 (2,023–6,343) | 0 | 6,078 (6,071–6,504) | 205 (204–206) | 0 |
| freeze-round_robin-old | 10 | 6.62 (5.75–9.50) | 6.18 (5.72–6.81) | 621 (573–930) | 10,031 (10,024–10,108) | 0 | 6,075 (6,071–7,202) | 621 (573–683) | 0 |
