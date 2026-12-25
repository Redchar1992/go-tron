"""Offline receipt billing checks with pinned history and isolated shape fixtures."""
from collections import Counter
from copy import deepcopy
import gzip
import json
from pathlib import Path
import re
from tempfile import TemporaryDirectory
import unittest

import checkpoint_target as targets
from test_checkpoint_target import sample
from test_checkpoint_vm_outcomes import Handoff129, sha129


INT64_MAX130 = (1 << 63) - 1
FIELDS130 = (
    "fee", "net_usage", "net_fee", "energy_fee", "energy_usage",
    "origin_energy_usage", "energy_usage_total", "energy_penalty_total",
)


class CheckpointBilling130(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory(prefix="billing130-")
        self.addCleanup(temp.cleanup)
        self.path, _, self.fixture = sample(Path(temp.name).resolve())
        self.archive = self.fixture.with_suffix(".receipts.json.gz")
        self.source = json.loads(self.fixture.read_bytes())
        self.manifest = json.loads(self.path.read_bytes())
        self.rows = json.loads(gzip.decompress(self.archive.read_bytes()))
        txs = self.source["block"]["transactions"]
        self.assertEqual(len(self.rows), 557)
        self.assertEqual(len(txs), len(self.rows))
        for i, (row, tx, ident) in enumerate(zip(self.rows, txs, self.manifest["txIDs"], strict=True)):
            self.assertTrue(row["id"] == tx["txID"] == ident == sha129(bytes.fromhex(tx["rawDataHex"])),
                            f"fixture identity mismatch at transaction {i}")
            result = row["receipt"].get("result")
            self.assertEqual(tx["ret"], [{"contractRet": result or "SUCCESS"}])
            self.assertEqual(row.get("result"), "FAILED" if i == 0 else None)
        self.assertEqual(Counter(row["receipt"].get("result") for row in self.rows),
                         Counter({None: 348, "SUCCESS": 208, "REVERT": 1}))
        self.assertNotIn("result", self.rows[209]["receipt"])
        self.assertNotIn("fee", self.rows[209])
        self.assertEqual(self.rows[0]["receipt"]["energy_usage_total"], 0)
        self.assertEqual(self.rows[0]["receipt"]["energy_penalty_total"], 0)
        self.assertEqual(self.rows[0]["receipt"]["result"], "REVERT")
        self.original = self.handoff(self.rows)
        self.control = self.load(self.original)
        self.require_oracle(self.control)
        self.assertEqual((len(self.control.energy_checks), self.control.gaps), (209, []))

    def handoff(self, rows):
        receipts = json.dumps(rows).encode()
        digest = sha129(receipts)
        fixture = json.dumps(dict(self.source, receiptArchiveSHA256=digest)).encode()
        target = json.dumps(dict(self.manifest, receiptArchiveSHA256=digest, fixtureSHA256=sha129(fixture))).encode()
        return Handoff129(fixture, receipts, target)

    def load(self, handoff):
        self.fixture.write_bytes(handoff.fixture)
        self.archive.write_bytes(gzip.compress(handoff.receipts, mtime=0))
        self.path.write_bytes(handoff.target)
        fixture_pin, receipt_pin, target_pin = handoff.pins()
        source = json.loads(self.fixture.read_bytes())
        manifest = json.loads(self.path.read_bytes())
        self.assertEqual(sha129(self.fixture.read_bytes()), fixture_pin)
        self.assertEqual(sha129(gzip.decompress(self.archive.read_bytes())), receipt_pin)
        self.assertEqual(sha129(self.path.read_bytes()), target_pin)
        self.assertEqual(source.pop("receiptArchiveSHA256"), receipt_pin)
        self.assertTrue(source == {k: v for k, v in self.source.items() if k != "receiptArchiveSHA256"},
                        "block, transaction order, or storage supplement changed")
        self.assertEqual(manifest.pop("receiptArchiveSHA256"), receipt_pin)
        self.assertEqual(manifest.pop("fixtureSHA256"), fixture_pin)
        self.assertTrue(manifest == {k: v for k, v in self.manifest.items()
                                     if k not in {"receiptArchiveSHA256", "fixtureSHA256"}},
                        "target identity, VM denominator or storage commitment changed")
        return targets.load_target(self.path, target_pin, self.fixture)

    def require_oracle(self, loaded):
        self.assertIsInstance(loaded, targets.Target)
        self.assertEqual(loaded.manifest["receiptOracle"], {
            "transactions": 557, "vmResults": 209, "outcomes": {"REVERT": 1, "SUCCESS": 208},
            "checkpointStorage": dict(withWrites=0, empty=209, unknown=0, words=0,
                                      sha256=self.source["checkpointStorageSHA256"]),
        })

    def restore(self, case):
        again = self.load(self.original)
        self.assertTrue(again == self.control, "original handoff did not restore in this process")
        print(f"synthetic {case}: restored_same_process=True target_sha256={again.pin}", flush=True)

    def rejected(self, case, rows, reason, position, *, layer="checkpoint billing"):
        altered = self.handoff(rows)
        before, changed = self.original.pins(), altered.pins()
        self.assertNotEqual(before, changed)
        # Preserve the original txID/result order and storage bindings in
        # both baseline cases and all variants except the deliberate outcome test.
        self.assertTrue(all(a["id"] == b["id"] and a["receipt"].get("result") == b["receipt"].get("result")
                            for a, b in zip(self.rows, rows, strict=True)))
        print(f"synthetic {case}: original fixture={before[0]} receipt={before[1]} target={before[2]}; "
              f"variant fixture={changed[0]} receipt={changed[1]} target={changed[2]}", flush=True)
        expected = f"{layer}: {reason} at block 90000001 transaction {position}"
        try:
            with self.assertRaisesRegex(ValueError, "^" + re.escape(expected) + "$"):
                try:
                    got = self.load(altered)
                except ValueError as err:
                    print(f"synthetic {case}: target_returned=False exact_diagnostic={str(err) == expected} position={position} "
                          f"expected_reason={reason}", flush=True)
                    raise
                self.require_oracle(got)
                print(f"synthetic {case}: target_returned=True vm=209 outcomes_and_storage_unchanged=True "
                      f"energy_checks={len(got.energy_checks)} gaps={len(got.gaps)}", flush=True)
        finally:
            self.restore(case)

    def test_native_negative_fee(self):
        rows = deepcopy(self.rows)
        rows[209]["fee"] = -1
        undo = deepcopy(rows)
        del undo[209]["fee"]
        self.assertTrue(undo == self.rows)
        self.rejected("native-negative-fee", rows, "fee outside nonnegative int64 range", 209)

    def test_penalty_without_total(self):
        rows = deepcopy(self.rows)
        del rows[0]["receipt"]["energy_usage_total"]
        self.assertEqual(rows[0]["receipt"]["energy_penalty_total"], 0)
        undo = deepcopy(rows)
        undo[0]["receipt"]["energy_usage_total"] = 0
        self.assertTrue(undo == self.rows)
        self.rejected("penalty-without-total", rows, "energy_penalty_total requires energy_usage_total", 0)

    def test_every_billing_field_is_checked(self):
        # Mix native, successful VM and failed VM rows; each trial changes
        # only one of the eight recognized fields.
        for field, pos in zip(FIELDS130, (209, 0, 209, 1, 0, 209, 1, 0), strict=True):
            with self.subTest(field=field, position=pos):
                rows = deepcopy(self.rows)
                namespace = rows[pos] if field == "fee" else rows[pos]["receipt"]
                namespace[field] = -1
                self.rejected("negative-" + field, rows, f"{field} outside nonnegative int64 range", pos)

    def test_only_strict_json_integers_are_bills(self):
        for label, pos, field, value in [
            ("native-null", 209, "fee", None),
            ("native-bool", 209, "net_fee", True),
            ("success-null-total", 1, "energy_usage_total", None),
            ("success-integral-float", 1, "energy_usage", 1.0),
            ("failure-bool-penalty", 0, "energy_penalty_total", False),
            ("failure-numeric-string", 0, "energy_fee", "1"),
        ]:
            with self.subTest(label=label):
                rows = deepcopy(self.rows)
                namespace = rows[pos] if field == "fee" else rows[pos]["receipt"]
                namespace[field] = value
                self.rejected(label, rows, f"{field} must be a JSON integer", pos)

    def test_signed_int64_limits(self):
        for label, value in [("positive-overflow", INT64_MAX130 + 1), ("negative-limit", -(1 << 63))]:
            with self.subTest(label=label):
                rows = deepcopy(self.rows)
                rows[209]["receipt"]["origin_energy_usage"] = value
                self.rejected(label, rows, "origin_energy_usage outside nonnegative int64 range", 209)
        rows = deepcopy(self.rows)
        rows[209]["fee"] = INT64_MAX130
        rows[0]["receipt"]["energy_usage_total"] = INT64_MAX130
        rows[0]["receipt"]["energy_penalty_total"] = INT64_MAX130
        try:
            loaded = self.load(self.handoff(rows))
            self.require_oracle(loaded)
            self.assertEqual(loaded.energy_checks[0]["receiptTotal"], INT64_MAX130)
            self.assertEqual(loaded.energy_checks[0]["receiptPenalty"], INT64_MAX130)
            self.assertFalse(loaded.gaps)
            print("synthetic max-int64: target_returned=True; max total and penalty retained", flush=True)
        finally:
            self.restore("max-int64")

    def test_penalty_cannot_exceed_total(self):
        rows = deepcopy(self.rows)
        rows[0]["receipt"]["energy_penalty_total"] = 1
        self.rejected("penalty-over-total", rows, "energy_penalty_total exceeds energy_usage_total", 0)

    def test_absent_and_measured_zero_are_distinct(self):
        ident = self.rows[0]["id"]
        for label, to_remove, gap_names in [
            ("both-absent", ("energy_usage_total", "energy_penalty_total"), ("energy", "energyPenaltyTotal")),
            ("only-total", ("energy_penalty_total",), ("energyPenaltyTotal",)),
            ("observed-zero", (), ()),
        ]:
            with self.subTest(label=label):
                rows = deepcopy(self.rows)
                for name in to_remove:
                    del rows[0]["receipt"][name]
                try:
                    loaded = self.load(self.handoff(rows))
                    self.require_oracle(loaded)
                    self.assertTrue(loaded.gaps == [ident + ":" + name for name in gap_names],
                                    "gap names or order changed")
                    measured = [m for m in loaded.energy_checks if m["txID"] == ident]
                    if gap_names:
                        self.assertFalse(measured, "absence must never project a measured zero")
                        self.assertEqual(len(loaded.energy_checks), 208)
                    else:
                        self.assertEqual(len(measured), 1)
                        self.assertEqual((measured[0]["receiptTotal"], measured[0]["receiptPenalty"]), (0, 0))
                        self.assertEqual(len(loaded.energy_checks), 209)
                    print(f"synthetic {label}: measurement_present={bool(measured)} gap_names={gap_names}", flush=True)
                finally:
                    self.restore(label)

    def test_first_bad_row_and_field_and_prior_outcome(self):
        rows = deepcopy(self.rows)
        rows[1]["receipt"]["energy_fee"] = -1
        rows[209]["fee"] = None
        self.rejected("first-row", rows, "energy_fee outside nonnegative int64 range", 1)

        rows = deepcopy(self.rows)
        rows[0]["receipt"]["net_usage"] = -1
        rows[0]["fee"] = False
        self.rejected("first-field", rows, "fee must be a JSON integer", 0)

        rows = deepcopy(self.rows)
        rows[0]["fee"] = -1
        rows[0]["result"] = "SUCESS"
        self.rejected("prior-outcome", rows, "TransactionInfo.result contradicts receipt.result", 0,
                      layer="checkpoint VM outcome")

    def test_unmodelled_fields_are_not_bills(self):
        rows = deepcopy(self.rows)
        rows[209]["future_fee_other"] = -1
        rows[0]["receipt"]["future_resource_other"] = None
        try:
            loaded = self.load(self.handoff(rows))
            self.require_oracle(loaded)
            self.assertFalse(loaded.gaps)
            self.assertEqual(len(loaded.energy_checks), 209)
        finally:
            self.restore("unmodelled-fields")


class HistoricalBilling130(unittest.TestCase):
    def test_archived_field_presence_and_gaps(self):
        source = json.loads(targets.FIXTURE.read_bytes())
        with gzip.open(targets.FIXTURE.with_suffix(".receipts.json.gz"), "rb") as stream:
            rows = json.load(stream)
        loaded = targets.load_target()
        self.assertEqual(len(rows), 556)
        self.assertTrue(all(row["id"] == tx["txID"] == ident
                            for row, tx, ident in zip(rows, source["block"]["transactions"],
                                                      loaded.manifest["txIDs"], strict=True)))
        statistics = {}
        for field in FIELDS130:
            values = [namespace[field] for row in rows
                      for namespace in [row if field == "fee" else row["receipt"]] if field in namespace]
            self.assertTrue(all(type(n) is int and 0 <= n <= INT64_MAX130 for n in values))
            statistics[field] = (len(values), len(rows)-len(values), min(values), max(values), sum(values))
        self.assertEqual(statistics, {
            "fee": (72, 484, 260000, 13373500, 107149400),
            "net_usage": (494, 62, 257, 701, 148076),
            "net_fee": (62, 494, 100000, 603000, 20092000),
            "energy_fee": (10, 546, 900, 13028500, 71057400),
            "energy_usage": (192, 364, 64284, 154896, 15221441),
            "origin_energy_usage": (1, 555, 1, 1, 1),
            "energy_usage_total": (201, 355, 64285, 154896, 15932016),
            "energy_penalty_total": (201, 355, 49635, 102397, 12258774),
        })
        self.assertEqual(loaded.manifest["receiptOracle"]["vmResults"], 208)
        absent = [i for i, row in enumerate(rows) if row["receipt"].get("result") and
                  "energy_usage_total" not in row["receipt"] and "energy_penalty_total" not in row["receipt"]]
        self.assertEqual(absent, [105, 125, 170, 299, 352, 447, 530])
        self.assertEqual(len(loaded.energy_checks), 201)
        self.assertEqual(Counter(g.split(":")[-1] for g in loaded.gaps),
                         Counter(storage=74, energy=7, energyPenaltyTotal=7))
        print(f"archive #86495208: 556/208, eight pinned field distributions, 201 measured energy checks, "
              f"both energy operands absent at {absent}; 88 gaps remain", flush=True)
