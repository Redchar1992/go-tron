"""Offline negative controls. No synthetic case here signs off the target."""
from argparse import Namespace
from copy import deepcopy
import gzip
import hashlib
import json
import os
from pathlib import Path
from subprocess import CompletedProcess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import check_checkpoint_inputs as inputs
import check_contract_signoff as gate


class InputPathsTest(unittest.TestCase):
    def test_missing_is_blocked_before_build(self):
        args = Namespace(parent=None, child=None, out=None)
        result = inputs.prepare(args, gate.run_strict)
        self.assertEqual(result["status"], "BLOCKED")
        for name in ("PARENT", "CHILD", "OUT"):
            self.assertIn(name, result["reason"])

    def test_new_external_output_required(self):
        with TemporaryDirectory() as tmp:
            base = Path(tmp).resolve()
            parent, child, alias = base / "parent", base / "child", base / "link"
            parent.mkdir()
            child.mkdir()
            alias.symlink_to(child)
            out = base / "new output"
            for invalid in (None, base, alias, alias / "new", parent / "new"):
                with self.subTest(out=invalid), self.assertRaises((FileNotFoundError, ValueError)):
                    inputs.paths(parent, child, invalid, True)
            with self.assertRaises(ValueError):
                inputs.paths(child, alias, out, True)
            self.assertEqual(inputs.paths(parent, child, out, True), (parent, child, out))
            self.assertFalse(out.exists())


def controls():
    # Deliberately assume all count-based checks succeeded. Use the actual
    # per-ID omissions in the two independent archives, not a blank gap list.
    target = inputs.load_target()
    fixture = json.loads(inputs.FIXTURE.read_bytes())
    with gzip.open(inputs.FIXTURE.with_suffix(".receipts.json.gz")) as f:
        receipts = json.load(f)
    gaps, measured = [], []
    for row in receipts:
        tx, r = row["id"], row["receipt"]
        if not r.get("result"):
            continue
        if fixture["receipts"].get(tx, {}).get("storageWrites") is None:
            gaps.append(tx + ":storage")
        if "energy_usage_total" not in r:
            gaps.append(tx + ":energy")
        if "energy_penalty_total" not in r:
            gaps.append(tx + ":energyPenaltyTotal")
        if "energy_usage_total" in r and "energy_penalty_total" in r:
            measured.append(dict(txID=tx, vmTotal=r["energy_usage_total"], receiptTotal=r["energy_usage_total"],
                                 vmPenalty=r["energy_penalty_total"], receiptPenalty=r["energy_penalty_total"]))
    with gzip.open(inputs.FIXTURE.with_suffix(".energy-activity.json.gz")) as f:
        cohort = json.load(f)["accounts"]
    permissions = dict(transactions=556, signatures=563, active=113, multisigned=7,
                       totalSignNum=5, duplicateByAddress=True)
    storage = dict(withWrites=133, empty=1, unknown=74, words=265, sha256=fixture["checkpointStorageSHA256"])
    oracle = dict(transactions=556, vmResults=208, outcomes=dict(SUCCESS=201, OUT_OF_ENERGY=7),
                  checkpointStorage=storage)
    probe = dict(network="mainnet", genesisID=inputs.GENESIS, receiptOracle=oracle, targetSHA256=target.pin,
                 transactionPermissions=permissions, recentSHA256=target.manifest["recentSHA256"], evidenceGaps=gaps)
    for role, tip in inputs.TIPS.items():
        probe[role] = dict(format="leveldb", stateTip=tip, points=999, witnesses=200, observedSHA256="a" * 64)
    payers = [dict(address=x["owner"], index=x["index"], grantSun=100) for x in cohort]
    accounts = [dict(address=x["owner"], acquiredV2Sun=100, clockMatched=True, storedUsage=0,
                     rawWindow=0, lastSlot=0, optimized=False, recoveredUsage=0) for x in cohort]
    settlement = dict(transactionPermissions=permissions, productionWindowsMatched=True,
                      hashHistory=dict(writtenID=fixture["block"]["parentHash"],
                                       parentRowsMatched=8191, goChildRowsMatched=8191),
                      rewards=dict(candidates=200), statistics=dict(solidHeight=86495190))
    report = dict(
        targetSHA256=target.pin,
        parentID=fixture["block"]["parentHash"], blockID=fixture["block"]["blockID"], blockNumber=86495208,
        rootMatched=True, parentLinked=True, preStateAnchorMatched=True, nativeHeaderAdmission=True,
        parentRotationRowMatched=True, blockTransactions=556, acceptedTransactions=556,
        billsChecked=556, billsMatched=556, contractTxs=208, checked=208, matched=208,
        recallClocksChecked=5, recallClocksMatched=5, receiptOracle=oracle, settlement=settlement,
        headerAdmission=dict(taposMatched=556, distinctReferences=27, signatureMatchesDeclaredWitness=True),
        transactionIndex=dict(posted=556, childRowsChecked=557, childRowsMatched=557,
                              recentSlot="cfe8", recentSHA256=probe["recentSHA256"]),
        parentReadKeys=9100, childKeysRequired=9800, childKeysChecked=9800, childKeysMatched=9800,
        readSetScope="Go-observed path of the applied block", notVerified=[gate.OUT_OF_SCOPE],
        unverified=len(gaps), unverifiedFields=gaps, vmEnergyChecks=measured,
        energyActivity=dict(payers=payers, parentSlot=fixture["parentHeader"]["timestamp"] // 3000),
        energyParent=dict(checked=62, grantFloorsMatched=62, clockPredictionsMatched=62, accounts=accounts),
        nativeFeeCounters=[dict(property=k, parentSun=80, nativeChildSun=v+80, goChildSun=v+80)
                           for k, v in gate.FEE_DELTAS.items()])
    return probe, deepcopy(report)


class StrictGateTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.probe, cls.report = controls()

    def test_even_matching_counts_do_not_cover_unknown_fields(self):
        verdict = gate.assess(self.report, self.probe)
        self.assertEqual(verdict["status"], "BLOCKED")
        self.assertEqual((verdict["unknownStorage"], verdict["unverified"]), (74, 88))

    def test_missing_or_conflicting_evidence_is_not_a_clean_report(self):
        for changes in [
            dict(blockID="0" * 64), dict(rootMatched=1), dict(parentLinked=False),
            dict(acceptedTransactions=555), dict(billsChecked=555, billsMatched=555),
            dict(contractTxs=134, checked=134, matched=134), dict(skippedContractTxIDs=["skipped"]),
            dict(readSetScope="verified input prefix of a rejected block"),
            dict(settlement={}), dict(transactionIndex={}), dict(nativeFeeCounters=[]),
            dict(childKeysChecked=9799, childKeysMatched=9799), dict(childKeysMatched=9799),
            dict(divergences=[{"field": "postState"}]), dict(divergences=None),
            dict(divergences=[], unverified=0, unverifiedFields=[]),
            dict(notVerified=[gate.OUT_OF_SCOPE, "no independent post-block snapshot"]),
            dict(energyParent={}), dict(vmEnergyChecks=[]),
        ]:
            with self.subTest(changes=changes), self.assertRaises((ValueError, KeyError)):
                gate.assess({**self.report, **changes}, self.probe)

    def test_not_just_totals(self):
        for path, wrong in [
            (("settlement", "transactionPermissions", "active"), 112),
            (("transactionIndex", "childRowsMatched"), 556),
            (("nativeFeeCounters", 1, "nativeChildSun"), 81),
            (("energyParent", "accounts", 61, "address"), self.report["energyParent"]["accounts"][0]["address"]),
            (("energyParent", "accounts", 61, "lastSlot"), 596719316),
            (("vmEnergyChecks", 0, "vmTotal"), 0),
        ]:
            report = deepcopy(self.report)
            target = report
            for key in path[:-1]:
                target = target[key]
            target[path[-1]] = wrong
            with self.subTest(path=path), self.assertRaises(ValueError):
                gate.assess(report, self.probe)

    def test_replay_failure_and_missing_exports_preserve_evidence(self):
        for code, stage in [(1, "replay"), (0, "exports")]:
            def fake_replay(args, **kw):
                kw["stdout"].write(json.dumps(self.report).encode())
                kw["stderr"].write(b"controlled process")
                return CompletedProcess(args, code)

            with self.subTest(code=code), TemporaryDirectory() as tmp, patch.object(
                    inputs.subprocess, "run", side_effect=fake_replay):
                out = Path(tmp) / "run"
                binary = Path(tmp) / "gotron"
                binary.write_bytes(b"inert process substitute")
                probe = dict(self.probe, gotronSHA256=hashlib.sha256(b"inert process substitute").hexdigest())
                verdict = gate.run_strict([binary], out, probe)
                self.assertEqual((verdict["status"], verdict["stage"]), ("FAIL", stage))
                self.assertEqual(json.loads((out / "verdict.json").read_bytes()), verdict)
                self.assertEqual((out / "stderr.log").read_bytes(), b"controlled process")
                with self.assertRaises(FileExistsError):
                    gate.run_strict([binary], out, probe)

    def test_export_verification_uses_both_new_sources_and_never_clears_gaps(self):
        # The native reader itself is exercised by the Go disk/portable tests.
        # Here the process boundary is controlled, including a subsequent
        # failure reopening a pair whose filenames look correct.
        for reopen_code in (0, 1):
            with self.subTest(reopen_code=reopen_code), TemporaryDirectory() as tmp:
                out = Path(tmp) / "run"
                binary = Path(tmp) / "gotron"
                binary.write_bytes(b"inert process substitute")
                probe = dict(self.probe, gotronSHA256=hashlib.sha256(b"inert process substitute").hexdigest())
                verified, replay = deepcopy(self.probe), deepcopy(self.report)
                pair = [out / "inputs" / (letter * 64 + ".readset.json.gz") for letter in "bc"]

                def processes(args, **kw):
                    if "--contract-preflight" in args:
                        self.assertEqual(args, inputs.command(binary, *pair, None) + ["--contract-preflight"])
                        return CompletedProcess(args, reopen_code, json.dumps(verified).encode(), b"bad digest")
                    (out / "inputs").mkdir()
                    for role, source in zip(("parent", "child"), pair):
                        source.touch()
                        replay[role + "ReadSet"] = str(source)
                        verified[role].update(format="readset", readSetSHA256=source.name[:64],
                                              observedSHA256=source.name[:64])
                    kw["stdout"].write(json.dumps(replay).encode())
                    return CompletedProcess(args, 0)

                with patch.object(inputs.subprocess, "run", side_effect=processes):
                    verdict = gate.run_strict([binary], out, probe)
                expected = ("FAIL", "exports") if reopen_code else ("BLOCKED", "evidence")
                self.assertEqual((verdict["status"], verdict["stage"]), expected)


class GotronIdentityTest(unittest.TestCase):
    """The process double can change only a private inert file, not a running program."""
    OLD = b"fixture gotron A"
    NEW = b"fixture gotron B"

    @classmethod
    def setUpClass(cls):
        cls.probe, cls.report = controls()

    def historical(self, base, label, *, change_after=None, before_first=False,
                   before_replay=None, missing_build=False, unreadable=False, standalone=False):
        parent, child, out = (base / name for name in ("parent", "child", label))
        parent.mkdir(exist_ok=True)
        child.mkdir(exist_ok=True)
        args = Namespace(parent=parent, child=child, out=out)
        probe, report = deepcopy(self.probe), deepcopy(self.report)
        calls = []
        executable = None
        command, open_file = inputs.command, os.open

        def processes(argv, **kwargs):
            nonlocal executable
            if argv[0] == "go":
                executable = Path(argv[argv.index("-o") + 1])
                if not missing_build:
                    executable.write_bytes(self.OLD)
                return CompletedProcess(argv, 0)
            self.assertEqual(Path(argv[0]), executable)
            self.assertEqual(executable.read_bytes(), self.OLD, "must not invoke the changed binary")
            if "--contract-preflight" in argv:
                first = argv[argv.index("--contract-checkpoint") + 1] == parent
                phase = "preflight" if first else "exports"
                receipt = deepcopy(probe)
                if not first:
                    for role, letter in zip(("parent", "child"), "bc"):
                        receipt[role].update(format="readset", observedSHA256=letter * 64, readSetSHA256=letter * 64)
                result = CompletedProcess(argv, 0, json.dumps(receipt).encode(), b"")
            else:
                phase = "replay"
                dest = argv[argv.index("--contract-export-readset") + 1]
                dest.mkdir()
                for role, letter in zip(("parent", "child"), "bc"):
                    path = dest / (letter * 64 + ".readset.json.gz")
                    path.touch()
                    report[role + "ReadSet"] = str(path)
                kwargs["stdout"].write(json.dumps(report).encode())
                kwargs["stderr"].write(b"retained process-double diagnostic")
                result = CompletedProcess(argv, 0)
            calls.append(phase)
            if phase == change_after:
                executable.write_bytes(self.NEW)
            return result

        def build_argv(binary, *args, **kwargs):
            argv = command(binary, *args, **kwargs)
            if before_first and not calls:
                Path(binary).write_bytes(self.NEW)
            return argv

        def run_gate(argv, *rest):
            if before_replay == "missing":
                Path(argv[0]).unlink()
            elif before_replay == "changed":
                Path(argv[0]).write_bytes(self.NEW)
            return gate.run_strict(argv, *rest)

        def read_fd(path, *args, **kwargs):
            if unreadable and executable is not None and path == executable and calls == ["preflight"]:
                raise PermissionError("controlled binary read failure")
            return open_file(path, *args, **kwargs)

        with patch.object(inputs.subprocess, "run", side_effect=processes), patch.object(
                inputs, "command", side_effect=build_argv), patch.object(os, "open", side_effect=read_fd):
            result = inputs.prepare(args, None if standalone else run_gate)
        return result, calls, out

    def assert_identity_failure(self, result, stage, boundary, *, old=None, new=None):
        self.assertEqual((result["status"], result["stage"]), ("FAIL", stage), result)
        error = result["gotronIdentityFailure"]
        self.assertEqual(error["boundary"], boundary)
        if old is not None:
            self.assertEqual(error["expectedSHA256"], hashlib.sha256(old).hexdigest())
        if new is not None:
            self.assertEqual(error["observedSHA256"], hashlib.sha256(new).hexdigest())

    def test_historical_same_length_changes_stop_at_each_return(self):
        self.assertEqual(len(self.OLD), len(self.NEW))
        phases = ("preflight", "replay", "exports")
        for i, phase in enumerate(phases):
            with self.subTest(phase=phase), TemporaryDirectory() as tmp:
                result, calls, out = self.historical(Path(tmp).resolve(), "run", change_after=phase)
                self.assert_identity_failure(result, phase, "after", old=self.OLD, new=self.NEW)
                self.assertEqual(calls, list(phases[:i + 1]))
                self.assertEqual(result["gotronIdentityFailure"]["processExitCode"], 0)
                self.assertEqual(result["gotronSHA256"], hashlib.sha256(self.OLD).hexdigest())
                if phase == "preflight":
                    self.assertFalse(out.exists())
                    self.assertIn("unverifiedStdoutSHA256", result["gotronIdentityFailure"])
                else:
                    self.assertEqual(result["replayExitCode"], 0)
                    self.assertEqual((out / "stderr.log").read_bytes(), b"retained process-double diagnostic")
                    self.assertEqual(json.loads((out / "verdict.json").read_bytes()), result)

    def test_refuses_change_before_first_preflight_or_replay(self):
        for opts, stage, expected in ((dict(before_first=True), "preflight", []),
                                      (dict(before_replay="changed"), "replay", ["preflight"])):
            with self.subTest(stage=stage), TemporaryDirectory() as tmp:
                result, calls, out = self.historical(Path(tmp).resolve(), "run", **opts)
                self.assert_identity_failure(result, stage, "before", old=self.OLD, new=self.NEW)
                self.assertEqual(calls, expected)
                self.assertEqual(out.exists(), stage == "replay")

    def test_missing_or_unreadable_artifact_is_not_blocked_input_or_pass(self):
        for opts, stage, boundary, phases in (
            (dict(missing_build=True), "preflight", "anchor", []),
            (dict(unreadable=True), "preflight", "after", ["preflight"]),
            (dict(before_replay="missing"), "replay", "before", ["preflight"]),
        ):
            with self.subTest(opts=opts), TemporaryDirectory() as tmp:
                result, calls, _ = self.historical(Path(tmp).resolve(), "run", **opts)
                self.assert_identity_failure(result, stage, boundary, old=None if boundary == "anchor" else self.OLD)
                self.assertEqual(calls, phases)
                self.assertNotIn("observedSHA256", result["gotronIdentityFailure"])

    def test_independent_preflight_uses_same_build_pin(self):
        with TemporaryDirectory() as tmp:
            result, calls, out = self.historical(Path(tmp).resolve(), "run", change_after="preflight", standalone=True)
        self.assert_identity_failure(result, "preflight", "after", old=self.OLD, new=self.NEW)
        self.assertEqual(calls, ["preflight"])
        self.assertFalse(out.exists())

    def test_historical_restoring_contents_does_not_overwrite_prior_failure(self):
        with TemporaryDirectory() as tmp:
            base = Path(tmp).resolve()
            bad, _, badout = self.historical(base, "failed", change_after="exports")
            self.assert_identity_failure(bad, "exports", "after", old=self.OLD, new=self.NEW)
            old = {f.name: f.read_bytes() for f in badout.iterdir() if f.is_file()}
            good, calls, _ = self.historical(base, "new")
            self.assertEqual((good["status"], good["stage"], good["unverified"]), ("BLOCKED", "evidence", 88))
            self.assertEqual(calls, ["preflight", "replay", "exports"])
            self.assertEqual(good["gotronSHA256"], hashlib.sha256(self.OLD).hexdigest())
            self.assertEqual({n: (badout / n).read_bytes() for n in old}, old)

    def test_strict_missing_pin_never_starts_a_process(self):
        with TemporaryDirectory() as tmp, patch.object(inputs.subprocess, "run") as process:
            root = Path(tmp).resolve()
            binary = root / "gotron"
            binary.write_bytes(self.OLD)
            verdict = gate.run_strict([binary], root / "out", self.probe)
            self.assert_identity_failure(verdict, "replay", "before")
            self.assertIn("missing or invalid build SHA-256", verdict["reason"])
            process.assert_not_called()

    def bundle(self, case, *, change_after=None, change_before_exports=None,
               change_before_repeat=False, change_at_verdict=False):
        calls, binary = [], None
        original = b"controlled binary"
        changed = b"controlled binarY"
        self.assertEqual(len(original), len(changed))
        assess, semantic_hash, command = gate.assess, gate.semantic_hash, gate.command
        hashes = 0

        def processes(argv, **kwargs):
            nonlocal binary
            if argv[0] == "go" or "-verify-bundle" in argv:
                return case.processes(argv, **kwargs)
            binary = Path(argv[0])
            self.assertEqual(binary.read_bytes(), original, "must not invoke the changed binary")
            n = len(case.executions)
            phase = (("preflight", "exports", "repeat-exports")[n] if "--contract-preflight" in argv
                     else ("replay", "repeat-replay")[n])
            calls.append(phase)
            result = case.processes(argv, **kwargs)
            if phase == change_after:
                binary.write_bytes(changed)
            return result

        def inspect(*args):
            verdict = assess(*args)
            if calls[-1] == change_before_exports:
                binary.write_bytes(changed)
            return verdict

        def hash_report(report):
            nonlocal hashes
            value = semantic_hash(report)
            hashes += 1
            if change_at_verdict and hashes == 2:
                binary.write_bytes(changed)
            return value

        def build_argv(binary, parent, child, out, target):
            argv = command(binary, parent, child, out, target)
            if change_before_repeat and out is not None and out.parent.name == "repeat":
                Path(binary).write_bytes(changed)
            return argv

        with patch.dict(os.environ, JAVA_TRON_REVISION="a" * 40), patch.object(
                inputs.subprocess, "run", side_effect=processes), patch.object(
                gate, "assess", side_effect=inspect), patch.object(
                gate, "semantic_hash", side_effect=hash_report), patch.object(gate, "command", side_effect=build_argv):
            verdict = inputs.prepare(case.args, gate.run_strict)
        return verdict, calls, original, changed

    def bundle_case(self):
        # Reuse the existing bundle fixture and process double, not a live verifier.
        from test_checkpoint_bundle import BundleGateTest
        case = BundleGateTest("test_reexecute_only_from_both_exports_and_still_block")
        case.setUp()
        self.addCleanup(case.doCleanups)
        return case

    def test_bundle_same_length_changes_stop_at_all_five_native_returns(self):
        phases = ("preflight", "replay", "exports", "repeat-replay", "repeat-exports")
        for i, phase in enumerate(phases):
            with self.subTest(phase=phase):
                case = self.bundle_case()
                verdict, calls, old, new = self.bundle(case, change_after=phase)
                self.assert_identity_failure(verdict, phase, "after", old=old, new=new)
                self.assertEqual(calls, list(phases[:i + 1]))
                self.assertFalse(verdict.get("repeatMatched", False))
                if phase == "preflight":
                    self.assertFalse(case.args.out.exists())
                else:
                    self.assertEqual(json.loads((case.args.out / "verdict.json").read_bytes()), verdict)
                    self.assertTrue((case.args.out / "report.json").is_file())

    def test_bundle_refuses_wrong_binary_before_export_reopen(self):
        for replay_stage, export_stage, count in (("replay", "exports", 2), ("repeat-replay", "repeat-exports", 4)):
            with self.subTest(stage=export_stage):
                case = self.bundle_case()
                verdict, calls, old, new = self.bundle(case, change_before_exports=replay_stage)
                self.assert_identity_failure(verdict, export_stage, "before", old=old, new=new)
                self.assertEqual(len(calls), count)
                self.assertNotIn(export_stage, calls)
                self.assertTrue((case.args.out / "diff.json").is_file())

    def test_bundle_final_identity_failure_does_not_mark_repeat_matched(self):
        case = self.bundle_case()
        verdict, calls, old, new = self.bundle(case, change_at_verdict=True)
        self.assert_identity_failure(verdict, "verdict", "final", old=old, new=new)
        self.assertEqual(calls, ["preflight", "replay", "exports", "repeat-replay", "repeat-exports"])
        self.assertFalse(verdict["repeatMatched"])
        self.assertEqual(len(verdict["runs"]), 2)

    def test_bundle_refuses_change_between_clean_reopen_and_repeat_launch(self):
        case = self.bundle_case()
        verdict, calls, old, new = self.bundle(case, change_before_repeat=True)
        self.assert_identity_failure(verdict, "repeat-replay", "before", old=old, new=new)
        self.assertEqual(calls, ["preflight", "replay", "exports"])
        self.assertEqual(len(verdict["runs"]), 1)
        self.assertFalse(verdict["repeatMatched"])

    def test_bundle_recovery_uses_same_pin_in_both_views_and_preserves_old_failure(self):
        case = self.bundle_case()
        bad, calls, old, new = self.bundle(case, change_after="repeat-exports")
        self.assert_identity_failure(bad, "repeat-exports", "after", old=old, new=new)
        badout = case.args.out
        records = {p.relative_to(badout): p.read_bytes() for p in badout.rglob("*") if p.is_file()}
        case.args.out = case.base / "recovered"
        case.executions.clear()
        result, recovered_calls, _, _ = self.bundle(case)
        self.assertEqual(recovered_calls, calls)
        self.assertEqual((result["status"], result["stage"], result["repeatMatched"]), ("BLOCKED", "evidence", True))
        expected = hashlib.sha256(old).hexdigest()
        self.assertEqual(result["gotronSHA256"], expected)
        for name in ("preflight.json", "repeat/preflight.json"):
            self.assertEqual(json.loads((case.args.out / name).read_bytes())["gotronSHA256"], expected)
        self.assertEqual({p: (badout / p).read_bytes() for p in records}, records)
