"""Process-boundary controls, not real Java executions or a sign-off."""
from argparse import Namespace
from copy import deepcopy
import gzip
import json
import os
from pathlib import Path
from subprocess import CompletedProcess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import check_checkpoint_inputs as inputs
import check_contract_signoff as gate
from checkpoint_bundle import bundle_paths, bundle_target
from checkpoint_diff import compare_transactions, check_comparison
from checkpoint_target import digest
from test_checkpoint_target import sample, projections


class BundleGateTest(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.base = Path(temp.name).resolve()
        bundle, pair = self.base / "bundle", self.base / "frozen"
        bundle.mkdir()
        path, _, old = sample(bundle)
        fixture = bundle / "block.json"
        source, manifest = json.loads(old.read_bytes()), json.loads(path.read_bytes())
        recipe = "d" * 64
        source["checkpointRecipeSHA256"] = recipe
        # Synthetic HTTP and sidecar projections. Actual protobuf validation
        # and physical checksums are covered in the Go bundle gate control.
        receipts = json.loads(gzip.decompress(old.with_suffix(".receipts.json.gz").read_bytes()))
        self.actual = []
        trace = dict(version=1, revision="a" * 40, hookSHA256="8" * 64, parentID=manifest["parent"]["blockID"],
                     **manifest["child"], transactions=[])
        owner = "41" + "11" * 20
        for i, row in enumerate(receipts):
            row["contractResult"] = [""]
            vm = i < 209
            state = "REVERT" if i == 0 else "COMMIT" if vm else "NATIVE"
            item = dict(index=i, txID=row["id"], state=state, writes=[], owner=owner, netPayer=owner,
                        origin=owner if vm else "", energyTotal=i if vm else 0, energyPenalty=0,
                        multiSignFee=0, memoFee=0, actuatorFee=0)
            trace["transactions"].append(item)
            self.actual.append(dict(**item, result=row["receipt"].get("result", ""), contractAddress="",
                                    logs=[], netUsage=0, netFee=0, energyUsage=0, energyFee=0,
                                    originEnergyUsage=0, totalFee=0, **{"return": ""}))
        http = json.dumps(receipts).encode()
        manifest["receiptArchiveSHA256"] = source["receiptArchiveSHA256"] = digest(http)
        fixture.with_suffix(".receipts.json.gz").write_bytes(gzip.compress(http))
        fixture.write_text(json.dumps(source))
        manifest["fixtureSHA256"] = digest(fixture.read_bytes())
        path.write_text(json.dumps(manifest))
        target_pin = digest(path.read_bytes())
        self.target = bundle_target(bundle, "a" * 64, target_pin)
        self.probe, self.report = projections(self.target)
        self.probe["recipeSHA256"] = recipe
        self.report.update(transactions=self.actual, recipeSHA256=recipe, childKeysSHA256="5" * 64)
        native = dict(parentDatabase=dict(sha256="1" * 64), childDatabase=dict(sha256="2" * 64))
        sidecar = json.dumps(trace).encode()
        handoff = dict(status="HANDOFF_OK", manifestSHA256="3"*64, **native,
                       plan=dict(**self.target.tips, traceRevision=trace["revision"], traceHookSHA256=trace["hookSHA256"]),
                       javaTrace=dict(sha256=digest(sidecar), transactions=557),
                       probe=dict(transactionPermissions=self.probe["transactionPermissions"]))
        files = {}
        for name, data in (("receipts.json", http), ("trace.json", sidecar),
                           ("handoff.json", json.dumps(handoff).encode())):
            (bundle / name).write_bytes(data)
            files[name] = dict(bytes=len(data), sha256=digest(data))
        root = dict(schemaVersion=1, network="mainnet", recipeSHA256=recipe, targetSHA256=target_pin,
                    files=files, **native, parentID=trace["parentID"], childID=trace["blockID"])
        marker = json.dumps(root).encode()
        (bundle / "bundle.json").write_bytes(marker)
        for name in ("parent", "child"):
            (pair / name).mkdir(parents=True)
        (pair / "manifest.json").write_text("{}")
        self.args = Namespace(bundle=bundle, bundle_sha256=digest(marker), target_sha256=target_pin,
                              parent=pair/"parent", child=pair/"child", out=self.base/"out")
        self.executions = []
        self.alter = None
        self.bad_verifier = False

    def processes(self, argv, **kw):
        def flag(name):
            return argv[argv.index(name)+1]

        def done(obj):
            return CompletedProcess(argv, 0, json.dumps(obj).encode(), b"")

        if argv[0] == "go":
            flag("-o").write_bytes(b"controlled binary")
            return done({})
        if "-verify-bundle" in argv:
            self.assertEqual(flag("-handoff"), self.args.parent.parent)
            self.assertEqual(flag("-expect-sha256"), self.args.bundle_sha256)
            return done(dict(status="BUNDLE_VERIFIED", files=13, bundleSHA256=self.args.bundle_sha256,
                             targetSHA256="9"*64 if self.bad_verifier else self.target.pin,
                             childID=self.target.tips["child"]["blockID"]))
        self.assertEqual(flag("--contract-target-sha256"), self.target.pin)
        self.assertEqual(flag("--contract-replay"), self.target.fixture)
        parent, child = flag("--contract-checkpoint"), flag("--contract-post-checkpoint")
        if "--contract-preflight" in argv:
            probe = deepcopy(self.probe)
            if parent != self.args.parent:
                for role, path in (("parent", parent), ("child", child)):
                    probe[role].update(format="readset", observedSHA256=path.name[:64], readSetSHA256=path.name[:64])
            return done(probe)
        self.executions.append((parent, child))
        out = flag("--contract-export-readset")
        out.mkdir()
        report = deepcopy(self.report)
        for role, letter in (("parent", "b"), ("child", "c")):
            path = out / (letter * 64 + ".readset.json.gz")
            path.touch()
            report[role+"ReadSet"] = str(path)
        code = self.alter(report, len(self.executions)) if self.alter else 0
        kw["stdout"].write(json.dumps(report).encode())
        return CompletedProcess(argv, code)

    def run_gate(self):
        with patch.dict(os.environ, JAVA_TRON_REVISION="a"*40), patch.object(
                inputs.subprocess, "run", side_effect=self.processes):
            return inputs.prepare(self.args, gate.run_strict)

    def test_reexecute_only_from_both_exports_and_still_block(self):
        result = self.run_gate()
        self.assertEqual((result["status"], result["repeatMatched"]), ("BLOCKED", True))
        self.assertEqual(self.executions[0], (self.args.parent, self.args.child))
        self.assertEqual(self.executions[1], tuple(self.args.out/"inputs"/(x*64+".readset.json.gz") for x in "bc"))
        self.assertEqual(result["runs"][0]["semanticSHA256"], result["runs"][1]["semanticSHA256"])
        self.assertEqual((self.args.out/"diff.json").read_bytes(), (self.args.out/"repeat/diff.json").read_bytes())
        self.assertEqual(result["runs"][0]["summary"]["vmMatched"], 209)
        self.assertEqual(result["runs"][0]["summary"]["matched"], 557)

    def test_scan_review_never_silently_downgrades(self):
        self.args.scan_dir = self.base / "review"
        self.args.scan_dir.mkdir()
        result = self.run_gate()
        self.assertEqual((result["status"], result["stage"]), ("BLOCKED", "inputs"))
        self.args.scan_archive = self.base / "interval"
        self.args.scan_archive.mkdir()
        self.args.scan_report_sha256 = "6" * 64
        out = self.args.out
        for directory in (self.args.scan_archive, self.args.scan_dir):
            self.args.out = directory / "out"
            result = self.run_gate()
            self.assertEqual((result["status"], result["stage"]), ("FAIL", "bundle"))
            self.assertIn("outside", result["reason"])
            self.assertFalse(self.args.out.exists())
        self.args.out = out
        # This verifier double gives a valid ordinary bundle receipt,
        # deliberately omitting proof of the additional requested review.
        result = self.run_gate()
        self.assertEqual((result["status"], result["stage"]), ("FAIL", "bundle"))
        self.assertIn("missing requested scan verification", result["reason"])
        self.assertFalse(self.executions)
        self.assertFalse(out.exists())

    def test_foreign_verification_or_inputs_cannot_reach_replay(self):
        self.bad_verifier = True
        result = self.run_gate()
        self.assertEqual((result["status"], result["stage"]), ("FAIL", "bundle"))
        self.assertFalse(self.executions)
        self.assertFalse(self.args.out.exists())
        with self.assertRaises(ValueError):
            bundle_paths(self.target, self.args.child, self.args.parent, self.args.out)
        with self.assertRaises(ValueError):
            bundle_paths(self.target, self.args.parent, self.args.child, self.args.bundle/"result")
        with self.assertRaises(ValueError):
            bundle_target(self.args.bundle, self.args.bundle_sha256, self.target.pin,
                          fixture_path=self.args.bundle/"case.json")
        self.args.target, self.args.fixture = self.args.bundle/"target.json", self.target.fixture
        self.args.bundle = self.args.bundle_sha256 = None
        result = self.run_gate()
        self.assertEqual((result["status"], result["stage"]), ("BLOCKED", "bundle"))

    def test_nonzero_exit_persists_first_difference(self):
        def fail(report, _):
            report["transactions"][3]["netPayer"] = "41" + "ff"*20
            report["transactions"][5]["energyPenalty"] = 1
            report["divergences"] = [dict(txID="block", field="postState:01", got="absent", want="sha256:other")]
            return 1
        self.alter = fail
        verdict = self.run_gate()
        self.assertEqual((verdict["status"], verdict["stage"]), ("FAIL", "replay"))
        self.assertEqual(len(self.executions), 1)
        diff = json.loads((self.args.out/"diff.json").read_bytes())
        self.assertEqual(diff["firstDifference"], verdict["firstDifference"])
        self.assertEqual(diff["firstDifference"]["txID"], self.target.manifest["txIDs"][3])
        self.assertEqual(diff["firstDifference"]["field"], "netPayer")
        self.assertEqual(diff["differences"][-1]["source"], "nativeChild")
        self.assertEqual(diff["summary"]["matched"], 555)

    def test_repeat_key_change_despite_matching_counts(self):
        def change(report, attempt):
            if attempt == 2:
                report["childKeysSHA256"] = "f"*64
            return 0
        self.alter = change
        verdict = self.run_gate()
        self.assertEqual((verdict["status"], verdict["stage"]), ("FAIL", "repeat-comparison"))
        self.assertFalse(verdict["repeatMatched"])
        self.assertEqual(verdict["firstDifference"]["field"], "childKeysSHA256")

    def test_omitted_http_energy_is_still_compared_to_java(self):
        # A matching Java observation is a separate dimension, not
        # permission to remove an HTTP obligation from the report.
        expected = deepcopy(self.actual)
        expected[0].update(energyTotal=100, energyPenalty=7)
        evidence = Namespace(identity={}, expected=expected)
        txid = expected[0]["txID"]
        self.target.gaps.extend([txid + ":energy", txid + ":energyPenaltyTotal"])
        diff = compare_transactions(self.report, self.target, evidence, 0)
        self.assertEqual(diff["firstDifference"]["field"], "energyTotal")
        self.actual[0].update(energyTotal=100, energyPenalty=7)
        diff = compare_transactions(self.report, self.target, evidence, 0)
        check_comparison(diff)
        self.assertEqual(diff["unverifiedFields"], self.target.gaps)
        self.assertEqual(diff["summary"]["unverified"], 2)

    def test_pair_swap_during_native_run(self):
        def change(report, attempt):
            self.args.parent.rename(self.base/"swapped")
            self.args.parent.mkdir()
            return 0
        self.alter = change
        result = self.run_gate()
        self.assertEqual(result["status"], "FAIL")
        self.assertIn("frozen pair changed", result["reason"])
        self.assertEqual(len(self.executions), 1)

    def test_block_and_transaction_rejections_are_distinct(self):
        evidence = Namespace(identity={}, expected=self.actual)
        report = dict(self.report, acceptedTransactions=0, transactions=[])
        for index in (None, 0, 17):
            report["rejectedIndex"] = index
            diff = compare_transactions(report, self.target, evidence, 1, "controlled rejection")
            self.assertEqual(diff["summary"]["checked"], 0)
            first = diff["firstDifference"]
            self.assertEqual(first["index"], index)
            self.assertEqual(first["txID"], self.actual[index]["txID"] if index is not None else None)
            self.assertEqual(first["got"], "controlled rejection")

    def test_per_position_not_just_totals(self):
        expected = deepcopy(self.actual)
        expected[3]["writes"] = [dict(address="41", slot="01", before="01", after="02")]
        self.actual[3]["writes"] = deepcopy(expected[3]["writes"])
        evidence = Namespace(identity={}, expected=expected)
        for field, wrong in (("state", "FAULT"), ("index", 4), ("txID", expected[4]["txID"]),
                             ("writes", [dict(expected[3]["writes"][0], before="00")]), ("logs", None),
                             ("origin", ""), ("energyPenalty", False), ("return", "de"), ("multiSignFee", 1)):
            report = deepcopy(self.report)
            report["transactions"][3][field] = wrong
            with self.subTest(field=field):
                diff = compare_transactions(report, self.target, evidence, 0)
                self.assertEqual(diff["firstDifference"]["field"], field)
                with self.assertRaises(ValueError):
                    check_comparison(diff)
        self.report["transactions"].pop()
        with self.assertRaises(ValueError):
            check_comparison(compare_transactions(self.report, self.target, evidence, 0))
