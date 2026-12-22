#!/usr/bin/env python3
"""Runs the benchmarks and saves every raw result.

    python3 bench/run.py algorithms overhead failures scaleup   # some or all
    python3 bench/run.py report                                 # tables only
    python3 bench/run.py freeze --runs 10 --out freeze          # old against new

Needs Linux, Go, k6, and nothing from PyPI. Everything runs on one machine: k6,
the load balancer and the servers share its CPU. See bench/README.md.
"""

import argparse
import csv
import datetime
import gzip
import json
import os
import pathlib
import platform
import random
import shutil
import signal
import statistics
import subprocess
import tempfile
import time
import urllib.error
import urllib.request

from analyze import percentile, recovery_time

HERE = pathlib.Path(__file__).resolve().parent
RESULTS = HERE / "results" / "latest"  # changed by --out
LB = "http://127.0.0.1:8080/bench"
ADMIN = "http://127.0.0.1:9090"
CONTROL = 9100  # fault settings of backend n are on port CONTROL + n


class Lab:
    """Processes of one run. Leaving the with block stops them all."""

    def __init__(self, work):
        self.work = work
        self.processes = []

    def __enter__(self):
        return self

    def __exit__(self, *_):
        for p in reversed(self.processes):
            if p.poll() is None:
                p.send_signal(signal.SIGCONT)  # a frozen process cannot exit
                p.terminate()
        for p in reversed(self.processes):
            try:
                p.wait(timeout=45)
            except subprocess.TimeoutExpired:
                p.kill()

    def start(self, *command, log=None):
        out = open(log, "wb") if log else subprocess.DEVNULL
        p = subprocess.Popen(command, stdout=out, stderr=subprocess.STDOUT if log else out, cwd=self.work)
        self.processes.append(p)
        return p

    def backend(self, n, service_time="20ms", max_concurrent=10, delay_ms=0):
        p = self.start(self.work / "demobackend", "-id", f"s{n}", "-addr", f"127.0.0.1:{9000 + n}",
                       "-control-addr", f"127.0.0.1:{CONTROL + n}",
                       "-service-time", service_time, "-max-concurrent", str(max_concurrent))
        wait_for(f"http://127.0.0.1:{9000 + n}/healthz")
        if delay_ms:
            body = json.dumps({"delay_ms": delay_ms}).encode()
            urllib.request.urlopen(f"http://127.0.0.1:{CONTROL + n}/", data=body, timeout=5).close()
        return p

    def balancer(self, config, program="loadweir"):
        path = self.work / "config.yaml"
        path.write_text(config)
        log = self.work / "loadweir.log"
        self.start(self.work / program, "-config", path, log=log)
        wait_for(ADMIN + "/metrics")
        return log

    def k6(self, records=False, **env):
        """Starts k6. Call finish() with the result to wait and get the numbers."""
        env["SUMMARY"] = self.work / "summary.json"
        command = ["k6", "run", "--quiet", "--no-usage-report"]
        if records:
            env["K6_CSV_TIME_FORMAT"] = "unix_micro"
            command += ["--out", f"csv={self.work / 'requests.csv'}"]
        env = {**os.environ, **{k: str(v) for k, v in env.items()}}
        p = subprocess.Popen([*command, HERE / "load.js"], env=env, cwd=self.work,
                             stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
        self.processes.append(p)
        return p

    def finish(self, k6, seconds):
        _, err = k6.communicate(timeout=300)
        if k6.returncode:
            raise RuntimeError(f"k6 failed: {err}")
        metrics = json.loads((self.work / "summary.json").read_text())

        def values(name):
            return metrics.get(name, {}).get("values", {})
        latency = values("http_req_duration{phase:measure}")
        count = values("http_reqs{phase:measure}")["count"]
        return {
            "requests": count,
            "requests_per_second": count / seconds,
            "p50_ms": latency["med"], "p95_ms": latency["p(95)"], "p99_ms": latency["p(99)"], "max_ms": latency["max"],
            "error_rate": values("http_req_failed{phase:measure}")["rate"],
            # Requests k6 could not send in time. If not 0, the load was lower than asked for.
            "not_sent": values("dropped_iterations{scenario:measure}").get("count", 0),
        }

    def records(self):
        """All requests as (start, duration, status), sorted. Times in seconds."""
        rows = []
        with open(self.work / "requests.csv", newline="") as f:
            for row in csv.DictReader(f):
                if row["metric_name"] == "http_req_duration":
                    duration = float(row["metric_value"]) / 1000
                    rows.append((int(row["timestamp"]) / 1e6 - duration, duration, int(row["status"] or 0)))
        return sorted(rows)

    def log_events(self):
        with open(self.work / "loadweir.log") as f:
            for line in f:
                if line.startswith("{"):
                    yield json.loads(line)


def wait_for(url):
    deadline = time.time() + 20
    while True:
        try:
            urllib.request.urlopen(url, timeout=1).close()
            return
        except (urllib.error.URLError, OSError):
            if time.time() > deadline:
                raise
            time.sleep(0.05)


def timestamp(event):
    """Unix time of a log line. Python reads at most microseconds, Go writes nanoseconds."""
    whole, _, fraction = event["time"].rstrip("Z").partition(".")
    base = datetime.datetime.fromisoformat(whole).replace(tzinfo=datetime.timezone.utc).timestamp()
    return base + float("0." + (fraction or "0"))


def static_config(algorithm, servers=3, weights=None):
    weights = weights or [1] * servers
    lines = [f"  - {{id: s{n}, url: 'http://127.0.0.1:{9000 + n}', weight: {w}}}" for n, w in enumerate(weights, 1)]
    return f"algorithm: {algorithm}\nbackends:\n" + "\n".join(lines) + "\n"


def save(name, run, conditions, result, records=None, origin=0.0):
    out = {"benchmark": name, "run": run, "conditions": conditions, "result": result}
    (RESULTS / f"{name}-{run}.json").write_text(json.dumps(out, indent=1) + "\n")
    if records:
        # Times are relative to the event of interest, e.g. the kill.
        with gzip.GzipFile(RESULTS / f"{name}-{run}.csv.gz", "wb", mtime=0) as f:
            f.write(b"start_s,duration_ms,status\n")
            for start, duration, status in records:
                f.write(f"{start - origin:.4f},{duration * 1000:.3f},{status}\n".encode())
    print(f"{name} run {run}: " + ", ".join(
        f"{k}={v:.4g}" if isinstance(v, float) else f"{k}={v}" for k, v in result.items()), flush=True)


# ---- Benchmarks ----

ALGORITHMS = ["round_robin", "weighted_round_robin", "least_connections"]


def algorithms(work, runs, duration):
    """Each server can do 10 requests at a time, 20 ms each: at most 500 per second."""
    scenarios = {
        # name: (requests per second, extra delay of s3 in ms, weights for weighted round robin)
        "equal": (900, 0, [1, 1, 1]),
        # s3 needs 80 ms, so it can do 125 per second. The weights match the speeds.
        "slow-light": (300, 60, [4, 4, 1]),   # an equal share is 100: s3 can keep up
        "slow-heavy": (600, 60, [4, 4, 1]),   # an equal share is 200: s3 cannot keep up
    }
    for run in range(1, runs + 1):
        for name, (rate, delay, weights) in scenarios.items():
            # A different order each time, so that no algorithm always goes first.
            for i in range(len(ALGORITHMS)):
                algorithm = ALGORITHMS[(i + run) % len(ALGORITHMS)]
                config = static_config(algorithm, weights=weights)
                with Lab(work) as lab:
                    for n in (1, 2, 3):
                        lab.backend(n, delay_ms=delay if n == 3 else 0)
                    lab.balancer(config)
                    result = lab.finish(lab.k6(RATE=rate, DURATION=duration), duration)
                save(f"algorithms-{name}-{algorithm}", run,
                     {"rate": rate, "s3_extra_delay_ms": delay, "seconds": duration, "config": config}, result)


def overhead(work, runs, duration):
    """One server that answers at once, reached directly and through Loadweir."""
    config = static_config("round_robin", servers=1)
    modes = {"fixed-rate": {"MODE": "rate", "RATE": 1000}, "max-rate": {"MODE": "max", "CLIENTS": 50}}
    for run in range(1, runs + 1):
        for mode, env in modes.items():
            for via in ("direct", "loadweir") if run % 2 else ("loadweir", "direct"):
                with Lab(work) as lab:
                    lab.backend(1, service_time="0s", max_concurrent=1000)
                    lab.balancer(config)  # also runs, idle, when it is not used
                    target = LB if via == "loadweir" else "http://127.0.0.1:9001/bench"
                    result = lab.finish(lab.k6(TARGET=target, DURATION=duration, **env), duration)
                save(f"overhead-{mode}-{via}", run, {**env, "seconds": duration, "config": config}, result)


def failures(work, runs, duration):
    """One of three servers crashes, or freezes: it accepts connections but never answers."""
    rate, before, after = 300, 6, 20
    for run in range(1, runs + 1):
        for fault, sig in (("crash", signal.SIGKILL), ("freeze", signal.SIGSTOP)):
            for algorithm in ("round_robin", "least_connections"):
                config = static_config(algorithm)
                with Lab(work) as lab:
                    servers = [lab.backend(n) for n in (1, 2, 3)]
                    lab.balancer(config)
                    k6 = lab.k6(records=True, CLIENTS=1500, RATE=rate, WARMUP=2, DURATION=before + after)
                    begin = time.time()
                    time.sleep(2 + before)
                    servers[1].send_signal(sig)
                    fault_at = time.time()
                    not_sent = lab.finish(k6, before + after)["not_sent"]
                    rows = lab.records()
                    detected = next((timestamp(e) - fault_at for e in lab.log_events()
                                     if e["event"] == "health_changed" and e["server_id"] == "s2"
                                     and e["to"] == "unhealthy"), None)
                    retries = sum(e["event"] == "retry" for e in lab.log_events())
                rows = [r for r in rows if r[0] >= begin + 3]  # skip the start of k6 and the warm-up
                seconds, limit = recovery_time([(s, d, status == 200) for s, d, status in rows], fault_at)
                later = [r for r in rows if r[0] >= fault_at]
                save(f"failures-{fault}-{algorithm}", run,
                     {"rate": rate, "seconds_before": before, "seconds_after": after, "config": config},
                     {"recovery_s": seconds, "marked_unhealthy_after_s": detected, "retries": retries,
                      "requests_after_fault": len(later), "failed_after_fault": sum(r[2] != 200 for r in later),
                      "over_1s_total": sum(r[1] > 1 for r in rows), "not_sent": not_sent,
                      "p95_before_ms": percentile([r[1] for r in rows if r[0] < fault_at], 95) * 1000,
                      "p95_limit_ms": limit * 1000, "max_after_ms": max(r[1] for r in later) * 1000},
                     rows, fault_at)


OLD = "a1173a0601ba8edd7d98717a2f4e6634bb737738"  # before attempt_timeout existed
SEED = 20261222


def freeze(work, runs, duration):
    """One of three servers freezes at a random point of the 2 s health check cycle.

    Compares the version before attempt_timeout with the current one. Both use the
    same config, so each has its own defaults, and the same random points.
    """
    source = work / "old"
    source.mkdir()
    archive = subprocess.run(["git", "archive", OLD, "cmd", "internal", "go.mod", "go.sum"],
                             check=True, cwd=HERE.parent, capture_output=True).stdout
    subprocess.run(["tar", "-x", "-C", source], input=archive, check=True)
    subprocess.run(["go", "build", "-o", work / "loadweir-old", "./cmd/loadweir"], check=True, cwd=source)
    programs = {"old": "loadweir-old", "new": "loadweir"}

    points = random.Random(SEED)
    rate, before, after = 300, 6, 14
    for run in range(1, runs + 1):
        delay = points.uniform(0, 2)
        for i, algorithm in enumerate(("round_robin", "least_connections")):
            for version in ("old", "new") if (run + i) % 2 else ("new", "old"):
                config = static_config(algorithm)
                with Lab(work) as lab:
                    servers = [lab.backend(n) for n in (1, 2, 3)]
                    lab.balancer(config, programs[version])
                    started = next(timestamp(e) for e in lab.log_events() if e["event"] == "started")
                    k6 = lab.k6(records=True, CLIENTS=1500, RATE=rate, WARMUP=2, DURATION=before + 2 + after)
                    # From the start of Loadweir, so that delay alone sets the point in the cycle.
                    time.sleep(max(0, started + 2 + before + delay - time.time()))
                    servers[1].send_signal(signal.SIGSTOP)
                    fault_at = time.time()
                    not_sent = lab.finish(k6, before + 2 + after)["not_sent"]
                    rows = [r for r in lab.records() if r[0] >= started + 4]
                    events = list(lab.log_events())
                removal = next((e for e in events if e["event"] == "health_changed" and e["server_id"] == "s2"
                                and e["to"] == "unhealthy"), None)
                seconds, limit = recovery_time([(s, d, status == 200) for s, d, status in rows], fault_at)
                later = [r for r in rows if r[0] >= fault_at]
                save(f"freeze-{algorithm}-{version}", run,
                     {"seed": SEED, "delay_s": delay, "point_in_check_cycle_s": (fault_at - started) % 2,
                      "commit": OLD if version == "old" else "see machine.json", "rate": rate, "config": config},
                     {"recovery_s": seconds, "removed_after_s": timestamp(removal) - fault_at if removal else None,
                      "removed_by": removal["source"] if removal else None,
                      "over_1s_total": sum(r[1] > 1 for r in rows), "slowest_ms": max(r[1] for r in rows) * 1000,
                      "failed": sum(r[2] != 200 for r in rows), "requests": len(rows),
                      "requests_after_fault": len(later), "retries": sum(e["event"] == "retry" for e in events),
                      "not_sent": not_sent, "p95_limit_ms": limit * 1000},
                     rows, fault_at)


def scaleup(work, runs, duration):
    """Load jumps from 200 to 1,200 requests per second. Two servers can do 1,000."""
    before, after = 5, 30
    image = os.environ.get("LOADWEIR_TEST_IMAGE")
    kinds = ["in_process"] + (["docker"] if image else [])
    for run in range(1, runs + 1):
        for kind in kinds:
            image_option = f", image: {image}" if kind == "docker" else ""
            config = f"""algorithm: least_connections
provision: {{kind: {kind}, count: 2, service_time: 20ms, max_concurrent: 10{image_option}}}
autoscale: {{enabled: true, min: 2, max: 6, up_in_flight: 8, up_p95: 200ms, down_in_flight: 3,
  down_p95: 100ms, up_cooldown: 5s, down_cooldown: 30s, replace_after: 10s}}
"""
            with Lab(work) as lab:
                lab.balancer(config)
                k6 = lab.k6(records=True, CLIENTS=1000, RATE=200, STEP=1200, WARMUP=before, DURATION=after)
                not_sent = lab.finish(k6, after)["not_sent"]
                rows = lab.records()
                events = list(lab.log_events())
            # The jump is the first moment with far more than 200 requests per second.
            starts = [r[0] for r in rows]
            jump = next(starts[i] for i in range(len(starts) - 60) if starts[i + 60] - starts[i] < 0.1)
            decided = [timestamp(e) - jump for e in events if e["event"] == "scale_up" and timestamp(e) > jump]
            first = min((timestamp(e) - e["duration_ms"] / 1000 - jump for e in events
                         if e["event"] == "request_completed" and e["server_id"] == "s3"), default=None)
            seconds, limit = recovery_time([(s, d, status == 200) for s, d, status in rows if s >= starts[0] + 1], jump)
            later = [r for r in rows if r[0] >= jump]
            save(f"scaleup-{kind}", run,
                 {"rate_before": 200, "rate_after": 1200, "seconds_after": after, "config": config},
                 {"decision_s": decided[0] if decided else None, "new_server_first_request_s": first,
                  "latency_normal_again_s": seconds, "p95_limit_ms": limit * 1000,
                  "servers_added": len(decided), "requests_after_jump": len(later),
                  "failed_after_jump": sum(r[2] != 200 for r in later), "not_sent": not_sent,
                  "max_after_ms": max(r[1] for r in later) * 1000},
                 rows, jump)


# ---- Machine and report ----

def machine():
    def output(*command):
        return subprocess.run(command, capture_output=True, text=True, check=True, cwd=HERE).stdout.strip()
    cpu = next(line.split(":")[1].strip() for line in open("/proc/cpuinfo") if line.startswith("model name"))
    memory = int(next(line.split()[1] for line in open("/proc/meminfo") if line.startswith("MemTotal"))) / 1024**2
    changed = output("git", "status", "--porcelain", "--", "../cmd", "../internal", "../go.mod", "*.py", "*.js")
    return {"cpu": cpu, "logical_cpus": os.cpu_count(), "memory_gib": round(memory, 1),
            "system": f"{platform.system()} {platform.release()}", "go": output("go", "version"),
            "k6": output("k6", "version").splitlines()[0], "commit": output("git", "rev-parse", "HEAD"),
            "uncommitted_code": bool(changed), "date": datetime.date.today().isoformat()}


def report():
    """Writes results/README.md: the median of all runs, with the lowest and highest."""
    groups = {}
    for path in sorted(RESULTS.glob("*-[0-9]*.json")):
        data = json.loads(path.read_text())
        groups.setdefault(data["benchmark"], []).append(data["result"])

    def show(results, key, scale=1, digits=1):
        values = [r[key] for r in results]
        if any(v is None for v in values):
            return "/".join("never" if v is None else f"{v * scale:.{digits}f}" for v in values)
        texts = [f"{v * scale:,.{digits}f}" for v in (statistics.median(values), min(values), max(values))]
        return texts[0] if texts[1] == texts[2] else f"{texts[0]} ({texts[1]}–{texts[2]})"

    tables = {
        ("algorithms", "overhead"): [("Requests/s", "requests_per_second", 1, 0), ("p50 ms", "p50_ms", 1, 2),
                                     ("p95 ms", "p95_ms", 1, 2), ("p99 ms", "p99_ms", 1, 2),
                                     ("Errors %", "error_rate", 100, 2), ("Not sent", "not_sent", 1, 0)],
        ("failures",): [("Recovery s", "recovery_s", 1, 2), ("Marked unhealthy s", "marked_unhealthy_after_s", 1, 2),
                        ("Failed", "failed_after_fault", 1, 0), ("Requests", "requests_after_fault", 1, 0),
                        ("Retries", "retries", 1, 0), ("Took over 1 s", "over_1s_total", 1, 0),
                        ("Slowest ms", "max_after_ms", 1, 0), ("Not sent", "not_sent", 1, 0)],
        ("freeze",): [("Recovery s", "recovery_s", 1, 2), ("Removed after s", "removed_after_s", 1, 2),
                      ("Took over 1 s", "over_1s_total", 1, 0), ("Slowest ms", "slowest_ms", 1, 0),
                      ("Failed", "failed", 1, 0), ("Requests", "requests", 1, 0), ("Retries", "retries", 1, 0),
                      ("Not sent", "not_sent", 1, 0)],
        ("scaleup",): [("Decision s", "decision_s", 1, 2), ("First request on new server s", "new_server_first_request_s", 1, 2),
                       ("Latency normal again s", "latency_normal_again_s", 1, 2), ("Servers added", "servers_added", 1, 0),
                       ("Failed", "failed_after_jump", 1, 0), ("Requests", "requests_after_jump", 1, 0),
                       ("Not sent", "not_sent", 1, 0)],
    }
    lines = ["# Benchmark results", "", "Written by `run.py report`; do not edit. Each cell is the median of all runs,",
             "then the lowest and highest run in brackets. The files next to this one hold every run.", ""]
    if (RESULTS / "machine.json").exists():
        lines += ["```json", (RESULTS / "machine.json").read_text().strip(), "```", ""]
    for prefixes, columns in tables.items():
        names = [n for n in groups if n.startswith(prefixes)]
        if names:
            lines += ["| Benchmark | Runs | " + " | ".join(c[0] for c in columns) + " |", "|---|" + "---:|" * (len(columns) + 1)]
            lines += [f"| {n} | {len(groups[n])} | " + " | ".join(show(groups[n], *c[1:]) for c in columns) + " |" for n in names]
            lines.append("")
    RESULTS.mkdir(parents=True, exist_ok=True)
    (RESULTS / "README.md").write_text("\n".join(lines), encoding="utf-8")


BENCHMARKS = {f.__name__: f for f in (algorithms, overhead, failures, freeze, scaleup)}


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("what", nargs="+", choices=[*BENCHMARKS, "report"])
    parser.add_argument("--runs", type=int, default=3)
    parser.add_argument("--duration", type=int, default=15, help="measured seconds for algorithms and overhead")
    parser.add_argument("--out", default="latest", help="folder inside results/")
    parser.add_argument("--work", help="folder for logs and other working files; /dev/shm keeps them in memory")
    args = parser.parse_args()
    global RESULTS
    RESULTS = HERE / "results" / args.out
    chosen = [w for w in args.what if w != "report"]
    if chosen:
        for tool in ("go", "k6"):
            if not shutil.which(tool):
                raise SystemExit(f"{tool} is not installed")
        RESULTS.mkdir(parents=True, exist_ok=True)
        (RESULTS / "machine.json").write_text(json.dumps(machine(), indent=1) + "\n")
        with tempfile.TemporaryDirectory(prefix="loadweir-bench-", dir=args.work) as folder:
            work = pathlib.Path(folder)
            subprocess.run(["go", "build", "-o", work, "./cmd/loadweir", "./cmd/demobackend"], check=True, cwd=HERE.parent)
            for name in chosen:
                BENCHMARKS[name](work, args.runs, args.duration)
    report()


if __name__ == "__main__":
    main()
