"""Read a predeclared offline target, never select one from replay output."""
from collections import Counter
from dataclasses import dataclass
import gzip
import hashlib
import json
from pathlib import Path
import re

ROOT = Path(__file__).resolve().parents[2]
FIXTURE = ROOT / "test/differential/testdata/contract_block.json"
GENESIS = "00000000000000001ebf88508a03865c71d452e25f4d51194196a1d22b6653dc"
ARCHIVE_PIN = "15bcb6282ec482f133d3909f438f52d01e1e8201bab1d24ab1b41ad6b3547f36"
RULE_PIN = "ff82633a5d3dd0b09d985ee4476ea74e6ac7a1ee19f96c765fb74fedbe17f118"
TIPS = {
    "parent": dict(number=86495207, timestamp=1790157948000,
                   blockID="000000000527cfe7844fa0733a0b2b013a53ddce1c7297e5e541feced9960d15"),
    "child": dict(number=86495208, timestamp=1790157951000,
                  blockID="000000000527cfe8b6a608a53f567089b3792c7124280028ca61273a5c7a4eeb"),
}
SHA256 = re.compile(r"[0-9a-f]{64}")


def check(condition, message):
    if not condition:
        raise ValueError(message)


def require(obj, **fields):
    """Exact JSON types matter: True, 1 and 1.0 are not interchangeable."""
    check(isinstance(obj, dict), "expected object for " + ", ".join(fields))
    for key, want in fields.items():
        check(key in obj and json.dumps(obj[key], sort_keys=True) == json.dumps(want, sort_keys=True),
              f"missing or inconsistent {key}")


def digest(raw):
    return hashlib.sha256(raw).hexdigest()


def decode(raw):
    def unique(pairs):
        out = {}
        for key, value in pairs:
            check(key not in out, f"duplicate JSON key: {key}")
            out[key] = value
        return out
    return json.loads(raw, object_pairs_hook=unique)


@dataclass(frozen=True)
class Target:
    raw: bytes
    pin: str
    fixture: Path
    manifest: dict
    gaps: list
    energy_checks: list
    recipe_pin: str = ""

    @property
    def historical(self):
        return self.pin == ARCHIVE_PIN

    @property
    def tips(self):
        return {role: self.manifest[role] for role in ("parent", "child")}

    @property
    def identity(self):
        child = self.manifest["child"]
        return dict(targetSHA256=self.pin, profile=self.manifest["profile"],
                    blockID=child["blockID"], blockNumber=child["number"])


def companion(fixture, suffix, pin):
    # Pinned evidence, not a decoder for native state.
    with gzip.open(fixture.with_suffix(f".{suffix}.json.gz")) as stream:
        raw = stream.read((32 << 20) + 1)
    check(len(raw) <= 32 << 20 and digest(raw) == pin, f"{suffix} size or digest mismatch")
    return decode(raw)


_STORAGE_JSON_ESCAPES = str.maketrans({
    "&": r"\u0026", "<": r"\u003c", ">": r"\u003e",
    "\u2028": r"\u2028", "\u2029": r"\u2029",
})


def _encode_storage_obligation(tx, writes, invalid):
    check(writes is None or (
        isinstance(writes, dict) and all(
            isinstance(slots, dict) and slots and all(isinstance(value, str) for value in slots.values())
            for slots in writes.values()
        )
    ), invalid)
    # Match Go's json.Marshal: field order is txID, writes, map keys are
    # sorted, and valid Unicode is preserved except for its default escapes.
    row = json.dumps(dict(txID=tx, writes=writes), sort_keys=True, ensure_ascii=False, separators=(",", ":"))
    try:
        return row.translate(_STORAGE_JSON_ESCAPES).encode("utf-8")
    except UnicodeEncodeError:
        raise ValueError(invalid) from None


def _vm_receipt_result(tx, row, receipt, where):
    def need(condition, reason):
        check(condition, f"checkpoint VM outcome: {reason} {where}")

    need(isinstance(receipt, dict), "invalid receipt object")
    result = receipt.get("result", "")
    need(isinstance(result, str), "invalid receipt.result")
    if result == "":
        return result  # A native tx's block ret is not evidence of a VM result.
    need(result != "DEFAULT", "DEFAULT receipt.result")

    ret = tx.get("ret")
    need(isinstance(ret, list) and len(ret) == 1 and isinstance(ret[0], dict), "expected one block ret object")
    contract_ret = ret[0].get("contractRet")
    need(isinstance(contract_ret, str), "invalid contractRet")
    need(contract_ret == result, "contractRet disagrees with receipt.result")

    # TransactionInfo's overall enum is separate from the VM result and
    # from the block ret's other enum. The protocol spells success SUCESS.
    overall = row.get("result", "")
    need(isinstance(overall, str), "invalid TransactionInfo.result")
    need(overall in ("", "SUCESS") if result == "SUCCESS" else overall == "FAILED",
         "TransactionInfo.result contradicts receipt.result")
    return result


def _check_receipt_billing(row, receipt, where):
    # Field order is deliberate. Absent measurements are not implicit zero.
    resource_fields = ("net_usage", "net_fee", "energy_fee", "energy_usage", "origin_energy_usage",
                       "energy_usage_total", "energy_penalty_total")
    for obj, fields in ((row, ("fee",)), (receipt, resource_fields)):
        for field in fields:
            if field not in obj:
                continue
            value = obj[field]
            check(type(value) is int, f"checkpoint billing: {field} must be a JSON integer {where}")
            check(0 <= value <= (1 << 63) - 1,
                  f"checkpoint billing: {field} outside nonnegative int64 range {where}")


def obligations(fixture, source, target):
    """Compute required comparisons in body order independently of the Go report."""
    rows = companion(fixture, "receipts", target["receiptArchiveSHA256"])
    ids = target["txIDs"]
    check(isinstance(rows, list) and len(rows) == len(ids), "incomplete receipt archive")
    gaps, measured, outcomes = [], [], Counter()
    storage = dict(withWrites=0, empty=0, unknown=0, words=0)
    storage_rows = []
    first_failed_storage = None
    first_energy_excess = None
    height = target["child"]["number"]
    txs = source["block"]["transactions"]
    supplements = source.get("receipts", {})
    for i, (tx, row) in enumerate(zip(ids, rows)):
        require(row, id=tx, blockNumber=height, blockTimeStamp=target["child"]["timestamp"])
        receipt = row.get("receipt")
        where = f"at block {height} transaction {i}"
        result = _vm_receipt_result(txs[i], row, receipt, where)
        _check_receipt_billing(row, receipt, where)
        if not result:
            continue
        outcomes[result] += 1
        invalid = f"invalid storage supplement {where}"
        supplement = supplements.get(tx, {}) if isinstance(supplements, dict) else None
        check(isinstance(supplement, dict), invalid)
        writes = supplement.get("storageWrites")
        storage_rows.append(_encode_storage_obligation(tx, writes, invalid))
        if first_failed_storage is None and result != "SUCCESS" and writes:
            first_failed_storage = (i, result)
        if writes is None:
            gaps.append(tx + ":storage")
            storage["unknown"] += 1
        else:
            storage["withWrites" if writes else "empty"] += 1
            storage["words"] += sum(len(slots) for slots in writes.values())
        total, penalty = receipt.get("energy_usage_total"), receipt.get("energy_penalty_total")
        if penalty is not None:
            check(total is not None, f"checkpoint billing: energy_penalty_total requires energy_usage_total {where}")
            check(penalty <= total, f"checkpoint billing: energy_penalty_total exceeds energy_usage_total {where}")
        if total is not None and first_energy_excess is None:
            remaining = total
            for field in ("energy_usage", "origin_energy_usage"):
                if field not in receipt:
                    continue
                usage = receipt[field]
                if usage > remaining:
                    first_energy_excess = i
                    break
                remaining -= usage
        if total is None:
            gaps.append(tx + ":energy")
        if penalty is None:
            gaps.append(tx + ":energyPenaltyTotal")
        if total is not None and penalty is not None:
            measured.append(dict(txID=tx, vmTotal=total, receiptTotal=total,
                                 vmPenalty=penalty, receiptPenalty=penalty))
    vm = sum(outcomes.values())
    check(vm >= 208 and 0 < outcomes["SUCCESS"] < vm, "insufficient or one-sided VM cohort")
    # Keep earlier identity, receipt and write-shape diagnostics. Once
    # those checks pass, report the first contradiction in block order.
    if first_failed_storage is not None:
        position, result = first_failed_storage
        # Report protocol labels, not arbitrary input text used as a result.
        if result not in (
            "REVERT", "BAD_JUMP_DESTINATION", "OUT_OF_MEMORY", "PRECOMPILED_CONTRACT",
            "STACK_TOO_SMALL", "STACK_TOO_LARGE", "ILLEGAL_OPERATION", "STACK_OVERFLOW",
            "OUT_OF_ENERGY", "OUT_OF_TIME", "JVM_STACK_OVER_FLOW", "UNKNOWN", "TRANSFER_FAILED", "INVALID_CODE",
        ):
            result = "unrecognized"
        raise ValueError(f"nonempty committed storage contradicts failed VM result {result} "
                         f"at block {height} transaction {position}")
    storage["sha256"] = digest(b"[" + b",".join(storage_rows) + b"]")
    check(source.get("checkpointStorageSHA256") == storage["sha256"],
          f"storage commitment mismatch for fixture at block {height}")
    oracle = target.get("receiptOracle")
    declared = oracle.get("checkpointStorage") if isinstance(oracle, dict) else None
    check(isinstance(declared, dict) and declared.get("sha256") == storage["sha256"],
          f"storage commitment mismatch for target at block {height}")
    require(target, receiptOracle=dict(transactions=len(ids), vmResults=vm, outcomes=dict(outcomes),
                                       checkpointStorage=storage))
    # Do not mask the existing receipt and storage diagnostics.
    if first_energy_excess is not None:
        raise ValueError("checkpoint energy lower bound: known usage exceeds energy_usage_total "
                         f"at block {height} transaction {first_energy_excess}")
    return gaps, measured


def validate_selection(target, source, pin):
    child, parent = target["child"], target["parent"]
    for tip in (parent, child):
        check(type(tip["number"]) is int and tip["number"] > 0 and
              type(tip["timestamp"]) is int and tip["timestamp"] > 0 and
              SHA256.fullmatch(tip["blockID"]) and int(tip["blockID"][:16], 16) == tip["number"],
              "invalid target anchor")
    check(child["number"] == parent["number"] + 1 and child["timestamp"] > parent["timestamp"],
          "target requires consecutive tips")
    if child["number"] == TIPS["child"]["number"] or pin == ARCHIVE_PIN:
        check(pin == ARCHIVE_PIN, "original historical target is immutable")
        require(target, profile="archive-86495208", **TIPS)
        return
    require(target, profile="mainnet-v1", selection=source["checkpointSelection"])
    selection = target["selection"]
    require(selection, firstEligibleID=child["blockID"])
    check(all(type(selection[k]) is int for k in ("sourceHeight", "fromHeight", "throughHeight", "solidThrough"))
          and 0 < selection["sourceHeight"] < selection["fromHeight"] <= child["number"]
          <= selection["throughHeight"] <= selection["solidThrough"]
          and SHA256.fullmatch(selection["scanSHA256"]), "invalid solid selection interval or scan digest")


def load_target(path=None, pin=None, fixture=None):
    if path is None and pin is None and fixture is None:
        path, pin, fixture = FIXTURE.with_suffix(".target.json"), ARCHIVE_PIN, FIXTURE
    check(path and pin and fixture and SHA256.fullmatch(pin),
          "supply --target, --target-sha256 and --fixture together (independent lowercase SHA-256)")
    raw = Path(path).read_bytes()
    check(digest(raw) == pin, "target SHA-256 mismatch")
    target = decode(raw)
    fixture = Path(fixture).absolute()
    source_raw = fixture.read_bytes()
    require(target, schemaVersion=1, network="mainnet", genesisID=GENESIS, ruleSHA256=RULE_PIN,
            fixtureSHA256=digest(source_raw))
    source = decode(source_raw)
    require(source, schemaVersion=1, network="mainnet", receiptArchiveSHA256=target["receiptArchiveSHA256"])
    validate_selection(target, source, pin)
    require(source["parentHeader"], **target["parent"])
    block = source["block"]
    require(block, parentHash=target["parent"]["blockID"], txTrieRoot=target["txTrieRoot"], **target["child"])
    check(SHA256.fullmatch(target["txTrieRoot"]), "invalid transaction root")
    txs = block["transactions"]
    ids = [tx["txID"] for tx in txs]
    require(target, txIDs=ids)
    check(len(ids) >= 556 and len(ids) == len(set(ids)), "insufficient or duplicate transactions")
    for row in txs:
        check(digest(bytes.fromhex(row["rawDataHex"])) == row["txID"], "raw_data txID mismatch")
    # The native recent-transaction row commits to every ID in wire order.
    recent = json.dumps(dict(num=block["number"], transactionIds=ids), separators=(",", ":")).encode()
    require(target, recentSHA256=digest(recent))
    perms = target["transactionPermissions"]
    require(perms, transactions=len(ids), signatures=sum(len(tx["signatures"]) for tx in txs),
            multisigned=sum(len(tx["signatures"]) > 1 for tx in txs))
    check(perms["multisigned"] >= 1 and type(perms["active"]) is int and 0 <= perms["active"] <= len(ids),
          "invalid permission cohort")
    types = target["contractTypes"]
    check(isinstance(types, dict) and all(type(n) is int and n > 0 for n in types.values())
          and sum(types.values()) == len(ids) and all(name in types for name in
              ("TransferContract", "TransferAssetContract", "DelegateResourceContract",
               "UnDelegateResourceContract", "TriggerSmartContract")), "invalid contract type denominator")
    gaps, energy = obligations(fixture, source, target)
    require(target["receiptOracle"], vmResults=types["TriggerSmartContract"] + types.get("CreateSmartContract", 0))
    # Go additionally rebuilds the protobuf body, headers, root, raw contract
    # types, permission IDs and canonical manifest on every invocation.
    recipe = source.get("checkpointRecipeSHA256", "")
    if "checkpointRecipeSHA256" in source:
        check(isinstance(recipe, str) and SHA256.fullmatch(recipe), "invalid fixture recipe pin")
    return Target(raw, pin, fixture, target, gaps, energy, recipe)
