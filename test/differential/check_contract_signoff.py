"""G0 machine gate: run a fresh native replay, never certify a supplied report."""
import hashlib
import json
from pathlib import Path

from check_checkpoint_inputs import (
    ENV, ERRORS, GotronIdentityError, check_inventory, command, main, run_gotron, verify_gotron,
)
from checkpoint_diff import check_comparison, compare_transactions, repeat_difference, semantic_hash
from checkpoint_target import SHA256, TIPS, check, companion, decode, load_target, require

OUT_OF_SCOPE = "DPoS election history and state changes outside the observed Go read/write set"
FEE_DELTAS = {"BURN_TRX_AMOUNT": 107_149_400, "TOTAL_TRANSACTION_COST": 19_692_000,
              "TOTAL_CREATE_ACCOUNT_COST": 400_000}


def check_historical_energy(report, target):
    parent = report["energyParent"]
    require(parent, checked=62, grantFloorsMatched=62, clockPredictionsMatched=62)
    accounts = parent["accounts"]
    payers = report["energyActivity"]["payers"]
    parent_slot = TIPS["parent"]["timestamp"] // 3000
    require(report["energyActivity"], parentSlot=parent_slot)
    source = target.fixture.read_bytes()
    check(hashlib.sha256(source).hexdigest() == target.manifest["fixtureSHA256"], "fixture changed")
    cohort = companion(target.fixture, "energy-activity", decode(source)["energyActivitySHA256"])["accounts"]
    check(len(cohort) == len(accounts) == len(payers) == 62, "incomplete parent energy accounts")
    for ref, payer, account in zip(cohort, payers, accounts):
        require(payer, address=ref["owner"], index=ref["index"])
        require(account, address=ref["owner"], clockMatched=True)
        for key in ("acquiredV2Sun", "storedUsage", "lastSlot", "rawWindow", "recoveredUsage"):
            check(type(account[key]) is int and account[key] >= 0, f"missing or invalid {key}")
        check(type(account["optimized"]) is bool, "missing energy window units")
        last, recall = account["lastSlot"], payer.get("lastRecallSlot", 0)
        check(last == recall if recall else last <= parent_slot - 28800, "unverified parent clock")
        check(account["acquiredV2Sun"] >= payer["grantSun"] > 0, "unfunded parent energy grant")


def check_fees(rows, historical):
    check(len(rows) == 3 and {r["property"] for r in rows} == FEE_DELTAS.keys(),
          "missing or duplicate fee stock")
    for row in rows:
        for key in ("parentSun", "goChildSun", "nativeChildSun"):
            check(type(row[key]) is int and 0 <= row[key] < 2**63, f"bad {key}")
        require(row, goChildSun=row["nativeChildSun"])
        # The archive constrains the fee contribution, not other potential TRX burns.
        name = row["property"]
        delta = row["goChildSun"] - row["parentSun"]
        check(delta >= 0, f"decreasing fee stock: {name}")
        if historical:
            check(delta >= FEE_DELTAS[name] if name == "BURN_TRX_AMOUNT" else delta == FEE_DELTAS[name],
                  f"wrong fee delta: {name}")


def assess(report, probe, target=None):
    """Check necessary counts and independent obligations, including omissions."""
    target = target or load_target()
    check_inventory(probe, target)
    tips, gaps = target.tips, target.gaps
    n = len(target.manifest["txIDs"])
    vm = target.manifest["receiptOracle"]["vmResults"]
    height = tips["child"]["number"]
    require(report, targetSHA256=target.pin, blockNumber=height, blockID=tips["child"]["blockID"],
            parentID=tips["parent"]["blockID"], rootMatched=True, parentLinked=True,
            preStateAnchorMatched=True, nativeHeaderAdmission=True,
            blockTransactions=n, acceptedTransactions=n, billsChecked=n, billsMatched=n,
            contractTxs=vm, checked=vm, matched=vm,
            receiptOracle=probe["receiptOracle"], readSetScope="Go-observed path of the applied block",
            notVerified=[OUT_OF_SCOPE], unverified=len(gaps))
    for field, expected in (("skippedContractTxIDs", []), ("divergences", []), ("unverifiedFields", gaps)):
        check(report.get(field, []) == expected, f"inconsistent {field}")
    settlement = report["settlement"]
    require(settlement, transactionPermissions=probe["transactionPermissions"])
    require(settlement["rewards"], candidates=probe["parent"]["witnesses"])
    solid = settlement["statistics"]["solidHeight"]
    check(type(solid) is int and 0 < solid <= height, "invalid settlement solid height")
    require(report["transactionIndex"], posted=n, childRowsChecked=n+1, childRowsMatched=n+1,
            recentSlot=f"{height & 0xffff:04x}", recentSHA256=probe["recentSHA256"])
    keys, reads = report["childKeysRequired"], report["parentReadKeys"]
    check(type(keys) is int and type(reads) is int and keys >= reads > 0 and keys >= n + 1 + 3,
          "incomplete child key union")
    require(report, childKeysChecked=keys, childKeysMatched=keys)
    check_fees(report["nativeFeeCounters"], target.historical)
    # omitempty is valid only when every expected measurement is missing;
    # those rows still block acceptance via the exact gap list.
    if target.energy_checks or "vmEnergyChecks" in report:
        require(report, vmEnergyChecks=target.energy_checks)
    if target.historical:
        require(report, parentRotationRowMatched=True, recallClocksChecked=5, recallClocksMatched=5)
        require(report["headerAdmission"], taposMatched=556, distinctReferences=27,
                signatureMatchesDeclaredWitness=True)
        require(settlement, productionWindowsMatched=True)
        require(settlement["hashHistory"], writtenID=TIPS["parent"]["blockID"],
                parentRowsMatched=8191, goChildRowsMatched=8191)
        require(settlement["statistics"], solidHeight=86495190)
        check(reads >= 8191 and keys >= 8191 + 557, "incomplete historical key union")
        check_historical_energy(report, target)
    else:
        if "headerAdmission" in report:
            require(report["headerAdmission"], taposMatched=n, distinctReferences=target.manifest["distinctReferences"])
        if "hashHistory" in settlement:
            require(settlement["hashHistory"], writtenID=tips["parent"]["blockID"])
    if gaps:
        return {"status": "BLOCKED", "stage": "evidence", "reason": "unverified VM fields",
                "unverified": len(gaps), "unknownStorage": probe["receiptOracle"]["checkpointStorage"]["unknown"]}
    if not target.historical:
        # The v1 target binds the sample, not the Java execution/handoff.
        # Never equate operator-supplied storage annotations with a verified trace.
        return {"status": "BLOCKED", "stage": "evidence",
                "reason": "independent selection, handoff and Java trace comparison required for new targets"}
    if not all(probe["declaredVersions"][key] for key in ("JAVA_TRON_REVISION", "CHECKPOINT_EXPORTER_REVISION")):
        return {"status": "BLOCKED", "stage": "evidence", "reason": "missing operator source revisions"}
    return {"status": "PASS", "stage": "machine-checks"}


def check_exports(binary, out, report, probe, target, *, gotron_pin):
    # Reopen both exports using the native reader (digest, tip, index, permissions,
    # full witness range). A filename alone is not a proof of a complete path.
    exports = []
    for role in target.tips:
        path = Path(report[role + "ReadSet"])
        suffix = ".readset.json.gz"
        check(path.parent == out / "inputs" and not path.parent.is_symlink() and path.is_file() and not path.is_symlink()
              and path.name.endswith(suffix) and SHA256.fullmatch(path.name.removesuffix(suffix)),
              f"missing or foreign {role} read set")
        exports.append(path)
    result = run_gotron(command(binary, *exports, None, target) + ["--contract-preflight"],
                        gotron_pin, env=ENV, capture_output=True, timeout=180)
    check(result.returncode == 0, "export verification failed: " + result.stderr.decode(errors="replace"))
    verified = decode(result.stdout)
    check_inventory(verified, target)
    for key in ("transactionPermissions", "receiptOracle", "recentSHA256", "evidenceGaps"):
        require(verified, **{key: probe[key]})
    for role, path in zip(target.tips, exports):
        source = probe[role]
        require(verified[role], format="readset", witnesses=source["witnesses"],
                readSetSHA256=path.name[:64], observedSHA256=path.name[:64])
        if source["format"] == "readset":
            require(verified[role], observedSHA256=source["observedSHA256"])
    verified["gotronSHA256"] = gotron_pin
    return exports, verified


def record_comparison(directory, target, evidence, proof, raw, code, attempt):
    record = dict(input="readset" if attempt else "leveldb", exitCode=code,
                  reportSHA256=hashlib.sha256(raw).hexdigest())
    proof["runs"].append(record)
    if not raw:
        return None
    # gotron emits partial reports on rejection. Preserve first differences
    # even when it exits nonzero or the aggregate counts are invalid.
    report = decode(raw)
    with (directory / "stderr.log").open("rb") as stream:
        diagnostic = stream.read(2048).decode(errors="replace").strip()
    diff = compare_transactions(report, target, evidence, code, diagnostic)
    payload = (json.dumps(diff, indent=2) + "\n").encode()
    (directory / "diff.json").write_bytes(payload)
    record.update(summary=diff["summary"], diffSHA256=hashlib.sha256(payload).hexdigest())
    if diff["firstDifference"]:
        proof["firstDifference"] = diff["firstDifference"]
    if not code:
        check_comparison(diff)
    return report


def run_strict(args, out, probe, target=None, evidence=None):
    target = target or load_target()
    if evidence is not None:
        check(not target.historical and target.recipe_pin, "bundle cannot replace the historical gate")
        require(probe, bundle=evidence.identity, recipeSHA256=target.recipe_pin)
    else:
        check(not target.recipe_pin, "recipe-bound replay requires fresh bundle verification")
    out.mkdir(mode=0o700)  # no parents, exist_ok=False; never reuse stale results
    (out / "target.json").write_bytes(target.raw)
    (out / "preflight.json").write_text(json.dumps(probe, indent=2) + "\n")
    report_file = out / "report.json"
    gotron_pin = probe.get("gotronSHA256")
    stage = "replay"
    exit_code = None
    proof = {}
    try:
        if evidence:
            evidence.check_pair()
            (out / "bundle.json").write_bytes(evidence.manifest)
            proof = dict(bundle=evidence.identity, runs=[], repeatMatched=False)
        argv, directory, source = args, out, probe
        for attempt in range(2 if evidence else 1):
            prefix = "repeat-" if attempt else ""
            stage = prefix + "replay"
            with (directory / "report.json").open("xb") as stdout, (directory / "stderr.log").open("xb") as stderr:
                completed = run_gotron(argv, gotron_pin, env=ENV, stdout=stdout, stderr=stderr, timeout=600)
            code = completed.returncode
            if not attempt:
                exit_code = code
            raw = (directory / "report.json").read_bytes()
            if evidence:
                if not attempt:
                    evidence.check_pair()
                stage = prefix + "comparison"
                report = record_comparison(directory, target, evidence, proof, raw, code, attempt)
            stage = prefix + "replay"
            check(code == 0, f"replay exited {code}; see {directory / 'stderr.log'}")
            stage = prefix + "report"
            if not evidence:
                report = decode(raw)
            verdict = assess(report, probe, target)
            stage = prefix + "exports"
            exports, reopened = check_exports(args[0], directory, report, source, target, gotron_pin=gotron_pin)
            verdict.update(accepted=report["acceptedTransactions"], billsMatched=report["billsMatched"],
                           vmMatched=report["matched"], childKeysMatched=report["childKeysMatched"])
            if not evidence:
                break
            record = proof["runs"][-1]
            record["semanticSHA256"] = semantic_hash(report)
            if not attempt:
                first = report
                # The second process receives only the two newly exported
                # content-addressed read sets, never the LevelDB paths.
                stage = "repeat-prepare"
                directory = out / "repeat"
                directory.mkdir(mode=0o700)
                source = reopened
                (directory / "preflight.json").write_text(json.dumps(source, indent=2) + "\n")
                argv = command(args[0], *exports, directory / "inputs", target)
            else:
                stage = "repeat-comparison"
                if record["semanticSHA256"] != proof["runs"][0]["semanticSHA256"]:
                    proof["firstDifference"] = repeat_difference(first, report)
                require(record, **{k: proof["runs"][0][k] for k in ("semanticSHA256", "diffSHA256")})
                # Control data and a self-consistent archive are not proof
                # of source independence or of actual solid-chain selection.
                if not target.gaps:
                    verdict.update(status="BLOCKED", stage="evidence",
                                   reason="independent source, finality and real capture review required")
        stage = "verdict"
        verify_gotron(args[0], gotron_pin, "final")
        if evidence:
            proof["repeatMatched"] = True
    except ERRORS as exc:
        verdict = {"status": "FAIL", "stage": stage, "reason": str(exc)}
        if isinstance(exc, GotronIdentityError):
            verdict["gotronIdentityFailure"] = exc.detail
            if stage == "replay":
                exit_code = exc.detail.get("processExitCode")
    verdict.update(proof)
    verdict.update(target.identity)
    if isinstance(gotron_pin, str) and SHA256.fullmatch(gotron_pin):
        verdict["gotronSHA256"] = gotron_pin
    verdict["output"] = str(out)
    verdict["replayExitCode"] = exit_code
    if report_file.is_file():
        verdict["reportSHA256"] = hashlib.sha256(report_file.read_bytes()).hexdigest()
    (out / "verdict.json").write_text(json.dumps(verdict, indent=2) + "\n")
    return verdict


if __name__ == "__main__":
    raise SystemExit(main(run_strict))
