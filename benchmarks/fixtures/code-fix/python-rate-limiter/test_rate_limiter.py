import unittest

from rate_limiter import SlidingWindowLimiter


class SlidingWindowLimiterTest(unittest.TestCase):
    def test_enforces_exact_limit(self) -> None:
        rl = SlidingWindowLimiter(limit=2, window=10.0)
        self.assertTrue(rl.allow("user-1", 1.0))
        self.assertTrue(rl.allow("user-1", 2.0))
        self.assertFalse(rl.allow("user-1", 3.0))
        # Rejected call must not consume quota later.
        self.assertFalse(rl.allow("user-1", 9.0))

    def test_expires_exact_boundary(self) -> None:
        rl = SlidingWindowLimiter(limit=1, window=5.0)
        self.assertTrue(rl.allow("api", 10.0))
        self.assertFalse(rl.allow("api", 14.9))
        self.assertTrue(rl.allow("api", 15.0))

    def test_keys_are_isolated(self) -> None:
        rl = SlidingWindowLimiter(limit=1, window=10.0)
        self.assertTrue(rl.allow("a", 0.0))
        self.assertTrue(rl.allow("b", 0.0))
        self.assertFalse(rl.allow("a", 1.0))


if __name__ == "__main__":
    unittest.main()
