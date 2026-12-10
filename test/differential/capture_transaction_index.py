#!/usr/bin/env python3
"""Bind both sides of the target's 16-bit recent-transaction ring overwrite.
Default: offline, from a request-addressed cache. Not a native state snapshot.
"""
import argparse
import gzip
import hashlib
import json
import tempfile
from pathlib import Path

from capture_contract_block import block_fixture
from capture_contract_history import Capture
from capture_internal_actions import NATIVE, PORTAL, ROOT, fetch_sqd


def query(height):
    return dict(type="tron", fromBlock=height, toBlock=height, includeAllBlocks=True,
                fields=dict(block=dict.fromkeys(("number", "hash", "parentHash", "timestamp"), True),
                            transaction={"hash": True, "transactionIndex": True}), transactions=[{}])


def signed_positions(cache, b):
    body = query(b["number"])
    path = cache.path / cache.key(PORTAL, body)
    if not path.exists() and not cache.fetch:
        raise ValueError("missing cached single-block SQD query")
    raw = path.read_bytes() if path.exists() else fetch_sqd(body)
    item = json.loads(raw)  # a single complete NDJSON block
    h = item["header"]
    if (h["number"], h["hash"], h["parentHash"], h["timestamp"]) != (
            b["number"], b["blockID"], b["parentHash"], b["timestamp"]):
        raise ValueError("SQD header disagrees with the native block")
    rows = item["transactions"]
    if len(rows) != len(b["transactions"]) or not rows:
        raise ValueError("incomplete transaction index")
    for i, (row, wire) in enumerate(zip(rows, b["transactions"])):
        if (row["transactionIndex"] != i or row["hash"] != wire["txID"] or
                row["hash"] != hashlib.sha256(bytes.fromhex(wire["rawDataHex"])).hexdigest()):
            raise ValueError(f"unbound signed position at {b['number']}/{i}")
    if not path.exists():
        with tempfile.NamedTemporaryFile(dir=cache.path, delete=False) as out:
            out.write(raw)
        Path(out.name).replace(path)
    return item


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fetch", action="store_true")
    p.add_argument("--cache-dir", type=Path, default=ROOT / ".cache/transaction-index/raw")
    p.add_argument("--out", type=Path, default=ROOT / ".cache/transaction-index/contract_block.tx-index.json.gz")
    a = p.parse_args()
    c = Capture(a.cache_dir, a.fetch)
    target = json.loads((ROOT / "test/differential/testdata/contract_block.json").read_bytes())["block"]
    old = c.request("overwritten ring occupant", NATIVE, {"num": target["number"] - 65536})
    previous = block_fixture(old)
    if previous["number"] + 65536 != target["number"]:
        raise ValueError("wrong previous height")
    capture = dict(schemaVersion=1, nativeEndpoint=NATIVE, sqdEndpoint=PORTAL, target=target["blockID"],
                   previous=previous, previousSignature=old["block_header"]["witness_signature"],
                   positions=[signed_positions(c, b) for b in (previous, target)])
    raw = (json.dumps(capture, sort_keys=True, separators=(",", ":")) + "\n").encode()
    a.out.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(dir=a.out.parent, delete=False) as out:
        with gzip.GzipFile(filename="", fileobj=out, mode="wb", mtime=0) as z:
            z.write(raw)
    Path(out.name).replace(a.out)
    print(f"{len(previous['transactions'])} previous / {len(target['transactions'])} target IDs; SHA-256 {hashlib.sha256(raw).hexdigest()}")


if __name__ == "__main__":
    main()
