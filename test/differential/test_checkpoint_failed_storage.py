"""Pinned-archive and in-memory-shape controls for committed failed-VM writes."""
from collections import Counter
from copy import deepcopy
from dataclasses import dataclass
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


def synthetic_word133():
    return {"41" + "a" * 40: {"1" * 64: "2" * 64}}


@dataclass(frozen=True)
class BoundStorage133:
    wire: Handoff129
    storage: dict
    outcomes: dict
    gaps: list


class FailedStorage133(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory(prefix="storage133-")
        self.addCleanup(temp.cleanup)
        self.path, _, self.fixture = sample(Path(temp.name).resolve())
        self.archive = self.fixture.with_suffix(".receipts.json.gz")
        self.source = json.loads(self.fixture.read_bytes())
        self.rows = json.loads(gzip.decompress(self.archive.read_bytes()))
        self.manifest = json.loads(self.path.read_bytes())
        self.ids = self.manifest["txIDs"]
        self.vm_ids = self.ids[:209]
        txs = self.source["block"]["transactions"]
        self.assertEqual(len(self.rows), 557)
        self.assertTrue(all(row["id"] == tx["txID"] == ident == sha129(bytes.fromhex(tx["rawDataHex"]))
                            for row, tx, ident in zip(self.rows, txs, self.ids, strict=True)))
        self.assertEqual(self.rows[0]["result"], "FAILED")
        self.assertEqual(self.rows[0]["receipt"]["result"], "REVERT")
        self.assertEqual(self.rows[3]["receipt"]["result"], "SUCCESS")
        self.assertTrue(all(bool(row["receipt"].get("result")) == (i < 209) for i, row in enumerate(self.rows)))

    def state(self, outcome="REVERT", *, unknown=False):
        source, rows = deepcopy(self.source), deepcopy(self.rows)
        rows[0]["receipt"]["result"] = outcome
        source["block"]["transactions"][0]["ret"][0]["contractRet"] = outcome
        if unknown:
            del source["receipts"][self.ids[0]]
        else:
            source["receipts"][self.ids[0]] = {"storageWrites": {}}
        self.assertEqual(rows[0]["result"], "FAILED")
        return source, rows

    def bind(self, source, rows, *, wrong_fixture_pin=False):
        supplements = source["receipts"]
        raw_storage = ascii_storage_bytes(self.vm_ids, supplements)
        storage_pin = sha129(raw_storage)
        storage = dict(storage_counts(self.vm_ids, supplements), sha256=storage_pin)
        outcomes = dict(Counter(row["receipt"]["result"] for row in rows[:209]))
        gaps = [txid + ":storage" for txid in self.vm_ids
                if supplements.get(txid, {}).get("storageWrites") is None]
        raw_rows = json.dumps(rows).encode()
        receipt_pin = sha129(raw_rows)
        source_doc = dict(source, receiptArchiveSHA256=receipt_pin,
                          checkpointStorageSHA256="f" * 64 if wrong_fixture_pin else storage_pin)
        fixture = json.dumps(source_doc).encode()
        oracle = dict(self.manifest["receiptOracle"], checkpointStorage=storage, outcomes=outcomes)
        target = json.dumps(dict(self.manifest, receiptArchiveSHA256=receipt_pin,
                                 fixtureSHA256=sha129(fixture), receiptOracle=oracle)).encode()
        return BoundStorage133(Handoff129(fixture, raw_rows, target), storage, outcomes, gaps)

    def on_disk(self):
        return (self.fixture.read_bytes(), self.archive.read_bytes(), self.path.read_bytes())

    def load(self, bound, *, wrong_fixture_pin=False):
        wire = bound.wire
        self.fixture.write_bytes(wire.fixture)
        self.archive.write_bytes(gzip.compress(wire.receipts, mtime=0))
        self.path.write_bytes(wire.target)
        f, gz, m = self.on_disk()
        raw_rows = gzip.decompress(gz)
        self.assertEqual((sha129(f), sha129(raw_rows), sha129(m)), wire.pins())
        doc, target = json.loads(f), json.loads(m)
        self.assertEqual(doc["receiptArchiveSHA256"], sha129(raw_rows))
        self.assertEqual(target["receiptArchiveSHA256"], sha129(raw_rows))
        self.assertEqual(target["fixtureSHA256"], sha129(f))
        storage = doc["receipts"]
        actual = dict(storage_counts(self.vm_ids, storage), sha256=sha129(ascii_storage_bytes(self.vm_ids, storage)))
        self.assertEqual(actual, bound.storage)
        self.assertEqual(target["receiptOracle"]["checkpointStorage"], actual)
        self.assertEqual(doc["checkpointStorageSHA256"], "f" * 64 if wrong_fixture_pin else actual["sha256"])
        self.assertTrue(target["txIDs"] == self.ids)
        self.assertTrue([row["id"] for row in json.loads(raw_rows)] == self.ids)
        return targets.load_target(self.path, wire.pins()[2], self.fixture)

    def witness(self, got, expected):
        self.assertIsInstance(got, targets.Target)
        self.assertEqual(got.manifest["receiptOracle"], dict(
            transactions=557, vmResults=209, outcomes=expected.outcomes, checkpointStorage=expected.storage,
        ))
        self.assertTrue(got.gaps == expected.gaps)
        self.assertEqual(len(got.energy_checks), 209)

    def fail_then_restore(self, label, clean, altered, want, *, wrong_fixture_pin=False):
        original_result = self.load(clean)
        self.witness(original_result, clean)
        original_bytes = self.on_disk()
        a, b = clean.wire.pins(), altered.wire.pins()
        print(f"synthetic {label}: control_target_returned=True original fixture={a[0]} receipt={a[1]} target={a[2]} "
              f"storage={clean.storage['sha256']}; variant fixture={b[0]} receipt={b[1]} target={b[2]} "
              f"storage={altered.storage['sha256']} withWrites={altered.storage['withWrites']} "
              f"empty={altered.storage['empty']} unknown={altered.storage['unknown']} words={altered.storage['words']}",
              flush=True)
        try:
            with self.assertRaisesRegex(ValueError, "^" + re.escape(want) + "$"):
                try:
                    got = self.load(altered, wrong_fixture_pin=wrong_fixture_pin)
                except ValueError as err:
                    print(f"synthetic {label}: target_returned=False exact_diagnostic={str(err) == want}", flush=True)
                    raise
                self.witness(got, altered)
                print(f"synthetic {label}: target_returned=True actual_storage_binding_matches=True", flush=True)
        finally:
            self.assertTrue(self.load(clean) == original_result and self.on_disk() == original_bytes,
                            "same-process restore must reproduce the original three file byte strings")
            print(f"synthetic {label}: restored_same_process=True restored_byte_identical=True target={a[2]}", flush=True)

    def committed_case(self, label, status, *, unknown):
        source, rows = self.state(status, unknown=unknown)
        clean = self.bind(source, rows)
        self.assertEqual(clean.storage["withWrites"], 0)
        self.assertEqual(clean.storage["empty"], 208 if unknown else 209)
        self.assertEqual(clean.storage["unknown"], int(unknown))
        self.assertEqual(clean.storage["words"], 0)
        self.assertEqual(clean.outcomes, {status: 1, "SUCCESS": 208})
        variant = deepcopy(source)
        variant["receipts"][self.ids[0]] = {"storageWrites": synthetic_word133()}
        bound = self.bind(variant, rows)
        self.assertTrue(clean.wire.receipts == bound.wire.receipts)
        self.assertEqual(bound.outcomes, clean.outcomes)
        self.assertEqual((bound.storage["withWrites"], bound.storage["empty"], bound.storage["unknown"], bound.storage["words"]),
                         (1, 208, 0, 1))
        self.assertNotEqual(clean.storage["sha256"], bound.storage["sha256"])
        prefix = "nonempty committed storage contradicts failed VM result"
        self.fail_then_restore(label, clean, bound, f"{prefix} {status} at block 90000001 transaction 0")

    def test_revert_committed(self):
        self.committed_case("revert-committed", "REVERT", unknown=False)

    def test_out_of_energy_committed(self):
        self.committed_case("out-of-energy-committed", "OUT_OF_ENERGY", unknown=True)

    def test_first_conflict_in_body_order(self):
        source, rows = self.state("OUT_OF_ENERGY", unknown=True)
        pos = 4
        rows[pos]["result"] = "FAILED"
        rows[pos]["receipt"]["result"] = "REVERT"
        source["block"]["transactions"][pos]["ret"][0]["contractRet"] = "REVERT"
        original = self.bind(source, rows)
        variant = deepcopy(source)
        variant["receipts"].pop(self.ids[pos])
        for j in (pos, 0):  # Deliberately insert the later violation first.
            variant["receipts"][self.ids[j]] = {"storageWrites": synthetic_word133()}
        self.fail_then_restore("first-conflict", original, self.bind(variant, rows),
                              "nonempty committed storage contradicts failed VM result OUT_OF_ENERGY at block 90000001 transaction 0")

    def test_previous_diagnostics_have_priority(self):
        source, rows = self.state()
        clean = self.bind(source, rows)
        for label, issue, diagnostic in [
            ("identity", "identity", "missing or inconsistent blockNumber"),
            ("outcome", "outcome", "checkpoint VM outcome: TransactionInfo.result contradicts receipt.result at block 90000001 transaction 0"),
            ("billing", "billing", "checkpoint billing: fee outside nonnegative int64 range at block 90000001 transaction 0"),
            ("penalty-pair", "penalty", "checkpoint billing: energy_penalty_total requires energy_usage_total at block 90000001 transaction 0"),
            ("storage-shape", "shape", "invalid storage supplement at block 90000001 transaction 0"),
            ("later-storage-shape", "later-shape", "invalid storage supplement at block 90000001 transaction 3"),
        ]:
            with self.subTest(label=label):
                changed_src, changed_rows = deepcopy(source), deepcopy(rows)
                changed_src["receipts"][self.ids[0]] = {"storageWrites": synthetic_word133()}
                if issue == "identity":
                    changed_rows[0]["blockNumber"] -= 1
                elif issue == "outcome":
                    changed_rows[0]["result"] = "SUCESS"
                elif issue == "billing":
                    changed_rows[0]["fee"] = -1
                elif issue == "penalty":
                    del changed_rows[0]["receipt"]["energy_usage_total"]
                elif issue in ("shape", "later-shape"):
                    i = 0 if issue == "shape" else 3
                    changed_src["receipts"][self.ids[i]] = {"storageWrites": {"synthetic": {}}}
                self.fail_then_restore(label, clean, self.bind(changed_src, changed_rows), diagnostic)

    def test_success_writes_and_stale_pin(self):
        source, rows = self.state()
        source["receipts"][self.ids[3]] = {"storageWrites": synthetic_word133()}
        valid = self.bind(source, rows)
        self.assertEqual(valid.storage["words"], 1)
        self.witness(self.load(valid), valid)
        stale = self.bind(source, rows, wrong_fixture_pin=True)
        self.fail_then_restore("success-writes-stale-pin", valid, stale,
                              "storage commitment mismatch for fixture at block 90000001", wrong_fixture_pin=True)


class HistoricalFailedStorage133(unittest.TestCase):
    def test_pinned_archive_storage_unchanged(self):
        source = json.loads(targets.FIXTURE.read_bytes())
        with gzip.open(targets.FIXTURE.with_suffix(".receipts.json.gz"), "rb") as stream:
            rows = json.load(stream)
        loaded = targets.load_target()
        oracle = loaded.manifest["receiptOracle"]
        self.assertEqual(len(rows), 556)
        self.assertTrue([row["id"] for row in rows] == loaded.manifest["txIDs"])
        self.assertEqual((oracle["transactions"], oracle["vmResults"], oracle["outcomes"]),
                         (556, 208, {"SUCCESS": 201, "OUT_OF_ENERGY": 7}))
        writes = source["receipts"]
        fails = [row["id"] for row in rows if row["receipt"].get("result") == "OUT_OF_ENERGY"]
        self.assertEqual(len(fails), 7)
        state = [writes.get(ident, {}).get("storageWrites") for ident in fails]
        self.assertEqual(sum(w is None for w in state), 6)
        self.assertEqual(sum(w == {} for w in state), 1)
        self.assertEqual(oracle["checkpointStorage"],
                         dict(withWrites=133, empty=1, unknown=74, words=265,
                              sha256="f3f737a6aeaac241e39435b78298699ec4b02f76e34e2833186fe664aeb74058"))
        self.assertEqual(len(loaded.energy_checks), 201)
        self.assertEqual(Counter(g.split(":")[-1] for g in loaded.gaps),
                         Counter(storage=74, energy=7, energyPenaltyTotal=7))
        print("archive #86495208: 556/208, failed VM 6 unknown/1 empty/0 nonempty, pinned storage intact, 88 gaps", flush=True)
