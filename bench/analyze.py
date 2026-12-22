"""Turns raw request records into the numbers we report. No I/O in here."""

import math

WINDOW = 0.25       # seconds of requests that are judged together
TOLERANCE = 1.5     # a window is normal up to this many times the usual p95
STEADY = 3.0        # seconds without a bad window that count as recovered


def percentile(values, p):
    """The smallest value that at least p percent of the values do not exceed."""
    ordered = sorted(values)
    return ordered[max(0, math.ceil(len(ordered) * p / 100) - 1)]


def recovery_time(requests, fault_at):
    """Seconds from a fault until clients no longer notice it.

    requests holds (start, duration, ok) in seconds. They are grouped by start
    time, so the answer is about what a client that arrives then would see. A
    window is bad if a request failed or its p95 is above TOLERANCE times the
    p95 from before the fault. Returns (seconds, limit): seconds is 0 if no
    window was bad, and None if it had not recovered when the run ended.
    """
    before = [d for start, d, _ in requests if start < fault_at]
    limit = percentile(before, 95) * TOLERANCE
    windows = {}
    for start, duration, ok in requests:
        if start >= fault_at:
            windows.setdefault(int((start - fault_at) / WINDOW), []).append((duration, ok))
    last = max(windows)
    end = 0.0  # end of the latest bad window so far
    for i in range(last + 1):
        if i * WINDOW - end >= STEADY:
            return end, limit
        rows = windows.get(i, [])
        # A window without requests is bad too: nothing shows that it was fine.
        if not rows or not all(ok for _, ok in rows) or percentile([d for d, _ in rows], 95) > limit:
            end = (i + 1) * WINDOW
    return (end if last * WINDOW - end >= STEADY else None), limit
