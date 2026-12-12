"""Independent confirmation of the high-activity USDT ledger near the target.

The archive numbers logs *within a transaction*. The RPC uses a global
ordinal within a block. Check ordered events, not equality of those numbers.
"""
import csv
import hashlib
import io
import json
import re
import tempfile
import time
from pathlib import Path

from capture_contract_corpus import base58_hex
from capture_holder_ledger import TOKEN, TRANSFER
from capture_internal_actions import PORTAL, fetch_sqd

TOKEN20 = base58_hex(TOKEN)[2:]
FIRST, LAST, STEP = 86495008, 86496507, 500


def query(first, last, holders):
    topics = sorted("0"*24 + a[2:] for a in holders)
    match = dict(address=[TOKEN20], topic0=[TRANSFER], transaction=True)
    return dict(type="tron", fromBlock=first, toBlock=last, includeAllBlocks=True,
                fields=dict(block=dict(number=True, hash=True, parentHash=True, timestamp=True),
                            log=dict(transactionIndex=True, logIndex=True, address=True, data=True, topics=True),
                            transaction=dict(transactionIndex=True, hash=True)),
                logs=[dict(match, topic1=topics), dict(match, topic2=topics)])


def word(s):
    if not isinstance(s, str) or not re.fullmatch(r"[0-9a-f]{64}", s):
        raise ValueError("invalid archive word")
    return s


def events(block, holders):
    h = block["header"]
    n, stamp = h["number"], h["timestamp"]
    if (type(n) is not int or type(stamp) is not int or stamp < 0 or stamp % 1000
            or not word(h["hash"]).startswith(f"{n:016x}")
            or not word(h["parentHash"]).startswith(f"{n-1:016x}")):
        raise ValueError("malformed archive header")
    txs = {}
    for item in block.get("transactions", []):
        i = item["transactionIndex"]
        if type(i) is not int or i < 0 or i in txs:
            raise ValueError("invalid or duplicate archive transaction")
        txs[i] = word(item["hash"])
    result, last, used = [], (-1, -1), set()
    for item in block.get("logs", []):
        i, j = item["transactionIndex"], item["logIndex"]
        if (type(i) is not int or type(j) is not int or j < 0 or i not in txs
                or (i, j) <= last or item["address"] != TOKEN20):
            raise ValueError("unbound or out-of-order archive event")
        sig, sender, receiver = map(word, item["topics"])
        if (sig != TRANSFER or sender[:24] != "0"*24 or receiver[:24] != "0"*24
                or not {"41"+sender[24:], "41"+receiver[24:]}.intersection(holders)):
            raise ValueError("wrong archive filter")
        last = i, j
        used.add(i)
        result.append((n, stamp//1000, h["hash"], i, j, txs[i], sender[24:], receiver[24:],
                       int(word(item["data"]), 16)))
    if used != txs.keys():
        raise ValueError("unmatched archive transaction")
    return result


def compare(native, rpc):
    if len(native) != len(rpc) or not native:
        raise ValueError("incomplete independent Transfer interval")
    for a, b in zip(native, rpc):
        if a[:4] != b[:4] or a[5:] != b[5:]:
            raise ValueError("archive and RPC disagree on ordered Transfer")


def corroborate(cache, holders, block, csv_body):
    """Keep exact page digests and the independent projection for offline checks."""
    pages, native, prev = [], [], None
    for n in range(FIRST, LAST+1, STEP):
        request = query(n, n+STEP-1, holders)
        path = cache.path / cache.key(PORTAL, request)
        new = not path.exists()
        if new:
            if not cache.fetch:
                raise ValueError("uncached archive page; use --fetch")
            time.sleep(max(0, 9-(time.monotonic()-cache.last)))
            cache.last = time.monotonic()
            data = fetch_sqd(request)
        else:
            data = path.read_bytes()
        if len(data) > 2 << 20:
            raise ValueError("oversized archive page")
        blocks = [json.loads(row) for row in data.splitlines() if row.strip()]
        if len(blocks) != STEP:
            raise ValueError("partial archive page")
        ndjson = b"".join(json.dumps(b, separators=(",", ":")).encode() + b"\n" for b in blocks)
        if ndjson != data:
            raise ValueError("archive page would not round-trip byte-for-byte")
        for i, b in enumerate(blocks):
            h = b["header"]
            if (h["number"] != n+i or (prev is not None and
                    (prev["hash"] != h["parentHash"] or prev["timestamp"] >= h["timestamp"]))):
                raise ValueError("disconnected archive window")
            if h["number"] == block["number"] and (h["hash"] != block["blockID"] or
                    h["parentHash"] != block["parentHash"] or h["timestamp"] != block["timestamp"]):
                raise ValueError("different target block")
            prev = h
            native.extend(events(b, holders))
        pages.append(dict(query=request, sha256=hashlib.sha256(data).hexdigest(), blocks=blocks))
        if new:
            with tempfile.NamedTemporaryFile(dir=cache.path, delete=False) as tmp:
                tmp.write(data)
            Path(tmp.name).replace(path)
    rpc = []
    for row in csv.reader(io.TextIOWrapper(io.BytesIO(csv_body), encoding="ascii")):
        if row[0] == "height" or not FIRST <= int(row[0]) <= LAST:
            continue
        rpc.append((int(row[0]), int(row[1]), row[2], int(row[3]), int(row[4]),
                    row[5], row[6], row[7], int(row[8])))
    compare(native, rpc)
    return json.dumps(dict(schemaVersion=1, endpoint=PORTAL, pages=pages), separators=(",", ":")).encode()
