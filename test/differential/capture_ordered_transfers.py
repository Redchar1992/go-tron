#!/usr/bin/env python3
"""Rebuild the single- and two-signature liquid-only holdouts. Stages output outside testdata."""
import argparse
import csv
import gzip
import hashlib
import io
import json
import time
from collections import Counter
from pathlib import Path

from Crypto.Hash import keccak

from capture_contract_block import block_fixture, header_fixture
from capture_contract_corpus import base58_hex
from capture_contract_history import Capture, PRIMARY
from capture_holder_ledger import ROOT, TOKEN, first_day_rows, generate, lifetime_query
from capture_transfer_funding import address58, capture
from capture_transfer_window import corroborate

SINGLES = (9, 169, 213, 215, 225, 260, 297, 386, 424, 521, 523, 549)
DUAL = (55, 114, 156, 232, 400, 499, 555)
# First signed positions, per-owner call counts, distinct holders and signatures per transfer.
GROUPS = {
    "ordered": ((30, 254), [2, 27], 27, 1),
    "active": ((10, 32, 40, 41, 74, 315, 468), [2, 2, 2, 2, 2, 5, 2], 24, 1),
    "dual": ((DUAL[0],), [len(DUAL)], 8, 2),
    "singles": (SINGLES, [1]*len(SINGLES), 2*len(SINGLES), 1),
}
CONTRACT = base58_hex(TOKEN)


class PacedCapture(Capture):
    # Shared anonymous historical RPC has long cooldowns. Honor suspension
    # responses, back off for at least one minute and keep the attempt cap.
    retry_delay = 90

    def fetch_bytes(self, url, body):
        if url.startswith("https://api.trongrid.io/"):
            time.sleep(max(0, 61 - (time.monotonic() - self.last)))
        return super().fetch_bytes(url, body)


def destination(data):
    """The signed word contains 20 address bytes, optionally preceded by 41.
    Decode for lookup only. The original 68 bytes remain the VM input."""
    raw = bytes.fromhex(data)
    if (len(raw) != 68 or raw.hex() != data or raw[:4].hex() != "a9059cbb"
            or raw[4:15] != bytes(11) or raw[15] not in (0, 0x41)):
        raise ValueError("not a supported transfer address word")
    return "41" + raw[16:36].hex()


def select(block, *, group="ordered"):
    """Use signed call arguments only, never the ret or transfer receipt."""
    def call(tx):
        ops = tx["raw_data"]["contract"]
        if len(ops) != 1 or ops[0]["type"] != "TriggerSmartContract":
            return {}
        return ops[0]["parameter"]["value"]

    first, sizes, holder_count, signature_count = GROUPS[group]
    owners = [call(block["transactions"][i])["owner_address"] for i in first]
    calls, holders = [], set(owners)
    touches = Counter()
    for i, tx in enumerate(block["transactions"]):
        op = call(tx)
        owner = op.get("owner_address")
        if group == "singles":
            # Count even unselected transactions. An unrelated transfer
            # into a watched slot would defeat single-call isolation.
            for c in tx["raw_data"]["contract"]:
                payer = c.get("parameter", {}).get("value", {}).get("owner_address")
                if payer:
                    touches[payer] += 1
            if op.get("contract_address") == CONTRACT and op.get("data", "").startswith("a9059cbb"):
                touches[destination(op["data"])] += 1
        if owner not in owners:
            continue
        data = op["data"]
        recipient = destination(data)
        prefixed = ((group == "active" and i not in (468, 472))
                    or (group == "singles" and i == 215))
        signatures = [bytes.fromhex(s) for s in tx["signature"]]
        if (op["contract_address"] != CONTRACT or op.get("call_value")
                or tx["raw_data"]["contract"][0].get("Permission_id")
                or data[30:32] != ("41" if prefixed else "00")
                or op.get("call_token_value") or tx["raw_data"].get("data")
                or len(signatures) != signature_count or len(set(signatures)) != signature_count
                or any(len(s) != 65 for s in signatures) or tx["raw_data"]["fee_limit"] <= 0
                or hashlib.sha256(bytes.fromhex(tx["raw_data_hex"])).hexdigest() != tx["txID"]):
            raise ValueError(f"unexpected caller action at {i}")
        amount = int(data[72:], 16)
        if recipient in owners or amount == 0:
            raise ValueError("not a distinct positive transfer")
        holders.add(recipient)
        calls.append((i, tx["txID"], owner, recipient, amount))
    runs = [[i for i, _, src, _, _ in calls if src == a] for a in owners]
    if (len(holders) != holder_count or [len(run) for run in runs] != sizes
            or tuple(run[0] for run in runs) != first or (group == "dual" and tuple(runs[0]) != DUAL)):
        raise ValueError("incomplete signed sequences")
    if group == "singles" and any(touches[a] != 1 for a in holders):
        raise ValueError("another signed action touches an independent holder")
    return calls, holders


def slot(holder, mapping):
    key = bytes.fromhex(holder[2:]).rjust(32, b"\0") + mapping.to_bytes(32, "big")
    return keccak.new(digest_bits=256, data=key).hexdigest()


def word(value):
    return value.to_bytes(32, "big").hex()


def sha(data):
    return hashlib.sha256(data).hexdigest()


def attach(f, calls, manifest, body, funding):
    """Compute parent words by the prefix; post-write expectations by signed intent."""
    balances = {s["hex"]: int(s["opening"]) for s in manifest["holders"]}
    height = f["block"]["number"]
    for log in csv.DictReader(io.TextIOWrapper(io.BytesIO(body), encoding="ascii")):
        if int(log["height"]) >= height:
            break
        if int(log["timestampSeconds"]) < manifest["dayStart"]:
            continue
        src, dst, amount = "41"+log["from"], "41"+log["to"], int(log["rawAmount"])
        if src in balances:
            balances[src] -= amount
        if dst in balances:
            balances[dst] += amount
    accounts = f["prestate"]["accounts"]
    storage = accounts[CONTRACT]["storage"]
    for holder, amount in sorted(balances.items()):
        storage[slot(holder, 0)] = word(amount)
    for case in funding["cases"]:
        owner = case["owner"]
        accounts[owner] = {"balance": case["balances"][0]["balance"]}
        storage[slot(owner, 9)] = word(0)
    selected = set(f["scope"]["contractTxIDs"])
    for _, txid, src, dst, amount in calls:
        balances[src] -= amount
        balances[dst] += amount
        # No return, log or energy overlays: use the original complete receipt archive.
        writes = {slot(a, 0): word(balances[a]) for a in (src, dst)}
        f["receipts"][txid] = {"storageWrites": {CONTRACT: writes}}
        selected.add(txid)
    f["scope"]["contractTxIDs"] = [r["txID"] for r in f["block"]["transactions"] if r["txID"] in selected]


def index_control(cache, holder, day):
    # Same filter as the six closed first-day pages. An older account
    # must return earlier rows *and* continuation. Only a positive control,
    # never used as the holder's complete history.
    query = lifetime_query(address58(holder), day)
    page = cache.read(query)
    meta = page["meta"]
    if (page.get("success") is not True or len(page["data"]) != 5 or meta["page_size"] != 5
            or not (meta.get("fingerprint") or meta.get("links", {}).get("next"))):
        raise ValueError("missing historical index control")
    row = page["data"][0]
    if (row["block_timestamp"] >= day*1000 or row["to"] != address58(holder)
            or row["type"] != "Transfer" or row["token_info"]["address"] != TOKEN):
        raise ValueError("wrong earlier transfer")
    info = cache.request("index control receipt", PRIMARY+"/gettransactioninfobyid",
                         {"value": row["transaction_id"]})
    header = header_fixture(cache.request("index control header", PRIMARY+"/getblock",
                                          {"id_or_num": str(info["blockNumber"]), "detail": False}))
    if (info["id"] != row["transaction_id"] or row["block_timestamp"] != header["timestamp"]
            or info["blockTimeStamp"] != header["timestamp"] or info["receipt"]["result"] != "SUCCESS"):
        raise ValueError("historical index control not confirmed")
    return dict(query=query, pageSize=5, hasNext=True, first=row, info=info, header=header)


def bind_first_day_prefix(cache, manifest, target_ms):
    """Prove the opening independently of the target-day suffix."""
    day = manifest["dayStart"]
    for holder in manifest["holders"]:
        if "firstDay" not in holder:
            continue
        address = holder["address"]
        url = lifetime_query(address, day, before_ms=target_ms)
        rows = first_day_rows(cache.read(url), address, day)
        prior = [row for row in holder["firstDay"]["transfers"] if row["timestamp"] < target_ms]
        if rows != prior:
            raise ValueError("pre-target history differs from the complete day")
        holder["beforeTarget"] = dict(query=url, pageSize=len(rows), hasNext=False, transfers=rows)


def build(cache, out, *, group="ordered"):
    data = ROOT / "test/differential/testdata"
    f = json.loads((data / "contract_block.json").read_bytes())
    full = cache.request("signed target", PRIMARY + "/getblockbynum", {"num": f["block"]["number"]})
    if block_fixture(full) != f["block"]:
        raise ValueError("not the signed target")
    calls, holders = select(full, group=group)
    active = group == "active"
    overlap = group in ("active", "dual", "singles")
    name = "contract_block_" + group
    # Reuse the independently pinned, same-token, same-day non-transfer controls.
    shared = (data / "contract_block_liquid_holders.json").read_bytes()
    if sha(shared) != f["source"]["liquidHolderSHA256"]:
        raise ValueError("unbound event controls")
    manifest, body = generate(f, sorted(map(address58, holders)), 86483008, 86512008,
                              1500 if active else 5000, cache, allow_first_day=group != "dual",
                              controls=json.loads(shared), incoming_step=4500 if active else None)
    if group == "singles":
        bind_first_day_prefix(cache, manifest, f["block"]["timestamp"])
    out.mkdir(exist_ok=True, parents=True)
    if overlap:
        window = corroborate(cache, holders, f["block"], body)
        companion = out / (name + "_window.json.gz")
        companion.write_bytes(gzip.compress(window, mtime=0))
        manifest.update(windowEvidence=companion.name, windowSHA256=sha(window))
    ledger = out / (name + "_holders.json")
    ledger.write_text(json.dumps(manifest, indent=2)+"\n")
    ledger.with_suffix(".csv.gz").write_bytes(gzip.compress(body, mtime=0))
    recent = gzip.decompress((data / "contract_block.headers.json.gz").read_bytes())
    older = None
    guard_from = 86494958 if overlap else None
    if active:
        older = gzip.decompress((data / "contract_block.hash-history.json.gz").read_bytes())
    # Never shrink the independently covered blacklist interval to fit
    # a selected sender. Each preceding transfer must lie inside it.
    funding = capture(f, list(GROUPS[group][0]), cache, ledger,
                      recent=recent, older=older, preceding=True, guard_from=guard_from)
    # Bind the header companions instead of duplicating thousands of headers.
    del funding["headers"]
    funding["headerEvidenceSHA256"] = sha(recent)
    if active:
        funding["hashHistorySHA256"] = sha(older)
        # The same filter and UTC day are covered by the ordered
        # companion's independently receipt-backed account-index control.
    elif group == "ordered":
        funding["indexControl"] = index_control(cache, funding["cases"][0]["owner"], manifest["dayStart"])
    path = out / (name + ".json")
    path.write_text(json.dumps(funding, indent=2, sort_keys=True)+"\n")
    f["source"].update({group+"Funding": path.name, group+"SHA256": sha(path.read_bytes()),
                        group+"HolderEvidence": ledger.name, group+"HolderSHA256": sha(ledger.read_bytes())})
    attach(f, calls, manifest, body, funding)
    f["source"]["note"] = ("Scoped history, not a native checkpoint. Opening balances are from UTC closes "
        "or closed first-day activity indexes reconciled to logs and closing balances. Transfer writes follow "
        "signed intent. Repeated callers can afford cumulative full wire, multisignature and energy costs from liquid TRX. "
        "Native resource stocks, payer splits and complete execution are not certified.")
    (out / "contract_block.json").write_text(json.dumps(f, indent=2)+"\n")
    print(len(calls), "ordered transfers;", len(holders), "holders;", manifest["rows"], "unique log positions")


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--cache-dir", type=Path, default=ROOT / ".cache/ordered-transfers/raw")
    p.add_argument("--out-dir", type=Path, default=ROOT / ".cache/ordered-transfers")
    p.add_argument("--fetch", action="store_true")
    cohorts = p.add_mutually_exclusive_group()
    cohorts.add_argument("--active", dest="group", action="store_const", const="active",
                         help="seven high-activity callers and SQD overlap")
    cohorts.add_argument("--dual", dest="group", action="store_const", const="dual",
                         help="seven two-signature transfers from one payer")
    cohorts.add_argument("--singles", dest="group", action="store_const", const="singles",
                         help="independent one-action senders with preceding evidence")
    p.set_defaults(group="ordered")
    args = p.parse_args()
    build(PacedCapture(args.cache_dir, args.fetch), args.out_dir, group=args.group)
