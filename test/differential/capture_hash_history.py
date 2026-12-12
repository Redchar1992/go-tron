#!/usr/bin/env python3
"""Extend the TAPOS ancestry to the first TIP-2935 row being replaced."""
import argparse
import gzip
import hashlib
import json
import tempfile
from pathlib import Path
from urllib.parse import urlencode

from capture_contract_history import Capture, PRIMARY, SECONDARY
from capture_recent_headers import BLOCKS, ROOT, explorer_header

WINDOW = 8191
ADDRESS = "410000f90827f1c53a10cb7a02335b175320002935"


def page(rows, newer, count):
    """Walk back from a verified newer header. The Go loader rehashes each row."""
    if not isinstance(rows, list) or not count <= len(rows) <= 50 or not 1 <= count <= 50:
        raise ValueError("missing or excessive history page")
    result = []
    for raw in rows[:count]:
        h = explorer_header(raw)
        if (h["number"] + 1 != newer["number"] or h["timestamp"] >= newer["timestamp"]
                or h["blockID"] != newer["parentHash"]):
            raise ValueError("disconnected history header")
        result.append(h)
        newer = h
    return result


def publish(path, data):
    path.parent.mkdir(exist_ok=True, parents=True)
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as f:
        f.write(data)
    Path(f.name).replace(path)


def generate(fixture, recent, cache):
    parent, target = fixture["parentHeader"], fixture["block"]
    first = parent["number"] - WINDOW
    headers, observations, sources = [], [], []
    if (hashlib.sha256(recent).hexdigest() != fixture["headerEvidenceSHA256"]
            or parent["blockID"] != target["parentHash"]):
        raise ValueError("foreign recent headers")
    newer = json.loads(recent)["headers"][-1]
    if not first < newer["number"] <= parent["number"]:
        raise ValueError("unexpected history interval")

    def request(name, url, body=None):
        row = cache.request(name, url, body)
        key = cache.key(url, body)
        sources.append(dict(url=url, body=body, file=key,
                            sha256=hashlib.sha256((cache.path / key).read_bytes()).hexdigest()))
        return row

    while newer["number"] > first:
        end = newer["timestamp"] - 3000
        q = dict(start=0, limit=50, sort="-number", start_timestamp=end - 4_200_000,
                 end_timestamp=end)
        data = request("history interval", BLOCKS + "?" + urlencode(q))
        headers.extend(page(data["data"], newer, min(50, newer["number"] - first)))
        newer = headers[-1]
    # An identity cross-check only. Do not retain later contract_state or
    # substitute RPC storage for a proof of the installation marker.
    for node in (PRIMARY, SECONDARY):
        url = node + "/getcontractinfo"
        row = request("history contract identity", url, {"value": ADDRESS})
        observations.append(dict(source=url, contract=row["smart_contract"], runtime=row["runtimecode"]))
    if observations[0]["contract"] != observations[1]["contract"] or observations[0]["runtime"] != observations[1]["runtime"]:
        raise ValueError("different history contract identities")
    return dict(schemaVersion=1, source=BLOCKS, parent=parent["blockID"], target=target["blockID"],
                headers=headers, laterObservations=observations), sources


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fetch", action="store_true")
    p.add_argument("--cache-dir", type=Path, default=ROOT / ".cache/hash-history/raw")
    p.add_argument("--out", type=Path, default=ROOT / ".cache/hash-history/contract_block.hash-history.json.gz")
    p.add_argument("--manifest", type=Path)
    a = p.parse_args()
    data = ROOT / "test/differential/testdata"
    f = json.loads((data / "contract_block.json").read_bytes())
    recent = gzip.decompress((data / "contract_block.headers.json.gz").read_bytes())
    evidence, sources = generate(f, recent, Capture(a.cache_dir, a.fetch))
    raw = (json.dumps(evidence, sort_keys=True, separators=(",", ":")) + "\n").encode()
    if len(raw) > 4 << 20:
        raise ValueError("oversize history evidence")
    publish(a.out, gzip.compress(raw, mtime=0))
    if a.manifest:
        publish(a.manifest, (json.dumps(sources, indent=2) + "\n").encode())
    print(len(evidence["headers"]), "additional history headers; SHA-256", hashlib.sha256(raw).hexdigest())


if __name__ == "__main__":
    main()
