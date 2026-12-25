"""Offline checks of the price-independent lower bound in the handoff reader."""
from collections import Counter
from copy import deepcopy
import gzip
import json
from pathlib import Path
import re
from tempfile import TemporaryDirectory
import unittest

import checkpoint_target as targets
from test_checkpoint_storage_commitment import ascii_storage_bytes, storage_counts
from test_checkpoint_target import sample
from test_checkpoint_vm_outcomes import Handoff129, sha129

MAX_INT64 = (1 << 63) - 1
HEIGHT = 90000001


def floor_error(position):
    return f"checkpoint energy lower bound: known usage exceeds energy_usage_total at block {HEIGHT} transaction {position}"


class EnergyFloor134(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory(prefix="energy-floor134-")
        self.addCleanup(temp.cleanup)
        self.path, _, self.fixture = sample(Path(temp.name).resolve())
        self.archive = self.fixture.with_suffix(".receipts.json.gz")
        self.source = json.loads(self.fixture.read_bytes())
        self.manifest = json.loads(self.path.read_bytes())
        self.rows = json.loads(gzip.decompress(self.archive.read_bytes()))
        self.ids = self.manifest["txIDs"]
        txs = self.source["block"]["transactions"]
        self.assertEqual(len(self.rows), 557)
        self.assertTrue(all(row["id"] == tx["txID"] == tid == sha129(bytes.fromhex(tx["rawDataHex"]))
                            for row, tx, tid in zip(self.rows, txs, self.ids, strict=True)))
        self.assertTrue(all(tx["ret"] == [{"contractRet": row["receipt"].get("result", "SUCCESS")}]
                            for row, tx in zip(self.rows, txs, strict=True)))
        self.assertEqual(Counter(row["receipt"].get("result") for row in self.rows),
                         Counter({None: 348, "SUCCESS": 208, "REVERT": 1}))
        self.assertEqual(self.manifest["receiptOracle"]["checkpointStorage"],
                         self.storage(self.source))

    def storage(self, source):
        supplements = source["receipts"]
        vm_ids = self.ids[:209]  # The independently defined cohort in sample().
        return dict(storage_counts(vm_ids, supplements),
                    sha256=sha129(ascii_storage_bytes(vm_ids, supplements)))

    def bind(self, rows, *, source=None, manifest=None):
        if source is None:
            source = self.source
        if manifest is None:
            manifest = self.manifest
        raw = json.dumps(rows).encode()
        receipt_pin = sha129(raw)
        fixture = json.dumps(dict(source, receiptArchiveSHA256=receipt_pin)).encode()
        target = json.dumps(dict(manifest, receiptArchiveSHA256=receipt_pin,
                                 fixtureSHA256=sha129(fixture))).encode()
        return Handoff129(fixture, raw, target)

    def on_disk(self):
        return self.fixture.read_bytes(), self.archive.read_bytes(), self.path.read_bytes()

    def load(self, wire):
        self.fixture.write_bytes(wire.fixture)
        self.archive.write_bytes(gzip.compress(wire.receipts, mtime=0))
        self.path.write_bytes(wire.target)
        fixture, archive, target = self.on_disk()
        raw = gzip.decompress(archive)
        self.assertTrue((fixture, raw, target) == (wire.fixture, wire.receipts, wire.target))
        f, m = json.loads(fixture), json.loads(target)
        pins = sha129(fixture), sha129(raw), sha129(target)
        self.assertEqual(pins, wire.pins())
        self.assertEqual(f["receiptArchiveSHA256"], pins[1])
        self.assertEqual(m["receiptArchiveSHA256"], pins[1])
        self.assertEqual(m["fixtureSHA256"], pins[0])
        return targets.load_target(self.path, pins[2], self.fixture)

    def witness(self, got, wire):
        self.assertIsInstance(got, targets.Target)
        self.assertEqual(got.pin, wire.pins()[2])
        self.assertTrue(got.raw == wire.target)
        self.assertEqual(got.manifest["receiptOracle"], self.manifest["receiptOracle"])
        gaps, measured = [], []
        supplements = self.source["receipts"]
        for row in json.loads(wire.receipts):
            receipt = row["receipt"]
            if not receipt.get("result"):
                continue
            ident = row["id"]
            if supplements.get(ident, {}).get("storageWrites") is None:
                gaps.append(ident + ":storage")
            if "energy_usage_total" not in receipt:
                gaps.append(ident + ":energy")
            if "energy_penalty_total" not in receipt:
                gaps.append(ident + ":energyPenaltyTotal")
            if "energy_usage_total" in receipt and "energy_penalty_total" in receipt:
                total, penalty = receipt["energy_usage_total"], receipt["energy_penalty_total"]
                measured.append(dict(txID=ident, receiptTotal=total, vmTotal=total,
                                     receiptPenalty=penalty, vmPenalty=penalty))
        self.assertTrue(got.gaps == gaps, "gap presence or order changed")
        self.assertTrue(got.energy_checks == measured, "measurement presence, value or order changed")

    def fail_then_restore(self, label, clean, bad, want):
        original = self.load(clean)
        self.witness(original, clean)
        original_files = self.on_disk()
        a, b = clean.pins(), bad.pins()
        self.assertNotEqual(a, b)
        print(f"G134 {label}: control_target_returned=True original fixture={a[0]} receipt={a[1]} target={a[2]}; "
              f"variant fixture={b[0]} receipt={b[1]} target={b[2]}", flush=True)
        try:
            with self.assertRaisesRegex(ValueError, "^" + re.escape(want) + "$"):
                try:
                    got = self.load(bad)
                except ValueError as exc:
                    print(f"G134 {label}: target_returned=False exact_diagnostic={str(exc) == want} expected={want}",
                          flush=True)
                    raise
                self.witness(got, bad)
                print(f"G134 {label}: target_returned=True outer_pins_verified=True "
                      "outcomes_and_storage_unchanged=True vm=209", flush=True)
        finally:
            self.assertTrue(self.load(clean) == original and self.on_disk() == original_files,
                            "recovered Target and all three stored inputs must be byte-identical")
            print(f"G134 {label}: restored_same_process=True restored_byte_identical=True target={a[2]}", flush=True)

    def single_field(self, label, pos, fields, key, changed):
        rows = deepcopy(self.rows)
        before = rows[pos]["receipt"]
        self.assertEqual(before["result"], "SUCCESS")
        before.clear()
        before.update(fields, result="SUCCESS")
        bad = deepcopy(rows)
        after = bad[pos]["receipt"]
        after[key] = changed
        undo = deepcopy(bad)
        undo[pos]["receipt"][key] = before[key]
        self.assertTrue(undo == rows, "a field other than the selected energy component changed")
        fields = ("energy_usage", "origin_energy_usage")
        before_bound = sum(before[k] for k in fields if k in before)
        after_bound = sum(after[k] for k in fields if k in after)
        total = before["energy_usage_total"]
        self.assertLessEqual(before_bound, total)
        self.assertEqual(after_bound, total + 1)
        clean, variant = self.bind(rows), self.bind(bad)
        for doc in ("fixture", "target"):
            left, right = [json.loads(getattr(x, doc)) for x in (clean, variant)]
            for obj in (left, right):
                del obj["receiptArchiveSHA256"]
                if doc == "target":
                    del obj["fixtureSHA256"]
            self.assertTrue(left == right, "outside receipt binding changed")
        print(f"G134 {label}: position={pos} sole_field={key} original_known={before_bound} "
              f"variant_known={after_bound} explicit_total={total}", flush=True)
        self.fail_then_restore(label, clean, variant, floor_error(pos))

    def test_combined_exceeds_total(self):
        self.single_field("combined", 1, dict(energy_usage=64284, origin_energy_usage=1,
                                               energy_usage_total=64285, energy_penalty_total=49635),
                          "origin_energy_usage", 2)

    def test_caller_exceeds_total(self):
        self.single_field("caller-only", 2, dict(energy_usage=130276, energy_fee=900,
                                                  energy_usage_total=130285, energy_penalty_total=100635),
                          "energy_usage", 130286)

    def test_origin_only_exceeds_explicit_zero(self):
        self.single_field("origin-only-zero-total", 3, dict(origin_energy_usage=0, energy_usage_total=0,
                                                             energy_penalty_total=0), "origin_energy_usage", 1)

    def test_partial_equal_zero_and_missing_measurements(self):
        rows = deepcopy(self.rows)
        rows[1]["receipt"].update(energy_usage=2, energy_usage_total=5, energy_penalty_total=4,
                                  energy_fee=MAX_INT64)
        rows[2]["receipt"].update(origin_energy_usage=5, energy_usage_total=5, energy_penalty_total=5)
        rows[3]["receipt"].update(energy_usage=0, origin_energy_usage=0, energy_usage_total=0)
        rows[4]["receipt"].update(energy_usage=MAX_INT64, origin_energy_usage=MAX_INT64)
        for key in ("energy_usage_total", "energy_penalty_total"):
            del rows[4]["receipt"][key]
        del rows[5]["receipt"]["energy_penalty_total"]
        wire = self.bind(rows)
        got = self.load(wire)
        self.witness(got, wire)
        self.assertTrue(got.gaps == [self.ids[4] + ":energy", self.ids[4] + ":energyPenaltyTotal",
                                    self.ids[5] + ":energyPenaltyTotal"])
        self.assertEqual(got.energy_checks[3]["receiptTotal"], 0)
        print("G134 controls: under, equal, explicit zero accepted; absent total/penalty gaps intact; "
              "fee and penalty not added", flush=True)

    def test_int64_boundary(self):
        self.single_field("int64-plus-one", 1, dict(energy_usage=MAX_INT64, origin_energy_usage=0,
                                                     energy_usage_total=MAX_INT64, energy_penalty_total=MAX_INT64),
                          "origin_energy_usage", 1)

    def test_failed_vm_is_checked(self):
        rows = deepcopy(self.rows)
        self.assertEqual(rows[0]["receipt"]["result"], "REVERT")
        self.assertEqual(rows[0]["result"], "FAILED")
        rows[0]["receipt"].update(energy_usage=1, energy_usage_total=1)
        bad = deepcopy(rows)
        bad[0]["receipt"]["origin_energy_usage"] = 1
        self.fail_then_restore("failed-vm", self.bind(rows), self.bind(bad), floor_error(0))

    def test_native_row_is_not_subject_to_new_check(self):
        rows = deepcopy(self.rows)
        self.assertNotIn("result", rows[209]["receipt"])
        self.assertEqual(self.source["block"]["transactions"][209]["ret"][0]["contractRet"], "SUCCESS")
        rows[209]["receipt"].update(energy_usage=MAX_INT64, origin_energy_usage=1, energy_usage_total=0)
        wire = self.bind(rows)
        got = self.load(wire)
        self.witness(got, wire)
        self.assertEqual(len(got.energy_checks), 209)
        print("G134 native-row: accepted without introducing a VM result", flush=True)

    def test_first_conflict_in_body_order(self):
        bad = deepcopy(self.rows)
        for pos in (8, 1):
            bad[pos]["receipt"]["energy_usage"] = bad[pos]["receipt"]["energy_usage_total"] + 1
        self.fail_then_restore("first-of-two", self.bind(self.rows), self.bind(bad), floor_error(1))

    def test_older_diagnostics_have_priority(self):
        clean = self.bind(self.rows)
        for label, want in [
            ("later-domain", f"checkpoint billing: origin_energy_usage outside nonnegative int64 range at block {HEIGHT} transaction 4"),
            ("same-penalty", f"checkpoint billing: energy_penalty_total exceeds energy_usage_total at block {HEIGHT} transaction 1"),
            ("missing-total-for-penalty", f"checkpoint billing: energy_penalty_total requires energy_usage_total at block {HEIGHT} transaction 4"),
            ("later-storage-shape", f"invalid storage supplement at block {HEIGHT} transaction 3"),
            ("failed-storage", f"nonempty committed storage contradicts failed VM result REVERT at block {HEIGHT} transaction 0"),
            ("storage-commitment", f"storage commitment mismatch for fixture at block {HEIGHT}"),
        ]:
            with self.subTest(label=label):
                rows = deepcopy(self.rows)
                source, manifest = deepcopy(self.source), deepcopy(self.manifest)
                rows[1]["receipt"]["energy_usage"] = 2
                if label == "later-domain":
                    rows[4]["receipt"]["origin_energy_usage"] = -1
                elif label == "same-penalty":
                    rows[1]["receipt"]["energy_penalty_total"] = 2
                elif label == "missing-total-for-penalty":
                    del rows[4]["receipt"]["energy_usage_total"]
                elif label == "later-storage-shape":
                    source["receipts"][self.ids[3]]["storageWrites"] = {"synthetic": {}}
                elif label == "failed-storage":
                    source["receipts"][self.ids[0]]["storageWrites"] = {"synthetic": {"word": "abcd"}}
                    storage = self.storage(source)
                    source["checkpointStorageSHA256"] = storage["sha256"]
                    manifest["receiptOracle"]["checkpointStorage"] = storage
                else:
                    source["checkpointStorageSHA256"] = "0" * 64
                self.fail_then_restore(label, clean, self.bind(rows, source=source, manifest=manifest), want)
