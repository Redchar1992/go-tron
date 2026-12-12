#!/usr/bin/env python3
"""Project the 62 shared-recipient USDT sweeps for the *strict* receipt oracle.

The additional storage assertions apply to a native replay. Never put modeled
balances, capacity, blacklist bits, or new transaction IDs in the ordinary scope.
"""
import argparse
from collections import Counter
import csv
import gzip
import io
import json
from pathlib import Path
from urllib.parse import urlencode

from capture_contract_block import block_fixture
from capture_contract_history import BLACKLIST, CONTROL, CONTROL_TX, PRIMARY, SECONDARY
from capture_holder_ledger import COLUMNS, ROOT, TOKEN, generate, transfer_pages
from capture_internal_actions import pages, stream
from capture_ordered_transfers import CONTRACT, PacedCapture, destination, sha, slot, word
from capture_transfer_funding import address58
from capture_transfer_window import corroborate


def select(block):
    """Select from signed intent alone; the Go verifier independently decodes raw_data."""
    by_receiver = Counter()
    touches = Counter()
    transfers = []
    for i, tx in enumerate(block["transactions"]):
        raw = tx["raw_data"]
        if len(raw["contract"]) != 1:
            raise ValueError("not a single operation")
        op = raw["contract"][0]
        v = op["parameter"]["value"]
        for key in ("owner_address", "receiver_address", "to_address", "account_address"):
            if key in v:
                touches[v[key]] += 1
        if (op["type"] != "TriggerSmartContract" or v["contract_address"] != CONTRACT
                or not v["data"].startswith("a9059cbb")):
            continue
        to = destination(v["data"])
        by_receiver[to] += 1
        touches[to] += 1
        transfers.append((i, to))
    targets = [k for k, n in by_receiver.items() if n == 62]
    if len(targets) != 1 or touches[targets[0]] != 62:
        raise ValueError("ambiguous or non-isolated sweep receiver")
    result, holders, ids = [], set(targets), set()
    for i, to in transfers:
        if to != targets[0]:
            continue
        tx = block["transactions"][i]
        wire = bytes.fromhex(tx["raw_data_hex"])
        raw = tx["raw_data"]
        op = raw["contract"][0]
        v = op["parameter"]["value"]
        owner, data = v["owner_address"], v["data"]
        amount = int(data[72:], 16)
        signatures = tx.get("signature", [])
        if (owner in holders or touches[owner] != 1 or len(owner) != 42 or not owner.startswith("41")
                or not wire or sha(wire) != tx["txID"] or tx["txID"] in ids
                or len(signatures) != 1 or len(bytes.fromhex(signatures[0])) != 65
                or raw.get("fee_limit") != 50_000_000 or raw.get("data") or op.get("Permission_id")
                or any(v.get(k) for k in ("call_value", "call_token_value", "token_id"))
                or data[8:32] != "0"*24 or not amount):
            raise ValueError(f"{i}: altered sweep or additional holder activity")
        ids.add(tx["txID"])
        holders.add(owner)
        result.append((i, tx["txID"], owner, to, amount))
    return result, holders


def project(calls, opening, day, height, csv_body):
    """Read only the day's prefix. During the block the signed intents are the sole input."""
    balances = dict(opening)

    def move(sender, receiver, amount):
        if not 0 <= amount < 1 << 256:
            raise ValueError("invalid quantity")
        if sender in balances:
            balances[sender] -= amount
        if receiver in balances:
            balances[receiver] += amount
        for a in (sender, receiver):
            if a in balances and not 0 <= balances[a] < 1 << 256:
                raise ValueError("sweep balance outside uint256")

    rows = csv.reader(io.TextIOWrapper(io.BytesIO(csv_body), encoding="ascii"))
    if next(rows, None) != COLUMNS:
        raise ValueError("wrong ledger schema")
    for row in rows:
        if int(row[0]) >= height:
            break
        if int(row[1]) >= day:
            move("41"+row[6], "41"+row[7], int(row[8]))
    parent, writes = dict(balances), {}
    for _, tid, sender, receiver, amount in calls:
        if sender not in balances or receiver not in balances or tid in writes:
            raise ValueError("unknown balance or duplicate sweep")
        move(sender, receiver, amount)
        words = {slot(a, 0): word(balances[a]) for a in (sender, receiver)}
        writes[tid] = dict(storageWrites={CONTRACT: words})
    return parent, writes


def guard_url(holder):
    return BLACKLIST + "?" + urlencode(dict(tokenAddress=TOKEN, blackAddress=holder,
                                           sort=2, direction=1, start=0, limit=20))


def backing(cache, native, calls):
    """Bind the signed pre-window block and the separate account used to bound density."""
    height = native["block_header"]["raw_data"]["number"]
    grant = height-7
    block = block_fixture(cache.request("grant block", PRIMARY+"/getblockbynum", dict(num=grant)))
    earlier, = stream(cache, grant, grant)
    if block["number"] != grant or block["blockID"] != earlier["header"]["hash"]:
        raise ValueError("foreign grant history")
    internals = dict(sqd=earlier, pages=pages(cache, grant))
    ctrl = native["transactions"][538]["raw_data"]["contract"][0]["parameter"]["value"]["owner_address"]
    if ctrl in {x[2] for x in calls}:
        raise ValueError("calibration is not independent")
    births = []
    for ep in (PRIMARY, SECONDARY):
        # Only the creation timestamp, not a live resource or balance, survives projection.
        raw = cache.request("creation observation", ep+"/getaccount", dict(address=ctrl))
        if raw.get("address") != ctrl or raw.get("type", "Normal") != "Normal" or not raw.get("create_time"):
            raise ValueError("missing normal-account creation time")
        births.append(dict(source=ep, address=ctrl, created=raw["create_time"]))
    if births[0]["created"] != births[1]["created"]:
        raise ValueError("contradictory creation times")
    guards = []
    for a in [CONTROL]+[address58(x[2]) for x in calls]:
        url = guard_url(a)
        r = cache.request("membership history", url)
        if a == CONTROL:
            if r["total"] != 1 or CONTROL_TX not in json.dumps(r["data"]):
                raise ValueError("historical blacklist positive not found")
        elif r.get("total") != 0 or r.get("data") != []:
            raise ValueError("unknown or nonempty blacklist history")
        guards.append(dict(holder=a, query=url, response=r))
    return dict(schemaVersion=1, block=block, actions=internals, births=births, guards=guards)


def build(cache, out):
    d = ROOT / "test/differential/testdata"
    f = json.loads((d/"contract_block.json").read_bytes())
    height = f["block"]["number"]
    native = cache.request("signed target", PRIMARY+"/getblockbynum", dict(num=height))
    if block_fixture(native) != f["block"] or height != 86495208:
        raise ValueError("wrong target")
    calls, holders = select(native)
    if set(f["scope"]["contractTxIDs"]) & {x[1] for x in calls}:
        raise ValueError("do not double-count sweep transactions")
    evidence = backing(cache, native, calls)
    controls = (d/"contract_block_liquid_holders.json").read_bytes()
    if sha(controls) != f["source"]["liquidHolderSHA256"]:
        raise ValueError("unbound same-day non-transfer controls")
    ledger, body = generate(f, sorted(map(address58, holders)), 86483008, 86512008, 1000, cache,
                            controls=json.loads(controls))
    # A separate pair of closed filters ends at the parent even though the
    # regular 1,000-block page spans both sides of the target.
    tail, _, _ = transfer_pages(cache, CONTRACT[2:], {a[2:] for a in holders},
                                height-200, height-1, 200, 200)
    before = [[str(x) for x in row] for _, row in sorted(tail.items())]
    full = csv.reader(io.TextIOWrapper(io.BytesIO(body), encoding="ascii"))
    next(full)
    if not before or before != [r for r in full if height-200 <= int(r[0]) < height]:
        raise ValueError("independent prefix does not match")
    opening = {s["hex"]: int(s["opening"]) for s in ledger["holders"]}
    parent, writes = project(calls, opening, ledger["dayStart"], height, body)
    for s in ledger["holders"]:
        s["parent"] = str(parent[s["hex"]])
    for tid, claim in writes.items():
        if tid in f["receipts"] and f["receipts"][tid] != claim:
            raise ValueError("conflicting existing expectation")
        f["receipts"][tid] = claim

    # Commit every VM position, even unknown (null) and confirmed empty
    # ({}) deltas. The strict oracle reproduces this from the raw receipt archive.
    order = [t["txID"] for t in native["transactions"]
             if t["raw_data"]["contract"][0]["type"] in ("TriggerSmartContract", "CreateSmartContract")]
    checks = [dict(txID=tid, writes=f["receipts"].get(tid, {}).get("storageWrites")) for tid in order]
    f["checkpointStorageSHA256"] = sha(json.dumps(checks, separators=(",", ":"), sort_keys=True).encode())

    archive = corroborate(cache, holders, f["block"], body)
    out.mkdir(exist_ok=True, parents=True)
    name = "contract_block_sweeps"
    window = out/(name+"_window.json.gz")
    window.write_bytes(gzip.compress(archive, mtime=0))
    ledger.update(windowEvidence=window.name, windowSHA256=sha(archive))
    manifest = out/(name+"_holders.json")
    manifest.write_text(json.dumps(ledger, indent=2)+"\n")
    manifest.with_suffix(".csv.gz").write_bytes(gzip.compress(body, mtime=0))
    payload = json.dumps(evidence, separators=(",", ":"), sort_keys=True).encode()
    proof = out/(name+".json.gz")
    proof.write_bytes(gzip.compress(payload, mtime=0))
    f["source"].update(sweepHolderEvidence=manifest.name, sweepHolderSHA256=sha(manifest.read_bytes()),
                       sweepEvidence=proof.name, sweepSHA256=sha(payload))
    (out/"contract_block.json").write_text(json.dumps(f, indent=2)+"\n")
    print(f"{len(calls)} unscoped sweeps, {len(holders)} balances, {ledger['rows']} ordered events")


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--cache-dir", type=Path, default=ROOT/".cache/sweeps/raw")
    p.add_argument("--out-dir", type=Path, default=ROOT/".cache/sweeps")
    p.add_argument("--fetch", action="store_true")
    opt = p.parse_args()
    build(PacedCapture(opt.cache_dir, opt.fetch), opt.out_dir)
