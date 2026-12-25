"""Target selection and cross-process binding. All new block data below is synthetic."""
from argparse import Namespace
from copy import deepcopy
import gzip
import json
from pathlib import Path
from subprocess import CompletedProcess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import check_checkpoint_inputs as inputs
import check_contract_signoff as gate
import checkpoint_target as targets
from test_checkpoint_signoff import controls


def sample(directory):
    # Shape-only Python process boundary: intentionally not a valid protobuf
    # body, witness or ancestry. The Go tests exercise actual reconstruction.
    parent = dict(number=90000000, timestamp=1800000000000, blockID=f"{90000000:016x}" + "a" * 48)
    child = dict(number=90000001, timestamp=1800000003000, blockID=f"{90000001:016x}" + "b" * 48)
    selection = dict(sourceHeight=89999990, fromHeight=89999991, throughHeight=90000005,
                     solidThrough=90000010, firstEligibleID=child["blockID"], scanSHA256="5" * 64)
    rows, txs, receipts = [], [], {}
    for n in range(557):
        raw = n.to_bytes(4, "big")
        txid = targets.digest(raw)
        bill = {}
        if n < 209:
            bill = dict(result="REVERT" if n == 0 else "SUCCESS", energy_usage_total=n, energy_penalty_total=0)
            receipts[txid] = dict(storageWrites={})
        txs.append(dict(txID=txid, rawDataHex=raw.hex(), signatures=["00" * 65] * (2 if n == 0 else 1),
                        ret=[{"contractRet": bill.get("result", "SUCCESS")}]))
        row = dict(id=txid, receipt=bill, blockNumber=child["number"], blockTimeStamp=child["timestamp"])
        if bill and bill["result"] != "SUCCESS":
            row["result"] = "FAILED"
        rows.append(row)
    ids = [tx["txID"] for tx in txs]
    recent = json.dumps(dict(num=child["number"], transactionIds=ids), separators=(",", ":")).encode()
    encoded = json.dumps(rows).encode()
    storage = targets.digest(json.dumps([dict(txID=tx, writes={}) for tx in ids[:209]], separators=(",", ":")).encode())
    source = dict(schemaVersion=1, network="mainnet", parentHeader=parent, checkpointSelection=selection,
                  block=dict(**child, transactions=txs, txTrieRoot="c"*64, parentHash=parent["blockID"]),
                  receiptArchiveSHA256=targets.digest(encoded), checkpointStorageSHA256=storage, receipts=receipts)
    fixture = directory / "case.json"
    fixture.write_text(json.dumps(source))
    fixture.with_suffix(".receipts.json.gz").write_bytes(gzip.compress(encoded))
    body = dict(schemaVersion=1, profile="mainnet-v1", network="mainnet", genesisID=targets.GENESIS,
                ruleSHA256=targets.RULE_PIN, selection=selection, parent=parent, child=child,
                txTrieRoot=source["block"]["txTrieRoot"], fixtureSHA256=targets.digest(fixture.read_bytes()),
                receiptArchiveSHA256=source["receiptArchiveSHA256"], txIDs=ids, recentSHA256=targets.digest(recent),
                distinctReferences=1,
                contractTypes=dict(TransferContract=345, TransferAssetContract=1, TriggerSmartContract=209,
                                   DelegateResourceContract=1, UnDelegateResourceContract=1),
                transactionPermissions=dict(transactions=557, signatures=558, active=0, multisigned=1),
                receiptOracle=dict(transactions=557, vmResults=209, outcomes=dict(SUCCESS=208, REVERT=1),
                                   checkpointStorage=dict(withWrites=0, empty=209, unknown=0, words=0, sha256=storage)))
    path = directory / "target.json"
    path.write_text(json.dumps(body))
    return path, targets.digest(path.read_bytes()), fixture


def projections(target):
    probe, report = controls()
    perms = dict(transactions=557, signatures=558, active=0, multisigned=1, totalSignNum=5, duplicateByAddress=True)
    probe.update(targetSHA256=target.pin, transactionPermissions=perms, evidenceGaps=[],
                 receiptOracle=target.manifest["receiptOracle"], recentSHA256=target.manifest["recentSHA256"])
    for role, tip in target.tips.items():
        probe[role]["stateTip"] = tip
    report.update(targetSHA256=target.pin, parentID=target.tips["parent"]["blockID"], blockNumber=90000001,
                  blockID=target.tips["child"]["blockID"], blockTransactions=557, acceptedTransactions=557,
                  billsMatched=557, billsChecked=557, contractTxs=209, checked=209, matched=209,
                  receiptOracle=probe["receiptOracle"], unverified=0, unverifiedFields=[],
                  vmEnergyChecks=target.energy_checks, parentReadKeys=2500, childKeysRequired=2700,
                  childKeysChecked=2700, childKeysMatched=2700,
                  transactionIndex=dict(posted=557, childRowsChecked=558, childRowsMatched=558,
                                        recentSlot=f"{90000001 & 65535:04x}", recentSHA256=probe["recentSHA256"]),
                  settlement=dict(transactionPermissions=perms, rewards=dict(candidates=200),
                                  statistics=dict(solidHeight=89999984)))
    for key in ("headerAdmission", "parentRotationRowMatched", "recallClocksChecked", "recallClocksMatched",
                "energyParent", "energyActivity"):
        del report[key]
    for row in report["nativeFeeCounters"]:
        row.update(goChildSun=100, nativeChildSun=100)
    return probe, report


class TargetGateTest(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.base = Path(temp.name).resolve()
        self.path, self.pin, self.fixture = sample(self.base)
        self.target = targets.load_target(self.path, self.pin, self.fixture)

    def test_required_pins_and_no_silent_fallback(self):
        for args in [(self.path, None, self.fixture), (None, self.pin, self.fixture), (self.path, self.pin, None),
                     (self.path, "", ""), (self.path, targets.ARCHIVE_PIN, self.fixture),
                     (self.path, self.pin, targets.FIXTURE)]:
            with self.subTest(args=args), self.assertRaises(ValueError):
                targets.load_target(*args)
        args = Namespace(target=self.path, target_sha256=self.pin, fixture=self.fixture,
                         parent=None, child=None, out=None)
        result = inputs.prepare(args, gate.run_strict)
        self.assertEqual(result["status"], "BLOCKED")
        self.assertEqual(result["requiredTips"], self.target.tips)
        self.assertEqual(result["targetSHA256"], self.pin)

    def test_manifest_must_agree_even_if_repinned(self):
        for path, value in [
            (("network",), "nile"), (("genesisID",), "a"*64), (("profile",), "archive-86495208"),
            (("parent", "blockID"), inputs.TIPS["parent"]["blockID"]),
            (("ruleSHA256",), "a"*64), (("txIDs",), list(reversed(self.target.manifest["txIDs"]))),
            (("selection", "firstEligibleID"), "b"*64), (("contractTypes", "TransferContract"), 344),
            (("receiptOracle", "vmResults"), 208), (("transactionPermissions", "transactions"), 556),
            (("receiptOracle", "checkpointStorage", "unknown"), 1),
        ]:
            body = deepcopy(self.target.manifest)
            dest = body
            for key in path[:-1]:
                dest = dest[key]
            dest[path[-1]] = value
            raw = json.dumps(body).encode()
            self.path.write_bytes(raw)
            with self.subTest(path=path), self.assertRaises(ValueError):
                targets.load_target(self.path, targets.digest(raw), self.fixture)

    def test_cannot_downgrade_original_or_erase_gaps(self):
        old = targets.load_target()
        forged = dict(old.manifest, profile="mainnet-v1", selection=self.target.manifest["selection"])
        raw = json.dumps(forged).encode()
        self.path.write_bytes(raw)
        with self.assertRaisesRegex(ValueError, "immutable"):
            targets.load_target(self.path, targets.digest(raw), inputs.FIXTURE)
        probe, report = controls()
        probe["evidenceGaps"][0] = "0"*64 + ":storage"
        report["unverifiedFields"] = probe["evidenceGaps"]
        with self.assertRaisesRegex(ValueError, "evidenceGaps"):
            gate.assess(report, probe, old)

    def test_distinct_denominators_without_borrowing_historical_proofs(self):
        probe, report = projections(self.target)
        result = gate.assess(report, probe, self.target)
        self.assertEqual(result["status"], "BLOCKED")
        self.assertIn("Java trace", result["reason"])
        for changes in [
            dict(targetSHA256=targets.ARCHIVE_PIN), dict(acceptedTransactions=556),
            dict(billsChecked=556, billsMatched=556), dict(parentID=inputs.TIPS["parent"]["blockID"]),
            dict(contractTxs=208, checked=208, matched=208), dict(vmEnergyChecks=report["vmEnergyChecks"][1:]),
            dict(transactionIndex=dict(report["transactionIndex"], recentSlot="cfe8")),
            dict(transactionIndex=dict(report["transactionIndex"], childRowsMatched=557)),
            dict(nativeFeeCounters=[]), dict(skippedContractTxIDs=[self.target.manifest["txIDs"][0]]),
        ]:
            with self.subTest(keys=changes.keys()), self.assertRaises(ValueError):
                gate.assess({**report, **changes}, probe, self.target)
        with self.assertRaises(ValueError):
            gate.assess(report, controls()[0], self.target)
        with self.assertRaises(ValueError):
            gate.assess(report, probe)  # no custom target means the immutable original

    def test_same_pin_across_build_probe_execution_and_reopen(self):
        probe, report = projections(self.target)
        parent, child, out = (self.base / s for s in ("parent", "child", "run"))
        parent.mkdir()
        child.mkdir()
        args = Namespace(target=self.path, target_sha256=self.pin, fixture=self.fixture,
                         parent=parent, child=child, out=out)
        calls = []

        def processes(argv, **kwargs):
            if argv[0] == "go":
                Path(argv[argv.index("-o")+1]).write_bytes(b"stand-in")
                return CompletedProcess(argv, 0)
            calls.append(argv)
            self.assertEqual(argv[argv.index("--contract-replay")+1], self.fixture)
            self.assertEqual(argv[argv.index("--contract-target-sha256")+1], self.pin)
            if "--contract-preflight" in argv:
                result = deepcopy(probe)
                if len(calls) == 3:
                    result["targetSHA256"] = targets.ARCHIVE_PIN  # swapped export
                return CompletedProcess(argv, 0, json.dumps(result).encode(), b"")
            (out / "inputs").mkdir()
            for role, letter in (("parent", "b"), ("child", "c")):
                path = out / "inputs" / (letter*64 + ".readset.json.gz")
                path.touch()
                report[role+"ReadSet"] = str(path)
            kwargs["stdout"].write(json.dumps(report).encode())
            return CompletedProcess(argv, 0)

        with patch.object(inputs.subprocess, "run", side_effect=processes):
            result = inputs.prepare(args, gate.run_strict)
        self.assertEqual(len(calls), 3, result)
        self.assertEqual((result["status"], result["stage"]), ("FAIL", "exports"))
        self.assertIn("targetSHA256", result["reason"])
        self.assertEqual(result["targetSHA256"], self.pin)
        self.assertEqual((out / "target.json").read_bytes(), self.target.raw)
        self.assertEqual(json.loads((out / "verdict.json").read_bytes()), result)
