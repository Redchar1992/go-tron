#!/usr/bin/env python3
"""Capture evidence for the two USDT approve calls in the target. No VM state comes
from the receipts being checked. Only the immutable creation time is exported from
getaccount: present-day balances, resource usage and allowances are never imported."""
import argparse
import gzip
import hashlib
import json
import tempfile
from pathlib import Path
from urllib.parse import urlencode

from capture_contract_block import block_fixture, header_fixture
from capture_contract_history import Capture, PRIMARY, SECONDARY
from capture_holder_ledger import ROOT

CASES = ((110, "410b16d5ea3eec5f666725c35850bb9ad6541b4e95"),
         (131, "418009b1c3297ed5b16490db174d131dc147ebf0ba"))


def generate(f, cache):
    block, parent = f["block"], f["parentHeader"]
    older = []
    for n in range(block["number"] - 6, block["number"] - 3):
        b = block_fixture(cache.request("earlier signed block", PRIMARY + "/getblockbynum", {"num": n}))
        infos = cache.request("earlier receipt rows", PRIMARY + "/gettransactioninfobyblocknum", {"num": n})
        if (b["number"] != n or [r.get("id") for r in infos] != [t["txID"] for t in b["transactions"]]
                or any(r.get("blockNumber") != n or r.get("blockTimeStamp") != b["timestamp"] or not isinstance(r.get("receipt"), dict) for r in infos)
                or (older and older[-1]["block"]["blockID"] != b["parentHash"])):
            raise ValueError("unbound approval-window receipt set")
        older.append({"block": b, "infos": infos})
    # TronGrid sometimes reserializes native protobufs in its account index. Use the index
    # for discovery only; the canonical signed block is authoritative for identity and bytes.
    hbytes = gzip.decompress((ROOT / 'test/differential/testdata' / f['source']['administrativeEvidence']).read_bytes())
    if hashlib.sha256(hbytes).hexdigest() != f['source']['historySHA256']:
        raise ValueError('unbound previous history')
    blocks = [r['block'] for r in older + json.loads(hbytes)['prior']] + [block]
    canonical = {t['txID']: (b['number'], b['timestamp'], t['rawDataHex']) for b in blocks for t in b['transactions']}
    accounts = []
    for i, who in CASES:
        query = {"account_identifier": {"address": who}, "block_identifier": {"number": parent["number"], "hash": parent["blockID"]}}
        balances = [cache.request("anchored liquid balance", b + "/getaccountbalance", query) for b in (PRIMARY, SECONDARY)]
        if balances[0] != balances[1] or type(balances[0].get("balance")) is not int:
            raise ValueError("missing or inconsistent historical balance")
        last = balances[0]["block_identifier"]
        anchor = header_fixture(cache.request("balance anchor", PRIMARY + "/getblock", {"id_or_num": str(last["number"]), "detail": False}))
        if anchor["number"] > parent["number"] or (anchor["number"], anchor["blockID"]) != (last["number"], last["hash"]):
            raise ValueError("wrong balance trace anchor")
        # One complete positive page of all normal incoming and outgoing activity.
        q = dict(only_confirmed="true", min_timestamp=0, max_timestamp=block["timestamp"], order_by="block_timestamp,asc", limit=200)
        url = "https://api.trongrid.io/v1/accounts/" + who + "/transactions?" + urlencode(q)
        r = cache.request("confirmed address history", url)
        rows, meta = r.get("data"), r.get("meta", {})
        if (r.get("success") is not True or not isinstance(rows, list) or meta.get("page_size") != len(rows)
                or not 0 < len(rows) < 200 or meta.get("fingerprint") or meta.get("links", {}).get("next")):
            raise ValueError("incomplete approval account history")
        activities = []
        for t in rows:
            n, ts, signed = canonical[t['txID']]
            if ((t['blockNumber'], t['block_timestamp']) != (n, ts)
                    or hashlib.sha256(bytes.fromhex(signed)).hexdigest() != t['txID']):
                raise ValueError('indexed activity does not match canonical block')
            activities.append(dict(block=t["blockNumber"], timestamp=t["block_timestamp"], txID=t["txID"]))
        if block["transactions"][i]["txID"] not in [a["txID"] for a in activities]:
            raise ValueError("missing target positive control")
        birth = cache.request("immutable account creation time", PRIMARY + "/getaccount", {"address": who})
        # java-tron records latestBlockHeaderTimestamp (the parent) at account creation.
        first = next(b for b in blocks if b['number'] == activities[0]['block'])
        prev = next((b for b in blocks if b['blockID'] == first['parentHash']), None)
        if prev is None:
            prev = header_fixture(cache.request('activation parent header', PRIMARY + '/getblock', {'id_or_num': str(first['number']-1), 'detail': False}))
        if (prev['blockID'] != first['parentHash'] or prev['number'] + 1 != first['number']
                or birth.get('address') != who or birth.get('create_time') != prev['timestamp']):
            raise ValueError('reported account birth disagrees with activation parent')
        accounts.append(dict(index=i, owner=who, query=query, balances=balances, balanceAnchor=anchor,
                             historyURL=url, pageSize=meta["page_size"], hasNext=False, history=activities,
                             createTime=birth["create_time"], birthParent={k: v for k, v in prev.items() if k != "transactions"}))
    return dict(schemaVersion=1, target=block["blockID"], parent=parent["blockID"],
                balanceNodes=[PRIMARY, SECONDARY], earlier=older, accounts=accounts)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fetch", action="store_true")
    p.add_argument("--cache-dir", type=Path, default=ROOT / ".cache/approval-history/raw")
    p.add_argument("--out", type=Path, default=ROOT / ".cache/approval-history/contract_block_approvals.json.gz")
    a = p.parse_args()
    f = json.loads((ROOT / "test/differential/testdata/contract_block.json").read_bytes())
    d = generate(f, Capture(a.cache_dir, a.fetch))
    raw = (json.dumps(d, separators=(",", ":"), sort_keys=True) + "\n").encode()
    a.out.parent.mkdir(exist_ok=True, parents=True)
    with tempfile.NamedTemporaryFile(dir=a.out.parent, delete=False) as out:
        with gzip.GzipFile(filename="", fileobj=out, mode="wb", mtime=0) as z:
            z.write(raw)
    Path(out.name).replace(a.out)
    print(f"{len(d['accounts'])} accounts, {sum(len(b['infos']) for b in d['earlier'])} additional receipt rows, SHA-256 {hashlib.sha256(raw).hexdigest()}")


if __name__ == "__main__":
    main()
