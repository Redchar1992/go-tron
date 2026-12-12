"""The common receiver is a dependency, not a source of state or paid energy."""
import csv
from copy import deepcopy
import hashlib
import io
import unittest

from capture_holder_ledger import COLUMNS
from capture_ordered_transfers import CONTRACT, slot
from capture_sweeps import select, project


class SweepSelection(unittest.TestCase):
    @staticmethod
    def signed(i):
        wire = i.to_bytes(2, "big")
        value = dict(contract_address=CONTRACT, owner_address=f"41{i:040x}",
                     data="a9059cbb" + f"{999:064x}{3:064x}")
        call = dict(type="TriggerSmartContract", parameter=dict(value=value))
        return dict(txID=hashlib.sha256(wire).hexdigest(), raw_data_hex=wire.hex(),
                    signature=["ff"*65], raw_data=dict(contract=[call], fee_limit=50_000_000))

    def setUp(self):
        self.block = dict(transactions=[self.signed(i) for i in range(1, 63)])

    def test_full_signed_cohort_without_results(self):
        calls, tracked = select(self.block)
        self.assertEqual(len(tracked), 63)
        self.assertEqual([i for i, *_ in calls], list(range(62)))
        for result in ("OUT_OF_ENERGY", "SUCCESS"):
            for t in self.block["transactions"]:
                t["ret"] = [{"contractRet": result}]
            self.assertEqual(select(self.block), (calls, tracked))
        for n in (61, 63):
            with self.assertRaises(ValueError):
                select(dict(transactions=[self.signed(i) for i in range(1, n+1)]))

    def test_one_action_per_payer(self):
        for key in ("owner_address", "receiver_address", "to_address"):
            for a in (1, 999):
                extra = dict(type="TransferContract", parameter=dict(value={key: f"41{a:040x}"}))
                with self.subTest(key=key, a=a), self.assertRaises(ValueError):
                    select(dict(transactions=self.block["transactions"]+[dict(raw_data=dict(contract=[extra]))]))
        for a in (1, 999):
            tx = self.signed(93)
            tx["raw_data"]["contract"][0]["parameter"]["value"]["data"] = "a9059cbb"+f"{a:064x}{7:064x}"
            with self.assertRaises(ValueError):
                select(dict(transactions=self.block["transactions"]+[tx]))

    def test_reject_substitution(self):
        for field in ("short", "long", "prefix", "bad selector", "first owner", "self", "txID",
                      "memo", "permission", "trx", "token", "tokenID", "multi", "other token"):
            b = deepcopy(self.block)
            tx = b["transactions"][-1]
            raw = tx["raw_data"]
            call = raw["contract"][0]
            val = call["parameter"]["value"]
            data = val["data"]
            if field == "short":
                val["data"] = data[:-2]
            elif field == "long":
                val["data"] += "00"
            elif field == "prefix":
                val["data"] = data[:8] + "01" + data[10:]
            elif field == "bad selector":
                val["data"] = "deadbeef" + data[8:]
            elif field == "first owner":
                val["owner_address"] = f"41{1:040x}"
            elif field == "self":
                val["owner_address"] = f"41{999:040x}"
            elif field == "txID":
                tx["txID"] = "00"*32
            elif field == "memo":
                raw["data"] = "01"
            elif field == "permission":
                call["Permission_id"] = 2
            elif field == "other token":
                val["contract_address"] = "41"+"11"*20
            elif field == "multi":
                raw["contract"].append(call)
            else:
                val[dict(trx="call_value", token="call_token_value", tokenID="token_id")[field]] = 1
            with self.subTest(field=field), self.assertRaises(ValueError):
                select(b)

    def test_limits(self):
        tx = self.block["transactions"][0]
        val = tx["raw_data"]["contract"][0]["parameter"]["value"]
        for delta in (-1, 0, 1):
            for count in (0, 1, 2):
                for size in (64, 65, 66):
                    for qty in (0, 1, 2):
                        tx["raw_data"]["fee_limit"] = 50_000_000 + delta
                        tx["signature"] = ["ff"*size]*count
                        val["data"] = val["data"][:72] + f"{qty:064x}"
                        with self.subTest(delta=delta, count=count, size=size, qty=qty):
                            if not delta and count == 1 and size == 65 and qty:
                                self.assertEqual(select(self.block)[0][0][-1], qty)
                            else:
                                with self.assertRaises(ValueError):
                                    select(self.block)


class OrderedBalances(unittest.TestCase):
    def test_strict_parent_and_running_writes(self):
        a, b, r = ("41" + f"{i:040x}" for i in (7, 8, 9))
        calls = [(2, "aa", a, r, 3), (9, "bb", b, r, 2)]
        out = io.StringIO()
        w = csv.writer(out)
        w.writerow(COLUMNS)
        for h, ts, n in ((98, 99, 1000), (99, 100, 3), (100, 103, 700), (101, 106, 80)):
            w.writerow([h,ts,"block",0,0,"tx","00"*20,a[2:],n])
        data = out.getvalue().encode()
        prev = {a: 0, b: 2, r: 11}
        known, expect = project(calls, prev, 100, 100, data)
        self.assertEqual(known, {a: 3, b: 2, r: 11})
        self.assertEqual(prev, {a: 0, b: 2, r: 11})
        self.assertEqual(expect["aa"]["storageWrites"][CONTRACT],
                         {slot(a, 0): f"{0:064x}", slot(r, 0): f"{14:064x}"})
        self.assertEqual(expect["bb"]["storageWrites"][CONTRACT][slot(r, 0)], f"{16:064x}")
        _, other = project(calls[1:], prev, 100, 100, data)
        self.assertEqual(other["bb"]["storageWrites"][CONTRACT][slot(r, 0)], f"{13:064x}")
        for missing in (a, b, r):
            with self.assertRaises(ValueError):
                project(calls, {k:v for k,v in prev.items() if k != missing}, 100, 100, data)
        for qty in (1, 2, 3):
            entry = dict(prev, **{b: qty})
            if qty == 1:
                with self.assertRaises(ValueError):
                    project(calls, entry, 100, 100, data)
            else:
                _, writes = project(calls, entry, 100, 100, data)
                self.assertEqual(writes["bb"]["storageWrites"][CONTRACT][slot(b, 0)], f"{qty-2:064x}")
        for delta in (-1, 0, 1):
            entry = dict(prev, **{r: (1 << 256) - 5 + delta})
            if delta < 0:
                _, writes = project(calls, entry, 100, 100, data)
                self.assertEqual(writes["bb"]["storageWrites"][CONTRACT][slot(r, 0)], "f"*64)
            else:
                with self.assertRaises(ValueError):
                    project(calls, entry, 100, 100, data)
