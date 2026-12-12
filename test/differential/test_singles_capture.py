"""Independent single-action callers: choose identities without outcome fields."""
from copy import deepcopy
import gzip
import hashlib
import json
import unittest
from unittest.mock import Mock
from urllib.parse import parse_qs, urlsplit

import capture_holder_ledger as ledger
import capture_ordered_transfers as batch
import capture_transfer_funding as funding


class SingleCallers(unittest.TestCase):
    indices = (9, 169, 213, 215, 225, 260, 297, 386, 424, 521, 523, 549)

    @staticmethod
    def signed(i, to, prefix=0):
        data = "a9059cbb" + f"{prefix:024x}{to:040x}{7:064x}"
        op = dict(owner_address=f"41{i:040x}", contract_address=batch.CONTRACT, data=data)
        action = dict(type="TriggerSmartContract", parameter=dict(value=op))
        wire = i.to_bytes(2, "big")
        return dict(raw_data_hex=wire.hex(), txID=hashlib.sha256(wire).hexdigest(),
                    signature=["2a"*65], raw_data=dict(contract=[action], fee_limit=100_000_000))

    def setUp(self):
        txs = [dict(raw_data=dict(contract=[dict(type="TransferContract")])) for _ in range(556)]
        for i in self.indices:
            txs[i] = self.signed(i, 1000+i, 0x41 if i == 215 else 0)
        self.block = dict(transactions=txs)

    def selected(self):
        return batch.select(self.block, group="singles")

    def test_only_signed_inputs(self):
        calls, holders = self.selected()
        self.assertEqual(tuple(r[0] for r in calls), self.indices)
        self.assertEqual(len(holders), 24)
        tx = self.block["transactions"][215]
        for result in ("SUCCESS", "OUT_OF_ENERGY"):
            tx["ret"] = [{"contractRet": result}]
            self.assertEqual(self.selected(), (calls, holders))

    def test_reject_reused_holder_even_outside_group(self):
        for extra in (self.signed(10, 1009), self.signed(10, 9), self.signed(1009, 9000),
                      self.signed(9, 9000),
                      dict(raw_data=dict(contract=[dict(type="TransferContract", parameter=dict(
                          value=dict(owner_address=f"41{9:040x}")))]))):
            self.block["transactions"][10] = extra
            with self.assertRaises(ValueError):
                self.selected()

    def test_invalid_shapes(self):
        txs = self.block["transactions"]
        original = txs[215]
        for case in ("short", "long", "no prefix", "digest", "payment", "token", "memo",
                     "permission", "no cap", "duplicate receiver", "self", "token contract"):
            tx = txs[215] = deepcopy(original)
            raw = tx["raw_data"]
            c = raw["contract"][0]
            op = c["parameter"]["value"]
            if case == "short":
                op["data"] = op["data"][:-2]
            elif case == "long":
                op["data"] += "00"
            elif case == "no prefix":
                op["data"] = op["data"][:30] + "00" + op["data"][32:]
            elif case == "digest":
                tx["txID"] = "00"*32
            elif case == "payment":
                op["call_value"] = 1
            elif case == "token":
                op["call_token_value"] = 1
            elif case == "memo":
                raw["data"] = "01"
            elif case == "permission":
                c["Permission_id"] = 2
            elif case == "no cap":
                raw["fee_limit"] = 0
            elif case == "token contract":
                op["contract_address"] = "41" + "cc"*20
            else:
                to = 215 if case == "self" else 1009
                op["data"] = op["data"][:32] + f"{to:040x}" + op["data"][72:]
            with self.subTest(case=case), self.assertRaises(ValueError):
                self.selected()

    def test_signatures_and_amount(self):
        tx = self.block["transactions"][9]
        op = tx["raw_data"]["contract"][0]["parameter"]["value"]
        for count in (0, 1, 2):
            for size in (64, 65, 66):
                for amount in (0, 1, 2):
                    op["data"] = op["data"][:72] + f"{amount:064x}"
                    tx["signature"] = [f"{n:02x}"*size for n in range(count)]
                    with self.subTest(count=count, size=size, amount=amount):
                        if count == 1 and size == 65 and amount:
                            self.assertEqual(self.selected()[0][0][-1], amount)
                        else:
                            with self.assertRaises(ValueError):
                                self.selected()


class FirstDayPrefix(unittest.TestCase):
    def test_cutoff_is_exclusive_and_inside_day(self):
        day = 1790121600
        first = day * 1000
        last = first + 86_400_000
        for cutoff in (first - 1, first, last + 1):
            with self.assertRaises(ValueError):
                ledger.lifetime_query("holder", day, before_ms=cutoff)
        for cutoff in (first + 1, last - 1, last):
            url = ledger.lifetime_query("holder", day, before_ms=cutoff)
            self.assertEqual(parse_qs(urlsplit(url).query)["max_timestamp"], [str(cutoff-1)])
        self.assertEqual(ledger.lifetime_query("holder", day, before_ms=last),
                         ledger.lifetime_query("holder", day))

    def test_strictly_before_target(self):
        day = 1790121600
        target = day*1000 + 6000
        holder = "TReq22Kb7MsYQrjwjqvjBdmCDEXJZcc4aS"
        sender = "THkACNWEzcmQKotSkEKYvNETEWeavsjWpK"

        def page(*stamps):
            events = [dict(to=holder, value="2", block_timestamp=t, type="Transfer",
                           token_info=dict(address=ledger.TOKEN, decimals=6),
                           transaction_id=f"{t:064x}", **{"from": sender}) for t in stamps]
            return dict(success=True, data=events, meta=dict(page_size=len(events)))

        before = page(target-1000)
        whole = ledger.first_day_rows(page(target-1000, target, target+1000), holder, day)
        manifest = dict(dayStart=day, holders=[dict(address=holder, firstDay=dict(transfers=whole))])
        cache = Mock()
        cache.read.return_value = before
        batch.bind_first_day_prefix(cache, manifest, target)
        prefix = manifest["holders"][0]["beforeTarget"]
        url, = cache.read.call_args.args
        self.assertEqual(prefix["query"], url)
        query = parse_qs(urlsplit(url).query)
        self.assertEqual(query["max_timestamp"], [str(target-1)])
        self.assertEqual(query["min_timestamp"], ["0"])
        self.assertEqual(prefix["transfers"], whole[:1])
        for corrupt in [page(), page(target-2000), page(target-1000, target),
                        page(target-1000, target+1), page(target), page(target+1000),
                        dict(before, meta=dict(page_size=1, fingerprint="more"))]:
            cache.read.return_value = corrupt
            with self.assertRaises(ValueError):
                batch.bind_first_day_prefix(cache, manifest, target)


class GuardInterval(unittest.TestCase):
    def test_closed_prior_boundary(self):
        # Vary the height of the only independent signature. The lower
        # boundary is covered, but the target itself is never a witness.
        target = 12_000
        payer = "41" + "bb"*20
        txid = hashlib.sha256(b"x").hexdigest()
        for age in (251, 250, 249, 1, 0, -1):
            height = target-age
            bid = f"{height:016x}" + "ab"*24
            body = ("height,from,txID,blockID,logIndex\n"
                    f"{height},{payer[2:]},{txid},{bid},0\n").encode()
            path = Mock()
            path.read_bytes.return_value = json.dumps(dict(
                csvSHA256=hashlib.sha256(body).hexdigest(), token=ledger.TOKEN,
                anchors=[{}, {}, dict(blockID="target")])).encode()
            path.with_suffix.return_value.read_bytes.return_value = gzip.compress(body)
            cache = Mock()
            cache.request.side_effect = [
                dict(raw_data_hex="78", txID=txid),
                dict(id=txid, blockNumber=height, blockTimeStamp=123, receipt=dict(result="SUCCESS")),
                dict(blockID=bid, block_header=dict(raw_data=dict(number=height, timestamp=123))),
            ]
            cache.rpc.side_effect = [[{"transactionHash": "0x"+funding.CONTROL_TX}], []]
            block = dict(number=target, blockID="target")
            with self.subTest(age=age):
                if age in (251, 0, -1):
                    with self.assertRaises(ValueError):
                        funding.membership(cache, block, [dict(owner=payer)], path,
                                           preceding=True, guard_from=target-250)
                else:
                    got = funding.membership(cache, block, [dict(owner=payer)], path,
                                             preceding=True, guard_from=target-250)
                    self.assertEqual(got["precedes"][0]["header"]["number"], height)
                    interval = got["ranges"][-1]["filter"]
                    self.assertEqual((interval["fromBlock"], interval["toBlock"]),
                                     (hex(target-250), hex(target)))
