#!/usr/bin/env python3
"""Historical bounds for one zero-budget caller. Never use the target outcome as a state input."""
import argparse
import gzip
import hashlib
import json
from pathlib import Path
import tempfile
from urllib.parse import urlencode, urlsplit

from capture_contract_block import header_fixture, tx_fixture
from capture_contract_history import Capture, PRIMARY, SECONDARY
from capture_delegation_clocks import NODES
from capture_holder_ledger import ROOT

INDEX = 125
OWNER = "4152a9fedf02d2ca7ac9610e93bc3c0ab0bdda6447"
BASE58 = "THWJ4Hm5mEdn7ap39tyn39rKJeUZG4gshd"
ACCOUNT_API = "https://api.trongrid.io/v1/accounts/" + BASE58 + "/transactions"


def observe(root, fetch, source, target):
    initial = Capture(root / urlsplit(source).hostname, fetch)
    before = header_fixture(initial.request("before", source + "/getblock", {"detail": False}))
    calls = Capture(initial.path / before["blockID"], fetch)
    calls.last = initial.last
    tip, account = (source + "/getblock", {"detail": False}), (source + "/getaccount", {"address": OWNER})
    if (calls.path / calls.key(*tip)).exists() and not (calls.path / calls.key(*account)).exists():
        raise ValueError("cannot fill a missing observation after the bracket has closed")
    check = header_fixture(calls.request("canonical target", source + "/getblock",
                                         {"id_or_num": str(target["number"]), "detail": False}))
    if check != {k: target[k] for k in check} or before["number"] <= target["number"]:
        raise ValueError("wrong target branch")
    who = calls.request("solid account", source + "/getaccount", {"address": OWNER})
    if who.get("address") != OWNER or not isinstance(who.get("frozenV2"), list) or not isinstance(who.get("account_resource"), dict):
        raise ValueError("missing native account or resource message")
    after = header_fixture(calls.request("after", source + "/getblock", {"detail": False}))
    if after["number"] < before["number"]:
        raise ValueError("observations moved backwards")
    # Historical inference uses only durable fields; Wallet's later decayed usage is not an input.
    res = who["account_resource"]
    own = [s for s in who["frozenV2"] if s.get("type") == "ENERGY"]
    if len(own) != 1:
        raise ValueError("missing/ambiguous frozenV2 ENERGY entry")
    principal = [res.get("frozen_balance_for_energy", {}).get("frozen_balance", 0),
                 res.get("acquired_delegated_frozen_balance_for_energy", 0), own[0].get("amount", 0),
                 res.get("acquired_delegated_frozenV2_balance_for_energy", 0),
                 res.get("delegated_frozen_balance_for_energy", 0), res.get("delegated_frozenV2_balance_for_energy", 0)]
    # Keep the owner projection of this exact response, not a new tip query.
    # Only a separately closed update history can carry it back to the target.
    raw = (calls.path / calls.key(*account)).read_bytes()
    if who != json.loads(raw) or not isinstance(who.get("owner_permission"), dict):
        raise ValueError("unbound or missing owner permission")
    return dict(source=source, before=before, after=after, target=check, address=who["address"],
                accountSHA256=hashlib.sha256(raw).hexdigest(), ownerPermission=who["owner_permission"],
                kind=who.get("type", "Normal"), created=who["create_time"],
                lastEnergyMS=res["latest_consume_time_for_energy"], principal=dict(zip(("selfV1", "incomingV1", "selfV2", "incomingV2", "outgoingV1", "outgoingV2"), principal)))


def generate(f, root, fetch):
    b, p = f["block"], f["parentHeader"]
    views = [observe(root, fetch, src, b) for src in NODES]
    through = max(v["after"]["timestamp"] for v in views)
    q = dict(only_from="true", only_confirmed="true", min_timestamp=b["timestamp"], max_timestamp=through,
             order_by="block_timestamp,asc", limit=200)
    url = ACCOUNT_API + "?" + urlencode(q)
    c = Capture(root / "wallet", fetch)
    page = c.request("closed outgoing history", url)
    rows, meta = page["data"], page["meta"]
    if (page.get("success") is not True or meta.get("page_size") != len(rows) or not 0 < len(rows) < q["limit"]
            or meta.get("fingerprint") or meta.get("links", {}).get("next")):
        raise ValueError("not a complete single page; no inference")
    history = []
    for t in rows:
        row = tx_fixture(t)
        del row["ret"]  # no outcome, fee or receipt selected the principal
        history.append(dict(tx=row, number=t["blockNumber"], timestamp=t["block_timestamp"]))
    body = {"account_identifier": {"address": OWNER}, "block_identifier": {"number": p["number"], "hash": p["blockID"]}}
    bals = [c.request("fixed parent balance", src+"/getaccountbalance", body) for src in (PRIMARY, SECONDARY)]
    if bals[0] != bals[1] or type(bals[0].get("balance")) is not int:
        raise ValueError("missing or contradictory historical parent balance")
    anchor = bals[0]["block_identifier"]
    hdr = header_fixture(c.request("balance change header", PRIMARY+"/getblock", {"id_or_num": str(anchor["number"]), "detail": False}))
    return dict(schemaVersion=1, parent=p["blockID"], target=b["blockID"], index=INDEX, owner=OWNER,
                txID=b["transactions"][INDEX]["txID"], views=views, query=url, rows=history, pageSize=meta["page_size"],
                hasNext=False, balanceQuery=body, balances=bals, balanceSources=[PRIMARY, SECONDARY], balanceAnchor=hdr)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fetch", action="store_true")
    p.add_argument("--cache-dir", type=Path, default=ROOT/".cache/fault-principal/raw")
    p.add_argument("--out", type=Path, default=ROOT/".cache/fault-principal/contract_block.principal.json.gz")
    a = p.parse_args()
    f = json.loads((ROOT/"test/differential/testdata/contract_block.json").read_bytes())
    obj = generate(f, a.cache_dir, a.fetch)
    raw = (json.dumps(obj, sort_keys=True, separators=(",", ":"))+"\n").encode()
    a.out.parent.mkdir(exist_ok=True, parents=True)
    with tempfile.NamedTemporaryFile(dir=a.out.parent, delete=False) as tmp:
        with gzip.GzipFile(filename="", fileobj=tmp, mode="wb", mtime=0) as z:
            z.write(raw)
    Path(tmp.name).replace(a.out)
    print("SHA-256", hashlib.sha256(raw).hexdigest(), "closed signed rows", len(obj["rows"]),
          "principal vectors", [v["principal"] for v in obj["views"]])


if __name__ == "__main__":
    main()
