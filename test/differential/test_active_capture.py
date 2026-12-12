"""Boundary and negative controls for high-activity signed callers."""
import gzip
import json
import unittest

import capture_ordered_transfers as ordered
import capture_transfer_funding as funding
import capture_holder_ledger as ledger


class SignedInputTests(unittest.TestCase):
    def test_address_width_and_exact_prefix(self):
        recipient = "cf"*20
        for prefix in (0, 0x40, 0x41, 0x42, 0x141):
            wire = "a9059cbb" + f"{prefix:024x}" + recipient + "00"*31 + "01"
            with self.subTest(prefix=prefix):
                if prefix in (0, 0x41):
                    self.assertEqual(ordered.destination(wire), "41"+recipient)
                else:
                    with self.assertRaises(ValueError):
                        ordered.destination(wire)
        wire = "a9059cbb" + "00"*12 + recipient + "00"*31 + "01"
        for data in (wire[:-2], wire+"00", "095ea7b3"+"00"*64, "a9059cbb"+"00"*63+"zz"):
            with self.assertRaises(ValueError):
                ordered.destination(data)

    def test_anchor_must_be_in_bound_history(self):
        d = ledger.ROOT/"test/differential/testdata"
        f = json.loads((d/"contract_block.json").read_bytes())
        short = gzip.decompress((d/"contract_block.headers.json.gz").read_bytes())
        older = gzip.decompress((d/"contract_block.hash-history.json.gz").read_bytes())
        # The parent is position zero. Age N requires N+1 headers.
        for part, limit in [(None, 1129), (older, 8192)]:
            for count in (limit-1, limit, limit+1):
                with self.subTest(limit=limit, count=count):
                    if count > limit:
                        with self.assertRaises(ValueError):
                            funding.linked_headers(f, short, part, count-1)
                    else:
                        chain = funding.linked_headers(f, short, part, count-1)
                        self.assertEqual(len(chain), count)
                        self.assertEqual(chain[-1]["blockID"], f["block"]["parentHash"])
                        self.assertEqual(chain[0]["number"], f["block"]["number"]-count)
        for x, y, n in ((short+b" ", older, 1), (short, older+b" ", 1212), (short, older,-1)):
            with self.assertRaises(ValueError):
                funding.linked_headers(f, x, y, n)


class DirectionTests(unittest.TestCase):
    sender, receiver, token = "ab"*20, "cd"*20, "11"*20

    def event(self, n, index=0, amount=1):
        return dict(blockNumber=hex(n), blockTimestamp=hex(n*3), blockHash="0x"+f"{n:016x}"+"22"*24,
                    transactionHash="0x"+"11"*32, transactionIndex="0x1", logIndex=hex(index),
                    address="0x"+self.token, removed=False, data="0x"+f"{amount:064x}",
                    topics=["0x"+ledger.TRANSFER, "0x"+"0"*24+self.sender, "0x"+"0"*24+self.receiver])

    def rpc(self, method, args):
        q, = args
        a, b = int(q["fromBlock"], 16), int(q["toBlock"], 16)
        direction = "from" if len(q["topics"]) == 2 else "to"
        self.queries.append((a, b, direction))
        if self.variant == "oversized" and direction == "to":
            return [self.event(a)]*self.size
        if self.variant == "oversized":
            return []
        if self.variant == "size":
            return [self.event(a, k) for k in range(self.size)]
        events = [self.event(n) for n in [2, 3, 4, 6, 7] if a <= n <= b]
        if direction == "to" and events:
            if self.variant == "missing":
                events.pop()
            elif self.variant == "duplicate":
                events.append(events[0])
            elif self.variant == "changed":
                events[0]["data"] = "0x"+f"{2:064x}"
        return events

    def collect(self, variant="", start=1, end=7, step=2, incoming=6):
        self.queries = []
        self.variant = variant
        return ledger.transfer_pages(self, self.token, {self.sender, self.receiver}, start, end, step, incoming)

    def test_distinct_ranges_and_overlap(self):
        rows, parts, incoming = self.collect()
        self.assertEqual(len(rows), 5)
        self.assertEqual([(x["fromBlock"], x["toBlock"], x["fromCount"], x["toCount"]) for x in parts],
                         [(1, 2, 1, 1), (3, 4, 2, 2), (5, 6, 1, 1), (7, 7, 1, 1)])
        self.assertEqual(incoming, [dict(fromBlock=1, toBlock=6, toCount=4), dict(fromBlock=7, toBlock=7, toCount=1)])
        self.assertCountEqual(self.queries, [(1, 2, "from"), (3, 4, "from"), (5, 6, "from"), (7, 7, "from"), (1, 6, "to"), (7, 7, "to")])
        for variant in ("missing", "changed", "duplicate"):
            with self.assertRaises(ValueError):
                self.collect(variant)

    def test_closed_intervals_and_response_limit(self):
        for step in (0, 1, 2, 4999, 5000, 5001):
            if 1 <= step <= 5000:
                self.collect(end=1, step=step, incoming=step)
            else:
                with self.assertRaises(ValueError):
                    self.collect(end=1, step=step, incoming=step)
        self.size = 9999
        self.assertEqual(len(self.collect("size", end=1)[0]), 9999)
        for size in (10000, 10001):
            self.size = size
            with self.assertRaises(ValueError):
                self.collect("oversized", end=1)



class IndependentWindowTests(unittest.TestCase):
    def test_preserve_local_ordinal_and_exact_transaction_join(self):
        import capture_transfer_window as window
        src, dst = "ac"*20, "de"*20
        h = dict(number=7, hash=f"{7:016x}"+"12"*24, timestamp=12000,
                 parentHash=f"{6:016x}"+"34"*24)
        t = dict(transactionIndex=3, hash="55"*32)
        e = dict(transactionIndex=3, logIndex=2, address=ordered.CONTRACT[2:],
                 topics=[ledger.TRANSFER, "0"*24+src, "0"*24+dst], data="00"*31+"09")
        block = dict(header=h, transactions=[t], logs=[e])
        holders = {"41"+src, "41"+dst}
        row, = window.events(block, holders)
        self.assertEqual(row, (7, 12, h["hash"], 3, 2, t["hash"], src, dst, 9))
        self.assertEqual(window.events(dict(header=h), holders), [])
        for bad in [dict(block, transactions=[]), dict(block, transactions=[t, t]),
                    dict(block, transactions=[dict(t, transactionIndex=4)]),
                    dict(block, logs=[e, e]), dict(block, logs=[e, dict(e, logIndex=1)]),
                    dict(block, logs=[dict(e, address=src)]),
                    dict(block, header=dict(h, timestamp=12001)),
                    dict(block, logs=[dict(e, data="ff"*31)])]:
            with self.assertRaises(ValueError):
                window.events(bad, holders)
        with self.assertRaises(ValueError):
            window.events(block, {"41"+"98"*20})

    def test_global_index_cannot_hide_reordering_or_duplicate(self):
        import capture_transfer_window as window
        # Two logs of one transaction: two local log numbers, both
        # different from their global block positions.
        def row(i, amount, tx=6):
            return (4, 123, "ef"*32, tx, i, "33"*32, "12"*20, "ab"*20, amount)
        native = [row(1, 10), row(3, 20)]
        rpc = [row(19, 10), row(21, 20)]
        window.compare(native, rpc)
        for other in [rpc[:1], rpc+rpc[1:], [row(19, 20), row(21, 10)], [row(19, 10), row(21, 20, tx=7)]]:
            with self.assertRaises(ValueError):
                window.compare(native, other)
