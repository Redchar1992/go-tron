#!/usr/bin/env python3
"""Collect the canonical ancestor interval needed by the target's signed TAPOS fields."""
import argparse
import gzip
import hashlib
import json
from pathlib import Path
import re
import tempfile
from urllib.parse import urlencode

from capture_contract_block import block_fixture
from capture_contract_history import Capture
from capture_delegation_clocks import NODES
from capture_holder_ledger import ROOT

BLOCKS = "https://apilist.tronscanapi.com/api/block"
ALPHABET = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"


def checked58(s, size):
    if not isinstance(s, str) or not 0 < len(s) <= 64:
        raise ValueError("invalid Base58Check field")
    v = 0
    for ch in s:
        v = 58 * v + ALPHABET.index(ch)
    b = b"\0" * (len(s) - len(s.lstrip("1"))) + v.to_bytes((v.bit_length() + 7) // 8, "big")
    if len(b) != size + 4 or hashlib.sha256(hashlib.sha256(b[:-4]).digest()).digest()[:4] != b[-4:]:
        raise ValueError("invalid Base58Check field")
    return b[:-4].hex()


def explorer_header(r):
    if r.get("confirmed") is not True or r.get("revert") is not False:
        raise ValueError("not a confirmed canonical header")
    # TRONSCAN encodes the Merkle hash as well as the producer in Base58Check.
    # Go independently serializes and rehashes all fields; missing nonempty roots fail.
    return dict(number=r["number"], timestamp=r["timestamp"], blockID=r["hash"],
                parentHash=r["parentHash"], txTrieRoot=checked58(r["txTrieRoot"], 32),
                witnessAddress=checked58(r["witnessAddress"], 21), witnessId=int(r["witnessId"]),
                version=int(r["version"]), accountStateRoot=r.get("accountStateRoot") or "")


def generate(f, capture):
    target, parent = f["block"], f["parentHeader"]
    signatures, sources = [], []

    def request(name, url, body=None):
        result = capture.request(name, url, body)
        key = capture.key(url, body)
        sources.append(dict(source=url, body=body, file=key,
                            sha256=hashlib.sha256((capture.path / key).read_bytes()).hexdigest()))
        return result

    for source in NODES:
        block = request("solid target and witness signature", source + "/getblockbynum",
                        {"num": target["number"]})
        if block_fixture(block) != target:
            raise ValueError("wrong signed block")
        sig = block["block_header"].get("witness_signature", "")
        if not re.fullmatch("[0-9a-f]{130}", sig) or (signatures and sig != signatures[0]["signature"]):
            raise ValueError("missing or conflicting native witness signature")
        signatures.append(dict(source=source, signature=sig))

    n = parent["number"]
    if target["parentHash"] != parent["blockID"] or target["number"] != n + 1:
        raise ValueError("unbound parent")
    # Structured fields select the capture span only. Go derives the actual
    # references again from the signed protobuf, never trusting this projection.
    lows = [t["raw_data"]["ref_block_bytes"] for t in block["transactions"]]
    if not lows or not all(re.fullmatch("[0-9a-f]{4}", lo) for lo in lows):
        raise ValueError("missing signed low block heights")
    oldest = min(n - ((n - int(lo, 16)) % 65536) for lo in lows)
    count = n - oldest + 1
    if oldest < 0 or count > 1500:
        raise ValueError("reference interval exceeds bounded capture")
    headers = []
    for start in range(0, count, 50):
        query = dict(start=start, limit=50, sort="-number", start_timestamp=parent["timestamp"] - 4_200_000,
                     end_timestamp=parent["timestamp"])
        rows = request("contiguous header page", BLOCKS + "?" + urlencode(query))["data"]
        need = min(50, count - start)
        if not isinstance(rows, list) or not need <= len(rows) <= 50:
            raise ValueError("truncated/wrong header page")
        for row in rows[:need]:
            h = explorer_header(row)
            expected = headers[-1]["parentHash"] if headers else parent["blockID"]
            if h["number"] != n - len(headers) or h["blockID"] != expected:
                raise ValueError("missing, duplicate or off-branch header")
            headers.append(h)
    if len(headers) != count or headers[0] != parent:
        raise ValueError("wrong canonical target-parent interval")
    return dict(schemaVersion=1, target=target["blockID"], parent=parent["blockID"],
                headerSource=BLOCKS, signatures=signatures, headers=headers), sources


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fetch", action="store_true")
    p.add_argument("--cache-dir", type=Path, default=ROOT / ".cache/recent-headers/raw")
    p.add_argument("--out", type=Path, default=ROOT / ".cache/recent-headers/contract_block.headers.json.gz")
    p.add_argument("--manifest", type=Path, help="optional paths and hashes for the raw public responses")
    a = p.parse_args()
    f = json.loads((ROOT / "test/differential/testdata/contract_block.json").read_bytes())
    h, sources = generate(f, Capture(a.cache_dir, a.fetch))
    raw = (json.dumps(h, separators=(",", ":"), sort_keys=True) + "\n").encode()
    a.out.parent.mkdir(exist_ok=True, parents=True)
    with tempfile.NamedTemporaryFile(dir=a.out.parent, delete=False) as tmp:
        with gzip.GzipFile(filename="", fileobj=tmp, mode="wb", mtime=0) as z:
            z.write(raw)
    Path(tmp.name).replace(a.out)
    if a.manifest:
        a.manifest.parent.mkdir(exist_ok=True, parents=True)
        with tempfile.NamedTemporaryFile(dir=a.manifest.parent, delete=False) as tmp:
            tmp.write((json.dumps(sources, indent=2) + "\n").encode())
        Path(tmp.name).replace(a.manifest)
    print(len(h["headers"]), "contiguous headers; SHA-256", hashlib.sha256(raw).hexdigest())


if __name__ == "__main__":
    main()
