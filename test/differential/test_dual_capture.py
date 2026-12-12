"""Selection uses only signed inputs, with outcome and event data held back."""
from copy import deepcopy
import hashlib
import unittest

import capture_ordered_transfers as batch


class DualTransferSelection(unittest.TestCase):
    @staticmethod
    def block():
        txs = [dict(raw_data=dict(contract=[dict(type="TransferContract")])) for _ in range(556)]
        for i in (55, 114, 156, 232, 400, 499, 555):
            data = "a9059cbb" + f"{i:064x}" + f"{77:064x}"
            op = dict(data=data, owner_address="41"+"ef"*20, contract_address=batch.CONTRACT)
            c = dict(type="TriggerSmartContract", parameter=dict(value=op))
            wire = f"{i:04x}"
            txs[i] = dict(raw_data_hex=wire, raw_data=dict(contract=[c], fee_limit=150000000),
                          txID=hashlib.sha256(bytes.fromhex(wire)).hexdigest(),
                          signature=["01"*65, "02"*65])
        return dict(transactions=txs)

    def test_no_ret_or_receipt_needed(self):
        block = self.block()
        calls, holders = batch.select(block, group="dual")
        self.assertEqual([c[0] for c in calls], [55, 114, 156, 232, 400, 499, 555])
        self.assertEqual(len(holders), 8)
        block["transactions"][55]["ret"] = [{"contractRet": "OUT_OF_ENERGY"}]
        self.assertEqual(batch.select(block, group="dual"), (calls, holders))

    def test_only_original_signature_shape(self):
        b = self.block()
        for n in (0, 1, 2, 3):
            for size in (64, 65, 66):
                with self.subTest(n=n, size=size):
                    s = [f"{j:02x}"*size for j in range(n)]
                    b["transactions"][114]["signature"] = s
                    if n == 2 and size == 65:
                        self.assertEqual(len(batch.select(b, group="dual")[0]), 7)
                    else:
                        with self.assertRaises(ValueError):
                            batch.select(b, group="dual")

    def test_no_partial_or_substituted_sequence(self):
        for case in ("missing", "extra", "duplicate", "recipient", "zero", "value", "memo", "permission", "digest"):
            b = self.block()
            tx = b["transactions"][499]
            c = tx["raw_data"]["contract"][0]
            op = c["parameter"]["value"]
            if case == "missing":
                b["transactions"][499] = b["transactions"][0]
            elif case == "extra":
                b["transactions"][498] = deepcopy(tx)
            elif case == "duplicate":
                tx["signature"][1] = tx["signature"][0]
            elif case == "recipient":
                op["data"] = "a9059cbb" + f"{55:064x}" + f"{77:064x}"
            elif case == "zero":
                op["data"] = op["data"][:-64] + "00"*32
            elif case == "value":
                op["call_value"] = 1
            elif case == "memo":
                tx["raw_data"]["data"] = "ff"
            elif case == "permission":
                c["Permission_id"] = 2
            else:
                tx["txID"] = "00"*32
            with self.subTest(case=case), self.assertRaises(ValueError):
                batch.select(b, group="dual")
