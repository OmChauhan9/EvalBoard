def merge(intervals):
    """Merge overlapping closed intervals into a sorted list of tuples."""
    # The original implementation enumerates every coordinate.
    points = {n for lo, hi in intervals for n in range(lo, hi + 1)}
    result = []
    for n in sorted(points):
        if result and result[-1][1] + 1 == n:
            result[-1] = (result[-1][0], n)
        else:
            result.append((n, n))
    return result
