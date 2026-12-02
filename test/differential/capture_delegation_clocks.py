#!/usr/bin/env python3
"""Capture later solid account clocks, never replay balances or usage from a later head."""
import argparse
import gzip
import hashlib
import json
import tempfile
from pathlib import Path
from urllib.parse import urlparse

from capture_contract_block import block_fixture, header_fixture
from capture_contract_history import Capture, PRIMARY
from capture_holder_ledger import ROOT

NODES = ["http://13.228.119.63:8091/walletsolidity", "http://18.139.193.235:8091/walletsolidity"]


def generate(f, directory, fetch=False):
    target, parent = f["block"], f["parentHeader"]
    body = Capture(directory, fetch).request("signed block", PRIMARY + "/getblockbynum", {"num": target["number"]})
    if block_fixture(body) != target or target["parentHash"] != parent["blockID"]:
        raise ValueError("unbound target block")
    cohort = {}
    for tx in body["transactions"]:
        op, = tx["raw_data"]["contract"]
        if op["type"] == "UnDelegateResourceContract":
            args = op["parameter"]["value"]
            channel = {"ENERGY": "energyLastMS", "BANDWIDTH": "bandwidthLastMS"}[args.get("resource", "BANDWIDTH")]
            cohort.setdefault(args["receiver_address"], set()).add(channel)
    if not cohort or len(cohort) > 128:
        raise ValueError("missing or excessive cohort")

    def observe(source, addresses):
        before_cache = Capture(directory / urlparse(source).hostname, fetch)
        before = header_fixture(before_cache.request("before", source + "/getnowblock", {}))
        view = Capture(before_cache.path / before["blockID"], fetch)
        view.last = before_cache.last
        end = Capture(view.path / "end", fetch)
        url, request = source + "/getblock", {"detail": False}
        closed = (end.path / end.key(url, request)).exists()
        old = header_fixture(view.request("historical header", url, {"id_or_num": str(target["number"]), "detail": False}))
        if old != header_fixture(body) or before["number"] <= target["number"]:
            raise ValueError("wrong solid branch")
        accounts = {}
        for who in addresses:
            u, q = source + "/getaccount", {"address": who}
            if closed and not (view.path / view.key(u, q)).exists():
                raise ValueError("cannot fill missing observations after closing the capture")
            raw = view.request("solid account", u, q)
            if raw.get("address") != who or type(raw.get("create_time")) is not int:
                raise ValueError("no account identity/birth evidence")
            # Wallet.getAccount converts the persisted raw slots to absolute milliseconds.
            # It also decays usage on read. The latter is NEVER an observed historical usage.
            accounts[who] = dict(address=who, createTime=raw["create_time"],
                energyLastMS=raw.get("account_resource", {}).get("latest_consume_time_for_energy", 0),
                bandwidthLastMS=raw.get("latest_consume_time", 0))
        end.last = view.last
        after = header_fixture(end.request("after", url, request))
        if after["number"] < before["number"] or (before["number"] == after["number"] and before != after):
            raise ValueError("unstable later observations")
        return dict(source=source, before=before, after=after, target=old, accounts=accounts)

    first = observe(NODES[0], cohort)
    # Re-observe every available exact candidate, plus two deterministic advanced-clock
    # controls. This is not a claim that all later accounts retain the target clock.
    hits = [k for k, lanes in cohort.items() if 0 < first["accounts"][k]["createTime"] < target["timestamp"]
            and any(first["accounts"][k][lane] == parent["timestamp"] for lane in lanes)]
    controls = [k for k in cohort if k not in hits][:2]
    second = observe(NODES[1], hits + controls)
    return dict(schemaVersion=1, target=target["blockID"], parent=parent["blockID"], views=[first, second])


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fixture", type=Path, default=ROOT/"test/differential/testdata/contract_block.json")
    p.add_argument("--cache-dir", type=Path, default=ROOT/".cache/delegation-clocks/raw")
    p.add_argument("--out", type=Path, default=ROOT/".cache/delegation-clocks/contract_block.delegation.json.gz")
    p.add_argument("--fetch", action="store_true")
    a = p.parse_args()
    data = generate(json.loads(a.fixture.read_bytes()), a.cache_dir, a.fetch)
    raw = (json.dumps(data, sort_keys=True, separators=(",", ":")) + "\n").encode()
    a.out.parent.mkdir(exist_ok=True, parents=True)
    with tempfile.NamedTemporaryFile(dir=a.out.parent, delete=False) as out:
        with gzip.GzipFile(filename="", fileobj=out, mode="wb", mtime=0) as z:
            z.write(raw)
    Path(out.name).replace(a.out)
    print("SHA-256", hashlib.sha256(raw).hexdigest(), "solid account observations:",
          [len(v["accounts"]) for v in data["views"]])


if __name__ == "__main__":
    main()
