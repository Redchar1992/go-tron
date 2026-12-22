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


def obligations(fixture, source, target):
    """Compute required comparisons in body order independently of the Go report."""
    rows = companion(fixture, "receipts", target["receiptArchiveSHA256"])
    ids = target["txIDs"]
    check(isinstance(rows, list) and len(rows) == len(ids), "incomplete receipt archive")
    gaps, measured, outcomes = [], [], Counter()
    storage = dict(withWrites=0, empty=0, unknown=0, words=0, sha256=source["checkpointStorageSHA256"])
    for tx, row in zip(ids, rows):
        require(row, id=tx, blockNumber=target["child"]["number"], blockTimeStamp=target["child"]["timestamp"])
        receipt = row["receipt"]
        check(isinstance(receipt, dict), f"missing receipt for {tx}")
        if not receipt.get("result"):
            continue
        outcomes[receipt["result"]] += 1
        writes = source.get("receipts", {}).get(tx, {}).get("storageWrites")
        if writes is None:
            gaps.append(tx + ":storage")
            storage["unknown"] += 1
        else:
            check(isinstance(writes, dict), "invalid storage supplement")
            storage["withWrites" if writes else "empty"] += 1
            storage["words"] += sum(len(slots) for slots in writes.values())
        total, penalty = receipt.get("energy_usage_total"), receipt.get("energy_penalty_total")
        if total is None:
            gaps.append(tx + ":energy")
        if penalty is None:
            gaps.append(tx + ":energyPenaltyTotal")
        if total is not None and penalty is not None:
            check(type(total) is int and type(penalty) is int and 0 <= penalty <= total, "invalid energy")
            measured.append(dict(txID=tx, vmTotal=total, receiptTotal=total,
                                 vmPenalty=penalty, receiptPenalty=penalty))
    vm = sum(outcomes.values())
    check(vm >= 208 and 0 < outcomes["SUCCESS"] < vm, "insufficient or one-sided VM cohort")
    require(target, receiptOracle=dict(transactions=len(ids), vmResults=vm, outcomes=dict(outcomes),
                                       checkpointStorage=storage))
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
