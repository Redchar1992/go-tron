#!/usr/bin/env python3
"""Capture the deployment and administrative history used by the mainnet USDT replay.

Default: rebuild from a local cache; --fetch makes bounded public read-only requests.
Output is staged outside testdata unless explicitly selected.
"""
import argparse
import gzip
import hashlib
import json
import tempfile
from pathlib import Path
from urllib.parse import urlencode

from capture_contract_block import block_fixture, header_fixture, receipt_fixture
from capture_holder_ledger import Cache, ROOT, TOKEN

PRIMARY = "http://13.228.119.63:8090/wallet"
SECONDARY = "http://18.139.193.235:8090/wallet"
CONFIRMED = "https://api.trongrid.io/walletsolidity"
EVENTS = "https://api.trongrid.io/v1/contracts/" + TOKEN + "/events"
BLACKLIST = "https://apilist.tronscanapi.com/api/stableCoin/blackList"
CASES = (("deploy", 8418292, "3b27180746e68744e5e2e981ae6fa54d502f2aa6e18b8a98824fd1a69069d55a"),
         ("ownership", 29525861, "03b0577b46f116844701ec9cf8c7e9ccea9f0a7dc85638035130dcff89a2aebd"))
SENDER = "TNXoiAJ3dct8Fjg4M9fkLFh9S2v9TXc32G"
CONTROL = "TZACYaKBQfwC5JdLh9xRBHisJ4teEQNywo"
CONTROL_TX = "c8295ff7bd54d45b491f532ff908e4e0a8253456e164994020e83ad958b8b926"


class Capture(Cache):
    def request(self, name, url, body=None):
        # Request-addressing prevents reuse of the right variable name from the wrong height.
        path = self.path / self.key(url, body)
        if path.exists():
            raw = path.read_bytes()
        elif self.fetch:
            raw = self.fetch_bytes(url, body)
            obj = json.loads(raw)
            bulk = url.endswith("/gettransactioninfobyblocknum")
            if (bulk and (not isinstance(obj, list) or not obj)) or (not bulk and
                    (not isinstance(obj, dict) or not obj or obj.get("Error") or obj.get("error") or obj.get("success") is False)):
                raise ValueError(f"invalid response for {name}")
            with tempfile.NamedTemporaryFile(dir=self.path, delete=False) as tmp:
                tmp.write(raw)
            Path(tmp.name).replace(path)
        else:
            raise ValueError(f"{name}: uncached read; use --fetch")
        return json.loads(raw)


def generate(target, cache):
    cases = {}
    for name, height, tx_id in CASES:
        body = cache.request(name + "-block", PRIMARY + "/getblockbynum", {"num": height})
        parent = cache.request(name + "-parent", PRIMARY + "/getblock", {"id_or_num": str(height - 1), "detail": False})
        block, parent = block_fixture(body), header_fixture(parent)
        if block["number"] != height or parent["number"] != height - 1 or block["parentHash"] != parent["blockID"]:
            raise ValueError(f"{name}: wrong block branch")
        hits = [(i, x) for i, x in enumerate(body["transactions"]) if x["txID"] == tx_id]
        if len(hits) != 1 or hashlib.sha256(bytes.fromhex(hits[0][1]["raw_data_hex"])).hexdigest() != tx_id:
            raise ValueError(f"{name}: wrong transaction")
        index, tx = hits[0]
        account = tx["raw_data"]["contract"][0]["parameter"]["value"]["owner_address"]
        info = cache.request(name + "-receipt", PRIMARY + "/gettransactioninfobyid", {"value": tx_id})
        receipt_fixture(info, block, tx_id)  # require exact ID, height, timestamp and explicit VM result
        balances = []
        for source in (PRIMARY, SECONDARY):
            query = {"account_identifier": {"address": account},
                     "block_identifier": {"number": height - 1, "hash": parent["blockID"]}}
            balances.append(cache.request(name + "-native", source + "/getaccountbalance", query))
        if balances[0] != balances[1] or balances[0].get("balance", 0) <= 0:
            raise ValueError(f"{name}: missing or contradictory parent balances")
        last = balances[0]["block_identifier"]
        anchor = parent if last["hash"] == parent["blockID"] else header_fixture(cache.request(
            name + "-last-change", PRIMARY + "/getblock", {"id_or_num": str(last["number"]), "detail": False}))
        if anchor["number"] != last["number"] or anchor["blockID"] != last["hash"] or anchor["number"] > parent["number"]:
            raise ValueError(f"{name}: incorrect balance trace anchor")
        trace = cache.request(name + "-balance-trace", PRIMARY + "/getblockbalance", {"number": height, "hash": block["blockID"]})
        if trace.get("block_identifier") != {"number": height, "hash": block["blockID"]}:
            raise ValueError(f"{name}: missing or incorrect block balance trace")
        cases[name] = {"block": block, "parent": parent, "index": index, "txID": tx_id, "info": info,
                       "parentBalances": balances, "balanceAnchor": anchor, "trace": trace}
    begin, end = cases["deploy"]["block"]["timestamp"], target["block"]["timestamp"]
    events = []
    for name in ("OwnershipTransferred", "Params", "Deprecate", "Pause", "Unpause"):
        url = EVENTS + "?" + urlencode(dict(only_confirmed="true", event_name=name, min_block_timestamp=begin,
                                            max_block_timestamp=end, limit=200, order_by="block_timestamp,asc"))
        reply = cache.request("events-" + name, url)
        rows, meta = reply.get("data"), reply.get("meta", {})
        if (reply.get("success") is not True or not isinstance(rows, list) or meta.get("page_size") != len(rows)
                or meta.get("fingerprint") or meta.get("links", {}).get("next") or len(rows) >= 200):
            raise ValueError(f"{name}: incomplete historical event interval")
        if any(e["event_name"] != name or e["contract_address"] != TOKEN or not begin <= e["block_timestamp"] <= end for e in rows):
            raise ValueError(f"{name}: filter not honored")
        events.append({"name": name, "query": url, "rows": rows, "pageSize": meta["page_size"], "hasNext": False})
    blacklist = []
    for who in (SENDER, CONTROL):
        url = BLACKLIST + "?" + urlencode(dict(tokenAddress=TOKEN, blackAddress=who, sort=2, direction=1, start=0, limit=20))
        reply = cache.request("blacklist-" + who, url)
        if (not isinstance(reply.get("data"), list) or reply.get("total") != len(reply["data"]) or reply["total"] >= 20
                or any(r["blackAddress"] != who or r["contractAddress"] != TOKEN for r in reply["data"])):
            raise ValueError("incomplete or unfiltered blacklist history")
        blacklist.append({"holder": who, "query": url, "response": reply})
    control = cache.request("blacklist-control", PRIMARY + "/gettransactioninfobyid", {"value": CONTROL_TX})
    if control.get("id") != CONTROL_TX or control.get("receipt", {}).get("result") != "SUCCESS":
        raise ValueError("missing confirmed positive blacklist control")
    prices = []
    for base in (PRIMARY, CONFIRMED):
        prices.append({"base": base, "energy": cache.request("energy-prices", base + "/getenergyprices")["prices"],
                       "bandwidth": cache.request("bandwidth-prices", base + "/getbandwidthprices")["prices"]})
    # The holder ledger's last earlier direct transfer is at H-3. Retain all
    # signed block bodies and VM logs in between, not just an indexer's empty page.
    prior = []
    for n in range(target["block"]["number"] - 3, target["block"]["number"]):
        body = cache.request("prior-block", PRIMARY + "/getblockbynum", {"num": n})
        slim = block_fixture(body)
        infos = cache.request("prior-infos", PRIMARY + "/gettransactioninfobyblocknum", {"num": n})
        if (slim["number"] != n or not isinstance(infos, list) or
                [r.get("id") for r in infos] != [t["txID"] for t in slim["transactions"]] or
                any(r.get("blockNumber") != n or r.get("blockTimeStamp") != slim["timestamp"] or not isinstance(r.get("receipt"), dict) for r in infos)):
            raise ValueError("prior receipt identities do not match the signed block")
        if prior and slim["parentHash"] != prior[-1]["block"]["blockID"]:
            raise ValueError("discontinuous sender history")
        prior.append({"block": slim, "infos": infos})
    if prior[-1]["block"]["blockID"] != target["block"]["parentHash"]:
        raise ValueError("sender history does not reach the target parent")
    return {"schemaVersion": 1, "prior": prior, "through": {"number": target["block"]["number"], "blockID": target["block"]["blockID"],
                                            "timestamp": end},
            "sources": {"blocksReceiptsAndTraces": PRIMARY, "nativeBalances": [PRIMARY, SECONDARY]},
            "prices": prices, "cases": cases, "events": events, "blacklist": blacklist, "controlReceipt": control}


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fetch", action="store_true")
    p.add_argument("--cache-dir", type=Path, default=ROOT / ".cache/contract-history/raw")
    p.add_argument("--out", type=Path, default=ROOT / ".cache/contract-history/contract_block_history.json.gz")
    p.add_argument("--fixture", type=Path, default=ROOT / "test/differential/testdata/contract_block.json")
    a = p.parse_args()
    data = generate(json.loads(a.fixture.read_bytes()), Capture(a.cache_dir, a.fetch))
    a.out.parent.mkdir(exist_ok=True, parents=True)
    with a.out.open("wb") as out, gzip.GzipFile(filename="", fileobj=out, mode="wb", mtime=0) as z:
        z.write((json.dumps(data, separators=(",", ":"), sort_keys=True) + "\n").encode())
    print(f"captured {len(data['cases'])} signed cases, {len(data['events'])} historical event windows")


if __name__ == "__main__":
    main()
