#!/usr/bin/env python3
"""Bounded TRC10 sponsorship evidence. Later solid counters EXCLUDE a lane; never seed historical state from them."""
import argparse
import gzip
import hashlib
import json
import subprocess
import tempfile
import time
from pathlib import Path
from urllib.parse import urlencode

from capture_contract_block import block_fixture, header_fixture, tx_fixture
from capture_contract_corpus import base58_hex
from capture_contract_history import Capture, PRIMARY, SECONDARY
from capture_holder_ledger import ROOT

SOLID = ["http://13.228.119.63:8091/walletsolidity", "http://18.139.193.235:8091/walletsolidity"]
TOKEN = "https://apilist.tronscanapi.com/api/token?id="
ACCOUNTS = "https://api.trongrid.io/v1/accounts/"


def capture(f, directory, fetch):
    cache = Capture(directory, fetch)
    b, parent = f["block"], f["parentHeader"]
    target = cache.request("canonical block", PRIMARY+"/getblockbynum", {"num": b["number"]})
    if block_fixture(target) != b or parent["blockID"] != b["parentHash"]:
        raise ValueError("wrong canonical body/parent")
    ids = set()
    for tx in target["transactions"]:
        for c in tx["raw_data"]["contract"]:
            if c["type"] == "TransferAssetContract":
                token = bytes.fromhex(c["parameter"]["value"]["asset_name"]).decode("ascii")
                if not token.isdecimal() or str(int(token)) != token:
                    raise ValueError("not a canonical ID-keyed transfer")
                ids.add(token)
    if not 1 <= len(ids) <= 16:
        raise ValueError("missing or excessive TRC10 cohort")
    views = []
    for base in SOLID:
        # Separate caches for the repeated head query. A single cached response
        # cannot prove what was on either side of the asset observations.
        before = header_fixture(Capture(directory/"before", fetch).request("solid before", base+"/getnowblock", {}))
        # Bind mutable replies to this particular before-anchor. Do not refill a
        # missing observation after the closing bracket has already been cached.
        view = Capture(directory/"views"/before["blockID"], fetch)
        closing = Capture(view.path/"after", fetch)
        closing_url, closing_body = base+"/getblock", {"detail": False}
        closed = (closing.path/closing.key(closing_url, closing_body)).exists()
        old = header_fixture(cache.request("canonical target", base+"/getblockbynum", {"num": b["number"]}))
        if old != header_fixture(target) or before["number"] <= b["number"]:
            raise ValueError("view does not serve the target branch")
        records = {}
        for key in sorted(ids):
            url, request = base+"/getassetissuebyid", {"value": key}
            if closed and not (view.path/view.key(url, request)).exists():
                raise ValueError("closed solid bracket missing an observation; use a fresh capture directory")
            raw = view.request("native asset capsule", url, request)
            if raw.get("id") != key or not raw.get("owner_address") or not raw.get("total_supply"):
                raise ValueError("missing native issuance identity")
            # The full Wallet protobuf omits default scalar fields. updateUsage()
            # decays the usage count on this read; it does NOT set the last slot.
            records[key] = {k: raw[k] for k in ("id", "owner_address", "name", "start_time", "total_supply")}
            records[key]["public_latest_free_net_time"] = raw.get("public_latest_free_net_time", 0)
        # The bracket uses a separate cache but not a separate rate allowance.
        closing.last = max(view.last, time.monotonic())
        after = header_fixture(closing.request("solid after", closing_url, closing_body))
        if before["number"] > after["number"] or (before["number"] == after["number"] and before != after):
            raise ValueError("unstable solid view")
        views.append(dict(source=base, before=before, after=after, target=old, records=records))
    issues = []
    for key in sorted(ids):
        token = cache.request("creation discovery", TOKEN+key)["data"]
        if len(token) != 1 or str(token[0]["id"]) != key:
            raise ValueError("asset discovery not filtered by ID")
        addr, ts = token[0]["ownerAddress"], int(token[0]["dateCreated"])
        owner = base58_hex(addr)
        url = ACCOUNTS+addr+"/transactions?"+urlencode(dict(only_from="true", only_confirmed="true",
              min_timestamp=ts, max_timestamp=b["timestamp"], order_by="block_timestamp,asc", limit=200))
        indexed = cache.request("bounded outgoing issuer history", url)
        rows, meta = indexed["data"], indexed["meta"]
        if indexed.get("success") is not True or not rows or len(rows) > 200 or len(rows)!=meta["page_size"]:
            raise ValueError("empty or malformed issuer page")
        more = bool(meta.get("fingerprint"))
        if more != bool(meta.get("links", {}).get("next")) or (not more and len(rows) == 200):
            raise ValueError("inconsistent pagination")
        prev, seen, history, births = ts, set(), [], []
        for row in rows:
            tx = tx_fixture(row)
            entry = row["raw_data"]["contract"]
            stamp = row["block_timestamp"]
            if (tx["txID"] in seen or not tx["signatures"] or len(entry)!=1 or entry[0]["parameter"]["value"]["owner_address"]!=owner or
                    not prev<=stamp<=b["timestamp"] or hashlib.sha256(bytes.fromhex(tx["rawDataHex"])).hexdigest()!=tx["txID"]):
                raise ValueError("unordered, foreign or unbound issuer activity")
            prev = stamp
            seen.add(tx["txID"])
            if entry[0]["type"]=="AssetIssueContract":
                births.append(row)
            history.append(dict(tx=tx, number=row["blockNumber"], timestamp=stamp))
        if len(births)!=1 or births[0]["block_timestamp"]!=ts:
            raise ValueError("missing positive issuance in signed history")
        id_, height = births[0]["txID"], births[0]["blockNumber"]
        birth = block_fixture(cache.request("issuance block", PRIMARY+"/getblockbynum", {"num":height}))
        matches = [i for i,t in enumerate(birth["transactions"]) if t["txID"]==id_]
        if len(matches)!=1 or birth["timestamp"]!=ts or birth["number"]!=height or height>b["number"]-1:
            raise ValueError("creation not included in canonical historical block")
        attest = []
        for base in (PRIMARY, SECONDARY):
            r = cache.request("asset ID allocation", base+"/gettransactioninfobyid", {"value":id_})
            v = {k:r[k] for k in ("id","blockNumber","blockTimeStamp","assetIssueID")}
            if v!=dict(id=id_,blockNumber=height,blockTimeStamp=ts,assetIssueID=key) or r.get("result")=="FAILED":
                raise ValueError("native allocation receipt not bound to signed issuance")
            attest.append(v)
        # A truncated page proves no subsequent limit values. Store only its
        # boundary, not hundreds of irrelevant transactions or a falsely closed history.
        issues.append(dict(id=key, issuer=addr, discovery=TOKEN+key, historyURL=url, hasNext=more,
            pageSize=len(rows), throughTx=history[-1]["tx"]["txID"], throughTime=prev, completeRows=[] if more else history,
            birth=birth,index=matches[0],allocation=attest))
    # Verify the full reconstructed root, INCLUDING each signed transaction's ret,
    # before discarding unrelated transactions from the distributable proof.
    bodies = [dict(block=x["birth"], index=x["index"]) for x in issues]
    paths = json.loads(subprocess.check_output(["go","run","./test/differential/cmd/issueproof"],
                       cwd=ROOT, input=json.dumps(bodies).encode()))
    if len(paths) != len(issues):
        raise ValueError("missing issuance inclusion proof")
    for x, path in zip(issues, paths):
        txs = x["birth"].pop("transactions")
        x.update(tx=txs[x["index"]], count=len(txs), siblings=path)
    return dict(schemaVersion=1, target=b["blockID"], parent=parent["blockID"], allocationSources=[PRIMARY,SECONDARY],
                solidViews=views, issues=issues)


def main():
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fixture",type=Path,default=ROOT/"test/differential/testdata/contract_block.json")
    p.add_argument("--cache-dir",type=Path,default=ROOT/".cache/asset-bandwidth/raw")
    p.add_argument("--out",type=Path,default=ROOT/".cache/asset-bandwidth/contract_block.assets.json.gz")
    p.add_argument("--fetch",action="store_true")
    a=p.parse_args()
    data=capture(json.loads(a.fixture.read_bytes()),a.cache_dir,a.fetch)
    raw=(json.dumps(data,sort_keys=True,separators=(",",":"))+"\n").encode()
    a.out.parent.mkdir(parents=True,exist_ok=True)
    with tempfile.NamedTemporaryFile(dir=a.out.parent,delete=False) as temp:
        with gzip.GzipFile(fileobj=temp,filename="",mode="wb",mtime=0) as z:z.write(raw)
    Path(temp.name).replace(a.out)
    print(f"{len(data['issues'])} issued IDs; {sum(not i['hasNext'] for i in data['issues'])} complete issuer histories; SHA-256 {hashlib.sha256(raw).hexdigest()}")

if __name__=="__main__":
    main()
