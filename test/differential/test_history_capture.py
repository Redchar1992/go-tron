"""Offline guards for the TIP-2935 header stream; no real node is contacted."""
import unittest
from unittest.mock import patch
import capture_hash_history as history


class HistoryCaptureTest(unittest.TestCase):
    @patch.object(history, "explorer_header", side_effect=lambda raw: raw)
    def test_history_pages_are_exact_and_linked(self, _):
        def make(n):
            return dict(number=n, blockID=f"{n:064x}", parentHash=f"{n-1:064x}", timestamp=n*3000)
        newer, a, b = map(make, (11, 10, 9))
        self.assertEqual(history.page([a, b], newer, 2), [a, b])
        self.assertEqual(history.page([a, b], newer, 1), [a])
        for rows in ([a], [a, a], [b, a], [a, dict(b, blockID="00"*32)],
                     [dict(a, timestamp=newer["timestamp"]), b], [a, dict(b, number=8)]):
            with self.subTest(rows=rows), self.assertRaises(ValueError):
                history.page(rows, newer, 2)
        fifty = [make(i) for i in range(60, 10, -1)]
        self.assertEqual(history.page(fifty, make(61), 50), fifty)
        for size in (49, 51):
            with self.assertRaises(ValueError):
                history.page([make(i) for i in range(60, 60-size, -1)], make(61), 50)
