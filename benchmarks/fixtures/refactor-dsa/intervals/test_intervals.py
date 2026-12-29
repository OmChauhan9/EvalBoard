import unittest

from intervals import merge


class IntervalTests(unittest.TestCase):
    def test_empty(self):
        self.assertEqual(merge([]), [])

    def test_overlaps_and_adjacent_endpoints(self):
        intervals = [(4, 5), (1, 3), (5, 8), (-4, 0), (6, 7), (1, 3)]
        before = intervals.copy()
        self.assertEqual(merge(intervals), [(-4, 0), (1, 3), (4, 8)])
        self.assertEqual(intervals, before)

    def test_singletons_and_nesting(self):
        self.assertEqual(merge([(9, 9), (-5, 5), (0, 0), (4, 7)]), [(-5, 7), (9, 9)])

    def test_many_intervals(self):
        self.assertEqual(merge([(n, n + 2) for n in reversed(range(30000))]), [(0, 30001)])
