#!/usr/bin/env python3
"""Rebuild the two ordered liquid-only holdouts. Stages output outside testdata."""
import argparse
import csv
import gzip
import hashlib
import io
import json
import time
from pathlib import Path

from Crypto.Hash import keccak

from capture_contract_block import block_fixture, header_fixture
from capture_contract_corpus import base58_hex
from capture_contract_history import Capture, PRIMARY
from capture_holder_ledger import ROOT, TOKEN, generate, lifetime_query
from capture_transfer_funding import address58, capture

FIRST = (30, 254)
NAME = "contract_block_ordered"
CONTRACT = base58_hex(TOKEN)


class PacedCapture(Capture):
    # Shared anonymous historical RPC has long cooldowns. Honor suspension
    # responses, back off for at least one minute and keep the attempt cap.
    retry_delay = 90

    def fetch_bytes(self, url, body):
        if url.startswith("https://api.trongrid.io/"):
            time.sleep(max(0, 61 - (time.monotonic() - self.last)))
        return super().fetch_bytes(url, body)


def select(block):
    """Use signed call arguments only, never the ret or transfer receipt."""
    def call(tx):
        ops = tx["raw_data"]["contract"]
        if len(ops) != 1 or ops[0]["type"] != "TriggerSmartContract":
            return {}
        return ops[0]["parameter"]["value"]

    owners = [call(block["transactions"][i])["owner_address"] for i in FIRST]
    calls, holders = [], set(owners)
    for i, tx in enumerate(block["transactions"]):
        op = call(tx)
        owner = op.get("owner_address")
        if owner not in owners:
            continue
        data = op["data"]
        if (op["contract_address"] != CONTRACT or len(data) != 136
                or not data.startswith("a9059cbb" + "0"*24) or op.get("call_value")
                or op.get("call_token_value") or tx["raw_data"].get("data")
                or len(tx["signature"]) != 1 or tx["raw_data"]["fee_limit"] <= 0
                or hashlib.sha256(bytes.fromhex(tx["raw_data_hex"])).hexdigest() != tx["txID"]):
            raise ValueError(f"unexpected caller action at {i}")
        recipient, amount = "41" + data[32:72], int(data[72:], 16)
        if recipient in owners or amount == 0:
            raise ValueError("not a distinct positive transfer")
        holders.add(recipient)
        calls.append((i, tx["txID"], owner, recipient, amount))
    if len(holders) != 27 or [sum(c[2] == a for c in calls) for a in owners] != [2, 27]:
        raise ValueError("incomplete signed sequences")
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
    for log in csv.DictReader(io.StringIO(body.decode("ascii"))):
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


def build(cache, out):
    data = ROOT / "test/differential/testdata"
    f = json.loads((data / "contract_block.json").read_bytes())
    full = cache.request("signed target", PRIMARY + "/getblockbynum", {"num": f["block"]["number"]})
    if block_fixture(full) != f["block"]:
        raise ValueError("not the signed target")
    calls, holders = select(full)
    # Reuse the independently pinned, same-token, same-day non-transfer controls.
    shared = (data / "contract_block_liquid_holders.json").read_bytes()
    if sha(shared) != f["source"]["liquidHolderSHA256"]:
        raise ValueError("unbound event controls")
    manifest, body = generate(f, sorted(map(address58, holders)), 86483008, 86512008, 5000,
                              cache, allow_first_day=True, controls=json.loads(shared))
    out.mkdir(exist_ok=True, parents=True)
    ledger = out / (NAME + "_holders.json")
    ledger.write_text(json.dumps(manifest, indent=2)+"\n")
    ledger.with_suffix(".csv.gz").write_bytes(gzip.compress(body, mtime=0))
    recent = gzip.decompress((data / "contract_block.headers.json.gz").read_bytes())
    funding = capture(f, list(FIRST), cache, ledger, recent=recent, preceding=True)
    # The signed TAPOS companion already carries every last-change header.
    del funding["headers"]
    funding["headerEvidenceSHA256"] = sha(recent)
    funding["indexControl"] = index_control(cache, funding["cases"][0]["owner"], manifest["dayStart"])
    path = out / (NAME + ".json")
    path.write_text(json.dumps(funding, indent=2, sort_keys=True)+"\n")
    f["source"].update(orderedFunding=path.name, orderedSHA256=sha(path.read_bytes()),
                       orderedHolderEvidence=ledger.name, orderedHolderSHA256=sha(ledger.read_bytes()))
    attach(f, calls, manifest, body, funding)
    f["source"]["note"] = ("Scoped history, not a native checkpoint. Opening balances are from UTC closes "
        "or closed first-day activity indexes reconciled to logs and closing balances. Transfer writes follow "
        "signed intent. Repeated callers can afford cumulative full wire and energy costs from liquid TRX. "
        "Native resource stocks, payer splits and complete execution are not certified.")
    (out / "contract_block.json").write_text(json.dumps(f, indent=2)+"\n")
    print(len(calls), "ordered transfers;", len(holders), "holders;", manifest["rows"], "unique log positions")


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--cache-dir", type=Path, default=ROOT / ".cache/ordered-transfers/raw")
    p.add_argument("--out-dir", type=Path, default=ROOT / ".cache/ordered-transfers")
    p.add_argument("--fetch", action="store_true")
    args = p.parse_args()
    build(PacedCapture(args.cache_dir, args.fetch), args.out_dir)
