import unittest

from analyze import percentile, recovery_time


def traffic(slow=(), failed=(), end=10):
    """100 requests per second from -5 s, with bad periods given as (from, to)."""
    def inside(t, periods):
        return any(a <= t < b for a, b in periods)
    times = [i / 100 for i in range(-500, end * 100)]
    return [(t, 0.5 if inside(t, slow) else 0.02, not inside(t, failed)) for t in times]


class RecoveryTime(unittest.TestCase):
    def test_no_effect(self):
        self.assertEqual(recovery_time(traffic(), 0)[0], 0)

    def test_failures_then_slowness(self):
        self.assertEqual(recovery_time(traffic(failed=[(0, 1)], slow=[(1, 2)]), 0)[0], 2)

    def test_a_short_good_spell_is_not_recovery(self):
        self.assertEqual(recovery_time(traffic(slow=[(0, 1), (3, 4)]), 0)[0], 4)

    def test_never_recovers(self):
        self.assertIsNone(recovery_time(traffic(slow=[(0, 10)]), 0)[0])

    def test_a_silent_gap_is_bad(self):
        rows = [r for r in traffic() if not 0 <= r[0] < 1]
        self.assertEqual(recovery_time(rows, 0)[0], 1)


class Percentile(unittest.TestCase):
    def test_nearest_rank(self):
        self.assertEqual(percentile(range(1, 101), 95), 95)
        self.assertEqual(percentile([7], 99), 7)


if __name__ == "__main__":
    unittest.main()
