"""Energy history boundaries are block and slot boundaries, not wall-clock lookbacks."""
import unittest
from copy import deepcopy

from capture_sweep_activity import check_page, check_activity, check_charges, encode_headers, interval


def block(n):
    return dict(number=n, hash=f"{n:064x}", parentHash=f"{n-1:064x}",
                timestamp=3_000*n, txTrieRoot="80"*32, version=37, witnessAddress="41"+"ab"*20)


def transaction(n, seq):
    return dict(blockNumber=n, block_timestamp=n*3000, txID=f"{seq:064x}")


class HistoricalWindow(unittest.TestCase):
    def test_time_and_count(self):
        for d in (-1, 0, 1):
            # N-28,800 through N-1 inclusive. A production gap lengthens elapsed time.
            if d == 0:
                self.assertEqual(interval(30000, 28800+d), (1200, 29999))
            else:
                with self.assertRaises(ValueError):
                    interval(30000, 28800+d)

    def test_address_boundary_precedes_first_covered_block(self):
        # Even when an index has further pages, the first older row must
        # be BEFORE the covered interval, not exactly at its first block.
        for end in (99, 100, 101):
            for more in (False, True):
                data = [transaction(400-j, j+1) for j in range(199)]
                data.append(transaction(end, 201))
                m = dict(page_size=len(data))
                if more:
                    m.update(links=dict(next="cursor"), fingerprint="token")
                test = dict(success=True, data=data, meta=m)
                if end == 99:
                    rows, boundary, tail = check_page(test, 100, 402)
                    self.assertEqual(tail, more)
                    self.assertEqual((len(rows), boundary["blockNumber"]), (199, 99))
                else:
                    with self.assertRaises(ValueError):
                        check_page(test, 100, 402)

    def test_reject_partial_or_substituted_page(self):
        good = dict(data=[transaction(n,n) for n in range(298,99,-1)],success=True,meta=dict(page_size=199))
        rows, boundary, more = check_page(good,101,300)
        self.assertEqual((len(rows),boundary["blockNumber"],more),(198,100,False))
        for kind in ("order","duplicate","target","short","flag","cursor","overflow","missing"):
            test = deepcopy(good)
            if kind == "order":
                test["data"][0],test["data"][1]=test["data"][1],test["data"][0]
            elif kind == "duplicate":
                test["data"][1]["txID"]=test["data"][0]["txID"]
            elif kind == "target":
                test["data"][0]=transaction(300,300)
            elif kind == "short":
                test["meta"]["page_size"]-=1
            elif kind == "flag":
                test["success"]=False
            elif kind == "cursor":
                test["meta"]["fingerprint"]="x"
            elif kind == "overflow":
                test["data"].extend([transaction(99,99),transaction(98,98)])
                test["meta"]=dict(page_size=201,links=dict(next="c"),fingerprint="c")
            else:
                del test["meta"]["page_size"]
            with self.subTest(kind=kind), self.assertRaises(ValueError):
                check_page(test,101,300)

    def test_empty_results_require_contiguous_headers(self):
        source=[dict(header=block(n)) for n in range(19,22)]
        expected={i:block(i) for i in range(19,22)}
        self.assertEqual(check_activity(source,19,21,expected),[])
        for field in ("hash","parentHash","timestamp","number","internal","missing","extra"):
            test=deepcopy(source)
            if field=="internal":
                test[1]["internalTransactions"]=[dict(hash="a"*64)]
            elif field=="missing":
                test.pop()
            elif field=="extra":
                test.append(dict(header=block(22)))
            else:
                test[1]["header"][field]=block(19)[field]
            with self.subTest(field=field), self.assertRaises(ValueError):
                check_activity(test,19,21,expected)


    def test_independent_stake_rows_match_every_position(self):
        chain = {h:block(h) for h in (20,21,22)}
        tx = dict(transactionIndex=3,hash="ab"*32,type="TriggerSmartContract",
                  energyUsage="19",energyUsageTotal="19",energyFee=None)
        hits = [dict(height=21,position=3,txID=tx["hash"])]
        rows = [dict(header=h) for h in chain.values()]
        rows[1]["transactions"] = [tx]
        for case in ("ok","fee","total","empty","duplicate","hash","misplaced","missing","wrong type"):
            part = deepcopy(rows)
            calls = deepcopy(hits)
            t = part[1]["transactions"][0]
            if case == "fee":
                t["energyFee"] = "1"
            elif case == "total":
                t["energyUsageTotal"] = "18"
            elif case == "empty":
                t["energyUsage"] = t["energyUsageTotal"] = "0"
            elif case == "duplicate":
                part[1]["transactions"].append(t)
            elif case == "hash":
                part[1]["header"]["hash"] = "de"*32
            elif case == "misplaced":
                t["transactionIndex"] -= 1
            elif case == "missing":
                del part[1]["transactions"]
            elif case == "wrong type":
                t["type"] = "CreateSmartContract"
            with self.subTest(case=case):
                if case == "ok":
                    check_charges(part,20,22,chain,calls)
                    self.assertEqual(calls[0]["stake"],19)
                else:
                    with self.assertRaises(ValueError):
                        check_charges(part,20,22,chain,calls)

    def test_compact_header_body(self):
        for n in (31,32,33):
            h=block(100)
            h["txTrieRoot"]="ab"*n
            if n==32:
                self.assertEqual(encode_headers([h]),(300000).to_bytes(8,"big")+b"%"+bytes.fromhex(h["witnessAddress"]+h["txTrieRoot"]))
            else:
                with self.assertRaises(ValueError):
                    encode_headers([h])
