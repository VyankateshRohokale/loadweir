# Benchmark results

Written by `run.py report`; do not edit. Each cell is the median run, then the
lowest and highest run in brackets. The files next to this one hold every run.

```json
{
 "cpu": "12th Gen Intel(R) Core(TM) i5-12450H",
 "logical_cpus": 12,
 "memory_gib": 7.6,
 "system": "Linux 6.18.58.1-microsoft-standard-WSL2",
 "go": "go version go1.27.5 linux/amd64",
 "k6": "k6 v2.4.0 (commit/dd9395906d, go1.26.11, linux/amd64)",
 "commit": "a1173a0601ba8edd7d98717a2f4e6634bb737738",
 "uncommitted_code": false,
 "date": "2026-12-22"
}
```

| Benchmark | Runs | Requests/s | p50 ms | p95 ms | p99 ms | Errors % | Not sent |
|---|---:|---:|---:|---:|---:|---:|---:|
| algorithms-equal-least_connections | 3 | 900 (897–900) | 20.97 (20.93–21.02) | 23.74 (21.51–29.17) | 130.15 (21.79–291.95) | 0.00 | 0 (0–45) |
| algorithms-equal-round_robin | 3 | 875 (866–900) | 21.12 (20.94–21.18) | 67.59 (21.53–254.52) | 948.34 (21.80–1,197.51) | 0.00 | 383 (0–511) |
| algorithms-equal-weighted_round_robin | 3 | 900 (896–900) | 20.98 (20.90–21.37) | 21.60 (21.46–287.90) | 21.88 (21.68–382.58) | 0.00 | 0 (0–54) |
| algorithms-slow-heavy-least_connections | 3 | 600 | 21.15 (21.14–21.26) | 81.22 (81.21–81.64) | 81.60 (81.57–311.08) | 0.00 | 0 |
| algorithms-slow-heavy-round_robin | 3 | 545 (544–546) | 21.46 (21.39–21.60) | 7,850.42 (7,827.69–7,870.80) | 8,687.76 (8,637.57–8,707.20) | 0.00 | 824 (817–847) |
| algorithms-slow-heavy-weighted_round_robin | 3 | 600 | 21.27 (21.15–21.32) | 81.37 (81.31–81.60) | 120.44 (81.88–362.37) | 0.00 | 0 (0–4) |
| algorithms-slow-light-least_connections | 3 | 300 | 21.25 (21.19–21.26) | 81.38 (81.19–81.57) | 143.11 (81.55–146.44) | 0.00 | 0 |
| algorithms-slow-light-round_robin | 3 | 300 | 21.56 (21.42–21.66) | 81.75 (81.58–81.96) | 85.18 (82.07–132.53) | 0.00 | 0 |
| algorithms-slow-light-weighted_round_robin | 3 | 300 | 21.24 (21.14–21.31) | 81.28 (81.19–81.42) | 81.67 (81.56–94.77) | 0.00 | 0 |
| overhead-fixed-rate-direct | 3 | 1,000 | 0.17 (0.16–0.17) | 0.28 (0.27–0.30) | 0.38 (0.36–0.39) | 0.00 | 0 |
| overhead-fixed-rate-loadweir | 3 | 1,000 | 0.38 (0.38–0.39) | 0.65 (0.64–0.66) | 0.90 (0.89–0.91) | 0.00 | 0 |
| overhead-max-rate-direct | 3 | 76,504 (72,661–76,967) | 0.36 (0.36–0.39) | 2.09 (2.07–2.16) | 3.09 (3.04–3.27) | 0.00 | 0 |
| overhead-max-rate-loadweir | 3 | 18,816 (17,439–19,309) | 2.52 (2.45–2.68) | 5.21 (5.09–5.71) | 6.75 (6.75–7.56) | 0.00 | 0 |

| Benchmark | Runs | Recovery s | Marked unhealthy s | Failed | Requests | Retries | Took over 1 s | Slowest ms | Not sent |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| failures-crash-least_connections | 3 | 0.00 | 0.01 | 0 | 6,070 (6,059–6,072) | 5 | 0 | 24 (24–33) | 0 |
| failures-crash-round_robin | 3 | 0.00 | 0.02 | 0 | 6,070 (6,056–6,072) | 5 | 0 | 35 (26–36) | 0 |
| failures-freeze-least_connections | 3 | 0.00 | 6.95 (6.95–6.96) | 0 | 6,068 (6,058–6,069) | 4 | 4 | 10,022 | 0 |
| failures-freeze-round_robin | 3 | 7.00 | 6.95 | 0 | 6,074 (6,061–6,075) | 697 (697–698) | 697 (697–698) | 10,028 (10,025–10,036) | 0 |

| Benchmark | Runs | Decision s | First request on new server s | Latency normal again s | Servers added | Failed | Requests | Not sent |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| scaleup-docker | 3 | 0.90 (0.89–0.91) | 1.21 (1.15–1.48) | 2.50 (2.25–3.00) | 2 | 0 | 36,014 | 0 |
| scaleup-in_process | 3 | 0.87 (0.87–0.88) | 0.87 (0.87–0.88) | 1.75 (1.50–1.75) | 2 | 0 | 36,014 | 0 |
