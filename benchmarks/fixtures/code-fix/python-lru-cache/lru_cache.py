from collections import OrderedDict


class LRUCache:
    """Fixed-capacity Least Recently Used cache."""

    def __init__(self, capacity: int) -> None:
        if capacity <= 0:
            raise ValueError("capacity must be positive")
        self.capacity = capacity
        self._items: OrderedDict[str, int] = OrderedDict()

    def get(self, key: str) -> int | None:
        if key not in self._items:
            return None
        return self._items[key]

    def put(self, key: str, value: int) -> None:
        if len(self._items) >= self.capacity:
            self._items.popitem(last=False)
        self._items[key] = value
        self._items.move_to_end(key)
