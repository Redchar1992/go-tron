#!/usr/bin/env python3
"""Capture both published internal-action indexes separately, not a LevelDB readset.

Default is offline. Preserve SQD's parent transaction indexes and TRONSCAN's parent
hashes; the Go verifier reconciles them against signed block bodies, not each other.
"""
import argparse
import gzip
import hashlib
import json
import subprocess
import tempfile
import time
from pathlib import Path
from urllib.parse import urlencode

from capture_contract_block import block_fixture
from capture_contract_history import Capture

ROOT = Path(__file__).resolve().parents[2]
SCAN = "https://apilist.tronscanapi.com/api/internal-transaction"
PORTAL = "https://portal.sqd.dev/datasets/tron-mainnet/stream"
NATIVE = "https://api.trongrid.io/wallet/getblockbynum"
FIRST, LAST = 86495202, 86495208
CONTROLS = (83009492, 87723384)
FIELDS = dict(block=dict.fromkeys(("number", "hash", "parentHash", "timestamp"), True),
              internalTransaction=dict.fromkeys(("transactionIndex", "hash", "callerAddress",
                                "transferToAddress", "note", "callValueInfo", "rejected"), True))


def url(h, start):
    return SCAN + "?" + urlencode(dict(block=h, confirm=0, start=start, limit=50))


def query(first, last):
    return dict(type="tron", fromBlock=first, toBlock=last, includeAllBlocks=True,
                fields=FIELDS, internalTransactions=[{}])


def fetch_sqd(body):
    # Only retry an explicitly temporary overload with a short advertised wait.
    # 401/403/429 and empty or truncated responses are never cached as evidence.
    cmd = ["curl", "-sS", "--proto", "=https", "--connect-timeout", "5", "--max-time", "22",
           "--max-filesize", str(2 << 20), "-H", "Content-Type: application/json", "--data-binary", "@-",
           "-w", "\n%{http_code}|%header{retry-after}", PORTAL]
    for attempt in range(2):
        wire = subprocess.check_output(cmd, input=json.dumps(body).encode(), timeout=25)
        raw, status = wire.rsplit(b"\n", 1)
        code, delay = status.split(b"|", 1)
        if code == b"200":
            return raw
        if (attempt or code not in (b"503", b"529") or not delay.isdigit()
                or not 1 <= int(delay) <= 30):
            raise ValueError(f"SQD HTTP {code.decode()}; stopped before publishing")
        time.sleep(int(delay))


def stream(cache, first, last):
    body = query(first, last)
    path = cache.path / cache.key(PORTAL, body)
    raw = path.read_bytes() if path.exists() else None
    if raw is None:
        if not cache.fetch:
            raise ValueError("uncached SQD interval; supply --fetch")
        raw = fetch_sqd(body)
    rows = [json.loads(l) for l in raw.splitlines() if l.strip()]
    if [b["header"]["number"] for b in rows] != list(range(first, last + 1)):
        raise ValueError("partial or unordered SQD range")
    for b in rows:
        if set(b["header"]) != set(FIELDS["block"]):
            raise ValueError("missing requested block fields")
        for action in b["internalTransactions"]:
            if (set(action) != set(FIELDS["internalTransaction"]) or
                    any(set(v) != {"callValue", "tokenId"} for v in action["callValueInfo"])):
                raise ValueError("missing requested action fields (explicit null is different)")
    if not path.exists():
        with tempfile.NamedTemporaryFile(dir=cache.path, delete=False) as tmp:
            tmp.write(raw)
        Path(tmp.name).replace(path)
    return rows


def scan_row(r):
    # This bounded cohort has exactly one native-TRX call value in every row.
    # Fail closed on extra assets; do not silently discard a token transfer.
    values = r["valueInfoList"]
    if len(values) != 1:
        raise ValueError("unsupported multi-asset action")
    v = values[0]
    value = v.get("call_value", v.get("callValue"))
    token = v.get("token_id", v.get("tokenId", "_"))
    if (r["token_id"] != "_" or token != "_" or type(value) is not int or value < 0
            or value != r["call_value"] or v["tokenInfo"]["tokenId"] != "_"):
        raise ValueError("unsupported or contradictory action value")
    return {k: r[k] for k in ("hash", "internal_hash", "from", "to", "block", "timestamp",
                              "confirmed", "rejected", "note", "call_value")}


def pages(cache, h):
    out = []
    for start in range(0, 500, 50):
        pg = cache.request("TRONSCAN internal actions", url(h, start))
        n = pg["total"]
        if (type(n) is not int or not 0 <= n <= 500 or pg["totalHitsAccurate"] is not True
                or n != pg["rangeTotal"] or (out and n != out[0]["total"])
                or len(pg["data"]) != min(n - start, 50)):
            raise ValueError(f"cannot close page at {h}/{start}")
        out.append(dict(start=start, limit=50, total=n, rangeTotal=pg["rangeTotal"],
                        totalHitsAccurate=pg["totalHitsAccurate"], data=[scan_row(r) for r in pg["data"]]))
        if start + 50 >= n:
            return out
    raise ValueError("unclosed pages")


def generate(cache):
    result = dict(schemaVersion=1, scanEndpoint=SCAN, sqdEndpoint=PORTAL, sqdFields=FIELDS,
                  controlEndpoint=NATIVE, blocks=[])
    for lo, hi in ((CONTROLS[0], CONTROLS[0]), (FIRST, LAST), (CONTROLS[1], CONTROLS[1])):
        for block in stream(cache, lo, hi):
            h = block["header"]["number"]
            entry = dict(sqd=block, pages=pages(cache, h))
            if h in CONTROLS:
                entry["controlBlock"] = block_fixture(cache.request("feature control signed block", NATIVE, {"num": h}))
            result["blocks"].append(entry)
    return result


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fetch", action="store_true")
    p.add_argument("--cache-dir", type=Path, default=ROOT / ".cache/internal-actions/raw")
    p.add_argument("--out", type=Path, default=ROOT / ".cache/internal-actions/contract_block.internal-actions.json.gz")
    a = p.parse_args()
    out = generate(Capture(a.cache_dir, a.fetch))
    raw = (json.dumps(out, sort_keys=True, separators=(",", ":")) + "\n").encode()
    a.out.parent.mkdir(exist_ok=True, parents=True)
    with tempfile.NamedTemporaryFile(dir=a.out.parent, delete=False) as tmp:
        with gzip.GzipFile(fileobj=tmp, mode="wb", filename="", mtime=0) as z:
            z.write(raw)
    Path(tmp.name).replace(a.out)
    print("internal action witness SHA-256:", hashlib.sha256(raw).hexdigest())


if __name__ == "__main__":
    main()
