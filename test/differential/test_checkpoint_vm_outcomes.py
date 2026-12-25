"""Offline receipt outcome handoff checks, with isolated synthetic variants."""
from collections import Counter
from copy import deepcopy
from dataclasses import dataclass
import gzip
import hashlib
import json
import re
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

import checkpoint_target as targets
from test_checkpoint_target import sample


def sha129(raw):
    return hashlib.sha256(raw).hexdigest()


@dataclass(frozen=True)
class Handoff129:
    fixture: bytes
    receipts: bytes
    target: bytes

    def pins(self):
        return (sha129(self.fixture), sha129(self.receipts), sha129(self.target))


class VMOutcome129(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory(prefix="outcome129-")
        self.addCleanup(temp.cleanup)
        self.path, _, self.fixture = sample(Path(temp.name).resolve())
        self.archive = self.fixture.with_suffix(".receipts.json.gz")
        self.source = json.loads(self.fixture.read_bytes())
        self.manifest = json.loads(self.path.read_bytes())
        self.rows = json.loads(gzip.decompress(self.archive.read_bytes()))
        txs = self.source["block"]["transactions"]
        self.assertEqual(len(txs), 557)
        self.assertEqual(len(self.rows), len(txs))
        self.assertTrue(all(tx["txID"] == row["id"] == txid for tx, row, txid in
                            zip(txs, self.rows, self.manifest["txIDs"], strict=True)))
        for tx, row in zip(txs, self.rows, strict=True):
            result = row["receipt"].get("result")
            tx["ret"] = [{"contractRet": result or "SUCCESS"}]
            if result and result != "SUCCESS":
                row["result"] = "FAILED"
        self.assertEqual(self.rows[0]["receipt"]["result"], "REVERT")
        self.assertEqual(self.rows[0]["result"], "FAILED")
        self.assertNotIn("result", self.rows[1])
        self.assertNotIn("result", self.rows[209]["receipt"])
        self.assertEqual(txs[209]["ret"][0]["contractRet"], "SUCCESS")
        self.original = self.handoff(self.source, self.rows)
        self.control = self.load(self.original)
        self.require_control(self.control)

    def handoff(self, source, rows):
        http = json.dumps(rows).encode()
        receipt_pin = sha129(http)
        raw = json.dumps(dict(source, receiptArchiveSHA256=receipt_pin)).encode()
        target = json.dumps(dict(self.manifest, fixtureSHA256=sha129(raw),
                                 receiptArchiveSHA256=receipt_pin)).encode()
        return Handoff129(raw, http, target)

    def load(self, handoff):
        self.archive.write_bytes(gzip.compress(handoff.receipts, mtime=0))
        self.fixture.write_bytes(handoff.fixture)
        self.path.write_bytes(handoff.target)
        fixture_pin, receipt_pin, target_pin = handoff.pins()
        doc = json.loads(self.path.read_bytes())
        # Check all outer bindings independently before calling the reader.
        self.assertEqual(sha129(self.path.read_bytes()), target_pin)
        self.assertEqual(sha129(self.fixture.read_bytes()), fixture_pin)
        self.assertEqual(sha129(gzip.decompress(self.archive.read_bytes())), receipt_pin)
        self.assertEqual(doc["fixtureSHA256"], fixture_pin)
        self.assertEqual(doc["receiptArchiveSHA256"], receipt_pin)
        self.assertEqual(json.loads(self.fixture.read_bytes())["receiptArchiveSHA256"], receipt_pin)
        return targets.load_target(self.path, target_pin, self.fixture)

    def require_control(self, loaded):
        self.assertIsInstance(loaded, targets.Target)
        self.assertEqual(loaded.manifest["receiptOracle"], {
            "transactions": 557, "vmResults": 209, "outcomes": {"SUCCESS": 208, "REVERT": 1},
            "checkpointStorage": dict(withWrites=0, empty=209, unknown=0, words=0,
                                      sha256=self.source["checkpointStorageSHA256"]),
        })
        self.assertEqual(len(loaded.energy_checks), 209)
        self.assertFalse(loaded.gaps)

    def restore(self, case):
        again = self.load(self.original)
        self.assertTrue(again == self.control, "valid handoff did not restore in the same process")
        self.require_control(again)
        print(f"synthetic {case}: restored_same_process=True target_sha256={again.pin}", flush=True)

    def rejected(self, case, source, rows, reason, position):
        altered = self.handoff(source, rows)
        original_pins, changed_pins = self.original.pins(), altered.pins()
        self.assertNotEqual(altered.target, self.original.target)
        print(f"synthetic {case}: original fixture={original_pins[0]} receipt={original_pins[1]} target={original_pins[2]}; "
              f"variant fixture={changed_pins[0]} receipt={changed_pins[1]} target={changed_pins[2]}", flush=True)
        want = f"checkpoint VM outcome: {reason} at block 90000001 transaction {position}"
        try:
            with self.assertRaisesRegex(ValueError, "^" + re.escape(want) + "$"):
                try:
                    got = self.load(altered)
                except ValueError as err:
                    print(f"synthetic {case}: target_returned=False exact_diagnostic={str(err) == want} expected_position={position}",
                          flush=True)
                    raise
                self.require_control(got)
                print(f"synthetic {case}: target_returned=True vm=209 outcomes_and_storage_unchanged=True", flush=True)
        finally:
            self.restore(case)

    def test_swapped_contract_ret(self):
        source = deepcopy(self.source)
        txs = source["block"]["transactions"]
        txs[0]["ret"], txs[1]["ret"] = txs[1]["ret"], txs[0]["ret"]
        self.assertEqual((txs[0]["ret"][0]["contractRet"], txs[1]["ret"][0]["contractRet"]), ("SUCCESS", "REVERT"))
        undo = deepcopy(source)
        # Undoing only the ret swap must reproduce the original fixture.
        before_txs = undo["block"]["transactions"]
        before_txs[0]["ret"], before_txs[1]["ret"] = before_txs[1]["ret"], before_txs[0]["ret"]
        self.assertTrue(undo == self.source)
        self.rejected("swapped-contract-ret", source, self.rows, "contractRet disagrees with receipt.result", 0)

    def test_failure_marked_success(self):
        rows = deepcopy(self.rows)
        rows[0]["result"] = "SUCESS"
        undo = deepcopy(rows)
        undo[0]["result"] = "FAILED"
        self.assertTrue(undo == self.rows)
        self.rejected("failure-marked-success", self.source, rows, "TransactionInfo.result contradicts receipt.result", 0)

    def test_success_overall_spellings_and_separate_ret_code(self):
        for case, changes in [
            ("omitted", {}),
            ("explicit-empty", {"result": ""}),
            ("protocol-spelling", {"result": "SUCESS"}),
        ]:
            with self.subTest(case=case):
                source, rows = deepcopy(self.source), deepcopy(self.rows)
                rows[1].update(changes)
                source["block"]["transactions"][1]["ret"][0]["ret"] = "FAILED"
                try:
                    got = self.load(self.handoff(source, rows))
                    self.require_control(got)
                    print(f"synthetic {case}: target_returned=True; separate ret code is not contractRet", flush=True)
                finally:
                    self.restore(case)

    def test_contradictory_overall_status(self):
        for case, position, status in [
            ("success-marked-failed", 1, "FAILED"),
            ("success-not-protocol-spelling", 1, "SUCCESS"),
            ("failure-missing-overall", 0, None),
            ("failure-empty-overall", 0, ""),
        ]:
            with self.subTest(case=case):
                rows = deepcopy(self.rows)
                if status is None:
                    del rows[position]["result"]
                else:
                    rows[position]["result"] = status
                self.rejected(case, self.source, rows, "TransactionInfo.result contradicts receipt.result", position)

    def test_overall_and_inner_wrong_types(self):
        for layer in ("overall", "inner"):
            for case, value in [("null", None), ("bool", False), ("number", 0), ("array", [])]:
                with self.subTest(layer=layer, case=case):
                    rows = deepcopy(self.rows)
                    place, field = ((rows[1], "TransactionInfo.result") if layer == "overall" else
                                    (rows[1]["receipt"], "receipt.result"))
                    place["result"] = value
                    self.rejected(f"{layer}-{case}", self.source, rows, f"invalid {field}", 1)

    def test_required_ret_shape_and_type(self):
        for case, value, reason in [
            ("missing-ret", None, "expected one block ret object"),
            ("ret-not-array", {"contractRet": "REVERT"}, "expected one block ret object"),
            ("empty-ret", [], "expected one block ret object"),
            ("extra-ret", [{"contractRet": "REVERT"}, {"contractRet": "SUCCESS"}], "expected one block ret object"),
            ("nonobject-ret", ["REVERT"], "expected one block ret object"),
            ("contract-ret-missing", [{"ret": "REVERT"}], "invalid contractRet"),
            ("contract-ret-not-string", [{"contractRet": False}], "invalid contractRet"),
        ]:
            with self.subTest(case=case):
                source = deepcopy(self.source)
                tx = source["block"]["transactions"][0]
                if value is None:
                    del tx["ret"]
                else:
                    tx["ret"] = value
                self.rejected(case, source, self.rows, reason, 0)

    def test_default_is_not_a_vm_result(self):
        source, rows = deepcopy(self.source), deepcopy(self.rows)
        rows[0]["receipt"]["result"] = "DEFAULT"
        source["block"]["transactions"][0]["ret"][0]["contractRet"] = "DEFAULT"
        self.rejected("aligned-default", source, rows, "DEFAULT receipt.result", 0)

    def test_first_bad_position_wins(self):
        source, rows = deepcopy(self.source), deepcopy(self.rows)
        rows[0]["result"] = "SUCESS"
        source["block"]["transactions"][1]["ret"] = []
        self.rejected("first-of-two-bad-positions", source, rows, "TransactionInfo.result contradicts receipt.result", 0)


class HistoricalVMOutcome129(unittest.TestCase):
    def test_pinned_archive_three_layers(self):
        source = json.loads(targets.FIXTURE.read_bytes())
        with gzip.open(targets.FIXTURE.with_suffix(".receipts.json.gz"), "rb") as stream:
            rows = json.load(stream)
        loaded = targets.load_target()
        txs = source["block"]["transactions"]
        self.assertEqual(len(rows), 556)
        self.assertEqual(len(txs), len(rows))
        native, failed = 0, []
        counts = Counter()
        for i, (tx, row, txid) in enumerate(zip(txs, rows, loaded.manifest["txIDs"], strict=True)):
            self.assertTrue(tx["txID"] == row["id"] == txid, f"mismatched position {i}")
            self.assertEqual(len(tx["ret"]), 1)
            r = row["receipt"].get("result")
            if r is None:
                native += 1
                self.assertEqual(tx["ret"][0]["contractRet"], "SUCCESS")
                continue
            self.assertEqual(r, tx["ret"][0]["contractRet"], f"mismatched VM at position {i}")
            counts[r] += 1
            if r == "OUT_OF_ENERGY":
                self.assertEqual(row["result"], "FAILED")
                failed.append(i)
            else:
                self.assertNotIn("result", row)
        self.assertEqual(native, 348)
        self.assertEqual(counts, Counter(SUCCESS=201, OUT_OF_ENERGY=7))
        self.assertEqual(failed, [105, 125, 170, 299, 352, 447, 530])
        self.assertEqual(len(loaded.energy_checks), 201)
        self.assertEqual(Counter(gap.split(":")[-1] for gap in loaded.gaps),
                         Counter(storage=74, energy=7, energyPenaltyTotal=7))
        self.assertEqual(
            loaded.manifest["receiptOracle"]["checkpointStorage"],
            dict(withWrites=133, empty=1, unknown=74, words=265,
                 sha256="f3f737a6aeaac241e39435b78298699ec4b02f76e34e2833186fe664aeb74058"),
        )
        print(f"archive #86495208: 556 rows, 348 native, 201 SUCCESS, 7 OUT_OF_ENERGY at {failed}; "
              "201 energy measurements and 88 unverified fields", flush=True)
