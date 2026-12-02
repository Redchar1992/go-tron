#!/usr/bin/env python3
"""Capture read-only evidence for one whole-block bandwidth audit. Never use the
receipt under test to select an activation or a resource allocation. Rebuilds
from a request-addressed cache by default; --fetch enables bounded network reads."""
import argparse
import gzip
import hashlib
import json
import tempfile
from pathlib import Path

from capture_contract_history import Capture, PRIMARY, SECONDARY
from capture_holder_ledger import ROOT


def generate(f, cache):
    b, p = f["block"], f["parentHeader"]
    nodes = (PRIMARY, SECONDARY)
    anchor = {"number": b["number"], "hash": b["blockID"]}
    traces = [cache.request("whole block balance trace", n + "/getblockbalance", anchor) for n in nodes]
    if traces[0] != traces[1] or traces[0].get("block_identifier") != anchor or traces[0].get("timestamp") != b["timestamp"]:
        raise ValueError("native traces disagree or are not at the requested hash")
    catalogs = []
    for node in nodes:
        rows = sorted(cache.request("proposal catalog", node + "/listproposals", {})["proposals"], key=lambda r: r["proposal_id"])
        if [r["proposal_id"] for r in rows] != list(range(1, len(rows) + 1)) or any(a["create_time"] > z["create_time"] for a,z in zip(rows, rows[1:])):
            raise ValueError("incomplete proposal catalog")
        fence = next(i for i,r in enumerate(rows) if r["create_time"] > p["timestamp"])
        # Historical records plus one positive later bound; do not pin mutable head.
        catalogs.append([{k: r[k] for k in ("proposal_id", "parameters", "create_time", "expiration_time", "state")}
                         for r in rows[:fence]] + [{"proposal_id": rows[fence]["proposal_id"], "create_time": rows[fence]["create_time"]}])
    if catalogs[0] != catalogs[1]:
        raise ValueError("proposal histories disagree")
    signed = cache.request("canonical transaction bodies", PRIMARY + "/getblockbynum", {"num": b["number"]})
    txs = signed["transactions"]
    if (signed["blockID"] != b["blockID"] or len(txs) != len(b["transactions"]) or
            any(t["txID"] != c["txID"] or t["raw_data_hex"] != c["rawDataHex"] or hashlib.sha256(bytes.fromhex(t["raw_data_hex"])).hexdigest() != t["txID"]
                for t,c in zip(txs,b["transactions"]))):
        raise ValueError("signed transaction identity mismatch")
    ops = {r["transaction_identifier"]: r["operation"] for r in traces[0]["transaction_balance_trace"]}
    births = []
    for i,t in enumerate(txs):
        entry = t["raw_data"]["contract"][0]
        if entry["type"] != "TransferContract":
            continue
        v = entry["parameter"]["value"]
        debits = [o["amount"] for o in ops[t["txID"]] if o["address"] == v["owner_address"] and o["amount"] < 0]
        if -debits[-1] == v["amount"]:
            continue
        # Native trace pays more than the signed transfer. Verify activation separately,
        # from immutable identity/time, never from the current balance or fee receipt.
        pair = []
        for node in nodes:
            a = cache.request("immutable recipient birth", node + "/getaccount", {"address": v["to_address"]})
            pair.append({"address": a["address"], "createTime": a["create_time"]})
        if pair[0] != pair[1] or pair[0]["createTime"] != p["timestamp"] or pair[0]["address"] != v["to_address"]:
            raise ValueError("unconfirmed account activation")
        births.append({"index": i, "txID": t["txID"], **pair[0]})
    return {"schemaVersion": 1, "target": b["blockID"], "parent": p["blockID"],
            "sources": list(nodes), "trace": traces[0], "proposals": catalogs[0], "activations": births}


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fetch", action="store_true")
    p.add_argument("--cache-dir", type=Path, default=ROOT / ".cache/bandwidth-history/raw")
    p.add_argument("--out", type=Path, default=ROOT / ".cache/bandwidth-history/contract_block.bandwidth.json.gz")
    a = p.parse_args()
    f = json.loads((ROOT / "test/differential/testdata/contract_block.json").read_bytes())
    data = generate(f, Capture(a.cache_dir, a.fetch))
    raw = (json.dumps(data, sort_keys=True, separators=(",", ":")) + "\n").encode()
    a.out.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(dir=a.out.parent, delete=False) as tmp:
        with gzip.GzipFile(filename="", mode="wb", fileobj=tmp, mtime=0) as z:
            z.write(raw)
    Path(tmp.name).replace(a.out)
    print(f"{len(data['proposals'])-1} prior proposals, {len(data['activations'])} activations; SHA-256 {hashlib.sha256(raw).hexdigest()}")


if __name__ == "__main__":
    main()
