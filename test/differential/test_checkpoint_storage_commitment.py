"""Offline storage handoff checks: real archive, and separate shape-only copies."""
from collections import Counter
from copy import deepcopy
import gzip
import hashlib
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

import checkpoint_target as targets
from test_checkpoint_target import sample


def sha(raw):
    return hashlib.sha256(raw).hexdigest()


def ascii_storage_bytes(ids, supplements):
    # Independent reference for the ASCII fixtures. The sample's VM cohort
    # is specified by the test data, not selected by the production reader.
    return json.dumps(
        [{"txID": txid, "writes": supplements.get(txid, {}).get("storageWrites")} for txid in ids],
        sort_keys=True, separators=(",", ":"),
    ).encode("ascii")


def storage_counts(ids, supplements):
    counts = dict(withWrites=0, empty=0, unknown=0, words=0)
    for txid in ids:
        writes = supplements.get(txid, {}).get("storageWrites")
        if writes is None:
            counts["unknown"] += 1
        elif not writes:
            counts["empty"] += 1
        else:
            counts["withWrites"] += 1
            counts["words"] += sum(map(len, writes.values()))
    return counts


class StorageCommitment125(unittest.TestCase):
    contract_a, contract_b = ("41" + suffix * 40 for suffix in ("a", "b"))
    slot_a, slot_b = (suffix * 64 for suffix in ("1", "2"))
    fixture_error = r"^storage commitment mismatch for fixture at block 90000001$"
    target_error = r"^storage commitment mismatch for target at block 90000001$"

    def setUp(self):
        temp = TemporaryDirectory(prefix="storage125-")
        self.addCleanup(temp.cleanup)
        self.path, _, self.fixture = sample(Path(temp.name).resolve())
        self.source = json.loads(self.fixture.read_bytes())
        self.manifest = json.loads(self.path.read_bytes())
        ids = self.manifest["txIDs"]
        self.assertEqual(len(ids), 557)
        self.vm_ids = ids[:209]
        supplements = self.source["receipts"]
        with gzip.open(self.fixture.with_suffix(".receipts.json.gz"), "rb") as handle:
            raw = handle.read()
        self.assertEqual(sha(raw), self.manifest["receiptArchiveSHA256"])
        rows = json.loads(raw)
        self.assertEqual(len(rows), 557)
        self.assertTrue(all(row["id"] == tx for row, tx in zip(rows, ids, strict=True)))
        self.assertEqual(rows[0]["receipt"]["result"], "REVERT")
        self.assertEqual(rows[3]["receipt"]["result"], "SUCCESS")
        self.assertEqual(sum(bool(row["receipt"].get("result")) for row in rows), 209)

        # The reverting VM contributes known-empty writes. Index 1 is
        # also known empty, index 2 not measured, and index 3 is the writer.
        supplements[ids[3]] = {"storageWrites": {
            self.contract_b: {self.slot_a: "3" * 64},
            self.contract_a: {self.slot_b: "2" * 64, self.slot_a: "1" * 64},
        }}
        del supplements[ids[2]]
        self.counts = dict(withWrites=1, empty=207, unknown=1, words=3)
        self.assertEqual(storage_counts(self.vm_ids, supplements), self.counts)
        self.encoded = ascii_storage_bytes(self.vm_ids, supplements)
        self.storage_pin = sha(self.encoded)
        self.source["checkpointStorageSHA256"] = self.storage_pin
        self.manifest["receiptOracle"]["checkpointStorage"] = dict(self.counts, sha256=self.storage_pin)
        self.original_pin = self.write_pair(self.source, self.manifest)
        self.original_fixture = self.fixture.read_bytes()
        self.original_manifest = self.path.read_bytes()
        self.original = targets.load_target(self.path, self.original_pin, self.fixture)
        self.assertEqual(self.original.manifest["receiptOracle"]["checkpointStorage"], dict(self.counts, sha256=self.storage_pin))
        self.assertTrue(self.original.gaps == [ids[2] + ":storage"])

    def write_pair(self, source, manifest):
        raw = json.dumps(source).encode()
        self.fixture.write_bytes(raw)
        doc = dict(manifest, fixtureSHA256=sha(raw))
        raw_target = json.dumps(doc).encode()
        self.path.write_bytes(raw_target)
        return sha(raw_target)

    def restore(self):
        self.fixture.write_bytes(self.original_fixture)
        self.path.write_bytes(self.original_manifest)
        again = targets.load_target(self.path, self.original_pin, self.fixture)
        self.assertTrue(again == self.original, "reopening the restored bytes must reproduce the same target")
        print("synthetic 557/209: restored original handoff in this process", flush=True)

    def check_changed_bytes(self, label, edited):
        supplements = edited["receipts"]
        before = self.source["receipts"]
        have = ascii_storage_bytes(self.vm_ids, supplements)
        self.assertEqual(len(have), len(self.encoded))
        self.assertEqual(storage_counts(self.vm_ids, supplements), self.counts)
        self.assertNotEqual(sha(have), self.storage_pin)
        positions = [i for i, txid in enumerate(self.vm_ids) if
                     before.get(txid, {}).get("storageWrites") != supplements.get(txid, {}).get("storageWrites")]
        print(f"synthetic {label}: changed_zero_based_positions={positions} counts={self.counts} "
              f"ordered_bytes={len(have)} declared_sha256={self.storage_pin} recomputed_sha256={sha(have)}", flush=True)
        self.rejected(label, edited, self.manifest, self.fixture_error)

    def rejected(self, label, source, manifest, diagnostic):
        pin = self.write_pair(source, manifest)
        raw = self.path.read_bytes()
        self.assertEqual(sha(raw), pin)
        self.assertEqual(json.loads(raw)["fixtureSHA256"], sha(self.fixture.read_bytes()))
        print(f"synthetic {label}: outer_pins_match=True fixture_sha256={sha(self.fixture.read_bytes())} target_sha256={pin}", flush=True)
        try:
            with self.assertRaisesRegex(ValueError, diagnostic):
                try:
                    got = targets.load_target(self.path, pin, self.fixture)
                except ValueError as exc:
                    print(f"synthetic {label}: target_returned=False reason={exc}", flush=True)
                    raise
                else:
                    self.assertIsInstance(got, targets.Target)
                    print(f"synthetic {label}: target_returned=True "
                          f"declared_storage_unchanged={got.manifest['receiptOracle']['checkpointStorage'] == self.original.manifest['receiptOracle']['checkpointStorage']}",
                          flush=True)
        finally:
            self.restore()

    def test_changed_word(self):
        edited = deepcopy(self.source)
        edited["receipts"][self.vm_ids[3]]["storageWrites"][self.contract_a][self.slot_a] = "4" * 64
        self.check_changed_bytes("changed-word", edited)

    def test_moved_empty(self):
        edited = deepcopy(self.source)
        entries = edited["receipts"]
        entries[self.vm_ids[2]] = entries.pop(self.vm_ids[1])
        self.check_changed_bytes("moved-empty", edited)

    def test_mapping_insertion_order(self):
        edited = deepcopy(self.source)
        receipts = edited["receipts"]
        writes = receipts[self.vm_ids[3]]["storageWrites"]
        receipts[self.vm_ids[3]]["storageWrites"] = {
            contract: dict(reversed(list(slots.items()))) for contract, slots in reversed(list(writes.items()))
        }
        # Explicit null and an omitted write set are the same unknown state.
        receipts[self.vm_ids[2]] = {"storageWrites": None}
        edited["receipts"] = dict(reversed(list(receipts.items())))
        self.assertEqual(sha(ascii_storage_bytes(self.vm_ids, edited["receipts"])), self.storage_pin)
        pin = self.write_pair(edited, self.manifest)
        got = targets.load_target(self.path, pin, self.fixture)
        self.assertEqual(got.manifest["receiptOracle"], self.original.manifest["receiptOracle"])
        self.assertTrue(got.gaps == self.original.gaps)
        self.restore()

    def test_go_json_string_encoding(self):
        # Go's default encoder emits UTF-8 but escapes the HTML-sensitive
        # characters and JavaScript line separators. Change one known ASCII
        # word and substitute its independently spelled wire bytes.
        edited, manifest = deepcopy(self.source), deepcopy(self.manifest)
        edited["receipts"][self.vm_ids[3]]["storageWrites"][self.contract_a][self.slot_a] = "é<&>/\u2028\u2029"
        needle = b':"' + b"1" * 64 + b'"'
        self.assertEqual(self.encoded.count(needle), 1)
        encoded_word = b':"\xc3\xa9\\u003c\\u0026\\u003e/\\u2028\\u2029"'
        pin = sha(self.encoded.replace(needle, encoded_word))
        edited["checkpointStorageSHA256"] = pin
        manifest["receiptOracle"]["checkpointStorage"]["sha256"] = pin
        got = targets.load_target(self.path, self.write_pair(edited, manifest), self.fixture)
        self.assertEqual(got.manifest["receiptOracle"]["checkpointStorage"], dict(self.counts, sha256=pin))
        self.restore()

    def test_commitment_declarations(self):
        for owner in ("fixture", "target", "both"):
            with self.subTest(owner=owner):
                source, manifest = deepcopy(self.source), deepcopy(self.manifest)
                wrong = "0" * 64
                self.assertNotEqual(wrong, self.storage_pin)
                if owner in ("fixture", "both"):
                    source["checkpointStorageSHA256"] = wrong
                if owner in ("target", "both"):
                    manifest["receiptOracle"]["checkpointStorage"]["sha256"] = wrong
                self.rejected(owner, source, manifest, self.target_error if owner == "target" else self.fixture_error)

    def test_structurally_invalid_writes(self):
        for case, writes in [
            ("list-of-writes", []),
            ("empty-contract-map", {self.contract_a: {}}),
            ("non-object-contract-map", {self.contract_a: [1]}),
            ("numeric-word", {self.contract_a: {self.slot_a: 1}}),
            ("null-word", {self.contract_a: {self.slot_a: None}}),
        ]:
            with self.subTest(case=case):
                source = deepcopy(self.source)
                source["receipts"][self.vm_ids[3]]["storageWrites"] = writes
                self.rejected(case, source, self.manifest,
                              r"^invalid storage supplement at block 90000001 transaction 3$")


class HistoricalStorage125(unittest.TestCase):
    def test_exact_archive(self):
        source = json.loads(targets.FIXTURE.read_bytes())
        with gzip.open(targets.FIXTURE.with_suffix(".receipts.json.gz"), "rb") as handle:
            rows = json.load(handle)
        got = targets.load_target()
        txs = source["block"]["transactions"]
        self.assertEqual(len(rows), 556)
        self.assertEqual(len(txs), len(rows))
        self.assertTrue(all(tx["txID"] == row["id"] == txid for tx, row, txid
                            in zip(txs, rows, got.manifest["txIDs"], strict=True)))
        vm_ids = [row["id"] for row in rows if row["receipt"].get("result")]
        self.assertEqual(len(vm_ids), 208)
        supplements = source["receipts"]
        packed = ascii_storage_bytes(vm_ids, supplements)
        want = "f3f737a6aeaac241e39435b78298699ec4b02f76e34e2833186fe664aeb74058"
        self.assertEqual((len(packed), sha(packed)), (60081, want))
        self.assertEqual(storage_counts(vm_ids, supplements), dict(withWrites=133, empty=1, unknown=74, words=265))
        self.assertEqual(got.manifest["receiptOracle"]["checkpointStorage"],
                         dict(withWrites=133, empty=1, unknown=74, words=265, sha256=want))
        self.assertTrue(supplements[rows[125]["id"]]["storageWrites"] == {})
        self.assertEqual(Counter(gap.split(":")[-1] for gap in got.gaps),
                         Counter(storage=74, energy=7, energyPenaltyTotal=7))
        self.assertEqual(len(got.energy_checks), 201)
        print("archive #86495208: 556 rows, 208 VM, 60081 commitment bytes, 88 unverified fields", flush=True)
