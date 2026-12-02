#!/usr/bin/env python3
"""Capture fixed-height liquid balances for OUT_OF_ENERGY and the original deployer's
confirmed outgoing policy history. Never reads today's account stakes or seeds a budget
from a receipt. Default is cache-only; --fetch is a bounded read-only opt-in."""
import argparse
import gzip
import hashlib
import json
import tempfile
from pathlib import Path
from urllib.parse import parse_qs, urlencode, urlsplit

from capture_contract_block import block_fixture, header_fixture, tx_fixture
from capture_contract_history import Capture, PRIMARY, SECONDARY
from capture_holder_ledger import ROOT

ORIGIN = "41517591d35d313bf6a5e33098284502b045e2bc08"
ORIGIN_API = "https://api.trongrid.io/v1/accounts/THPvaUhoh2Qn2y9THCZML3H815hhFhn5YC/transactions"
DEPLOY = "3b27180746e68744e5e2e981ae6fa54d502f2aa6e18b8a98824fd1a69069d55a"


def origin_history(cache, start, end):
    q = dict(only_from="true", only_confirmed="true", min_timestamp=start, max_timestamp=end,
             order_by="block_timestamp,asc", limit=200)
    pages, seen, cursors = [], set(), set()
    prev = start
    for _ in range(16):
        url = ORIGIN_API + "?" + urlencode(q)
        r = cache.request("origin signed history", url)
        rows, meta = r.get("data"), r.get("meta", {})
        if r.get("success") is not True or not isinstance(rows, list) or meta.get("page_size") != len(rows) or len(rows) > 200:
            raise ValueError("missing or incomplete origin page")
        slim = []
        for t in rows:
            signed = tx_fixture(t)
            if (t["txID"] in seen or not signed["signatures"] or t["txID"] != hashlib.sha256(bytes.fromhex(signed["rawDataHex"])).hexdigest()
                    or not prev <= t["block_timestamp"] <= end or len(t["raw_data"]["contract"]) != 1
                    or t["raw_data"]["contract"][0]["parameter"]["value"]["owner_address"] != ORIGIN):
                raise ValueError("unbound or duplicated deployer activity")
            seen.add(t["txID"]); prev = t["block_timestamp"]
            # The indexer's ret includes presentation-only fee; the policy analysis
            # requires signed raw bytes, not this indexer's receipt interpretation.
            del signed["ret"]
            slim.append(dict(tx=signed, block=t["blockNumber"], timestamp=prev))
        cursor, link = meta.get("fingerprint"), meta.get("links", {}).get("next")
        pages.append(dict(query=url, pageSize=len(rows), next=cursor or "", rows=slim))
        if not cursor and not link:
            if DEPLOY not in seen:
                raise ValueError("original signed deployment missing from otherwise empty history")
            return pages
        parts = urlsplit(link or "")
        expected = {k: [str(v)] for k, v in q.items() if k != "fingerprint"}
        expected["fingerprint"] = [cursor]
        if (not rows or not cursor or cursor in cursors or parts.scheme + "://" + parts.netloc + parts.path != ORIGIN_API
                or parse_qs(parts.query) != expected):
            raise ValueError("lost, repeated or differently scoped continuation")
        cursors.add(cursor)
        q["fingerprint"] = cursor
    raise ValueError("more than 16 origin pages; refusing partial history")


def generate(f, cache, origin):
    b, p = f["block"], f["parentHeader"]
    body = cache.request("signed block", PRIMARY + "/getblockbynum", {"num": b["number"]})
    if block_fixture(body) != b or p["blockID"] != b["parentHash"] or p["number"] + 1 != b["number"]:
        raise ValueError("wrong signed block/parent")
    trace = cache.request("native operations", PRIMARY + "/getblockbalance", {"number": b["number"], "hash": b["blockID"]})
    if trace.get("block_identifier") != {"number": b["number"], "hash": b["blockID"]} or trace.get("timestamp") != b["timestamp"] or not trace.get("transaction_balance_trace"):
        raise ValueError("unbound native balance operations")
    anchors, cases = {}, []
    for index, t in enumerate(body["transactions"]):
        if not any(ret.get("contractRet") == "OUT_OF_ENERGY" for ret in t.get("ret", [])):
            continue
        c, = t["raw_data"]["contract"]
        if c["type"] != "TriggerSmartContract":
            raise ValueError("unexpected case type")
        who = c["parameter"]["value"]["owner_address"]
        query = {"account_identifier": {"address": who}, "block_identifier": {"number": p["number"], "hash": p["blockID"]}}
        reads = [cache.request("parent balance", base + "/getaccountbalance", query) for base in (PRIMARY, SECONDARY)]
        if reads[0] != reads[1] or type(reads[0].get("balance")) is not int or reads[0]["balance"] < 0:
            raise ValueError("missing explicit or contradictory caller balance")
        change = reads[0]["block_identifier"]
        if change["hash"] not in anchors:
            header = p if change["hash"] == p["blockID"] else header_fixture(cache.request(
                "last change", PRIMARY + "/getblock", {"id_or_num": str(change["number"]), "detail": False}))
            if header["number"] != change["number"] or header["blockID"] != change["hash"] or header["number"] > p["number"]:
                raise ValueError("invalid native balance anchor")
            anchors[change["hash"]] = header
        cases.append(dict(index=index, txID=t["txID"], owner=who, query=query, balances=reads))
    if not cases:
        raise ValueError("no target fault cases")
    with gzip.open(ROOT / "test/differential/testdata/contract_block_history.json.gz", "rt") as z:
        deployment = json.load(z)["cases"]["deploy"]
    return dict(schemaVersion=1, blockID=b["blockID"], parentBlockID=p["blockID"],
                balanceNodes=[PRIMARY, SECONDARY], anchors=anchors, cases=cases, trace=trace,
                originPages=origin_history(origin, deployment["block"]["timestamp"], b["timestamp"]))


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fetch", action="store_true")
    p.add_argument("--cache-dir", type=Path, default=ROOT / ".cache/resource-history")
    p.add_argument("--out", type=Path, default=ROOT / ".cache/resource-history/contract_block_resources.json.gz")
    a = p.parse_args()
    f = json.loads((ROOT / "test/differential/testdata/contract_block.json").read_bytes())
    data = generate(f, Capture(a.cache_dir / "raw", a.fetch), Capture(a.cache_dir / "origin", a.fetch))
    raw = (json.dumps(data, separators=(",", ":"), sort_keys=True) + "\n").encode()
    a.out.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(dir=a.out.parent, delete=False) as out:
        with gzip.GzipFile(filename="", fileobj=out, mode="wb", mtime=0) as z:
            z.write(raw)
    Path(out.name).replace(a.out)
    print(f"{len(data['cases'])} caller balances, {sum(p['pageSize'] for p in data['originPages'])} indexed deployer transactions; SHA-256 {hashlib.sha256(raw).hexdigest()}")


if __name__ == "__main__":
    main()
