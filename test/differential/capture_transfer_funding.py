#!/usr/bin/env python3
"""Capture parent liquid balances + blacklist evidence for a scoped USDT transfer cohort.
Cache-only unless --fetch is specified. Stages a companion, never changes the block or its receipts.
"""
import argparse
import csv
import gzip
import hashlib
import io
import json
import tempfile
from pathlib import Path
from urllib.parse import urlencode

from Crypto.Hash import keccak

from capture_contract_block import block_fixture, header_fixture, tx_fixture
from capture_contract_history import BLACKLIST, CONTROL_TX, PRIMARY, SECONDARY, Capture
from capture_holder_ledger import ROOT, RPC, TOKEN
from capture_contract_corpus import base58_hex


def address58(addr):
    raw = bytes.fromhex(addr)
    if len(raw) != 21 or raw[0] != 0x41:
        raise ValueError("expected a mainnet address")
    full = raw + hashlib.sha256(hashlib.sha256(raw).digest()).digest()[:4]
    value, result = int.from_bytes(full, "big"), ""
    while value:
        value, digit = divmod(value, 58)
        result = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"[digit] + result
    return result


def membership(cache, block, cases, ledger, *, preceding=False, guard_from=None):
    """An earlier or later independent successful transfer needs the same sender guard. Do not use the target's success."""
    m = json.loads(ledger.read_bytes())
    raw = gzip.decompress(ledger.with_suffix(".csv.gz").read_bytes())
    if (hashlib.sha256(raw).hexdigest() != m["csvSHA256"] or m["anchors"][2]["blockID"] != block["blockID"]
            or m["token"] != TOKEN):
        raise ValueError("unbound holder ledger")
    pending = {c["owner"] for c in cases}
    follows = []
    # Retain a single nearest independent event per caller, not the entire
    # high-activity CSV as a list of dictionaries.
    nearest = {}
    for row in csv.DictReader(io.TextIOWrapper(io.BytesIO(raw), encoding="ascii")):
        owner, n = "41" + row["from"], int(row["height"])
        if owner not in pending:
            continue
        if preceding and n < block["number"]:
            nearest[owner] = row
        elif not preceding and n > block["number"]:
            nearest.setdefault(owner, row)
    for owner, row in sorted(nearest.items(), key=lambda x: (int(x[1]["height"]), int(x[1]["logIndex"])),
                             reverse=preceding):
        n, txid = int(row["height"]), row["txID"]
        tx = cache.request("independent signed transfer", PRIMARY + "/gettransactionbyid", {"value": txid})
        info = cache.request("independent transfer receipt", PRIMARY + "/gettransactioninfobyid", {"value": txid})
        header = header_fixture(cache.request("independent transfer header", PRIMARY + "/getblock", {"id_or_num": str(n), "detail": False}))
        if (tx["txID"] != txid or hashlib.sha256(bytes.fromhex(tx["raw_data_hex"])).hexdigest() != txid
                or info.get("id") != txid or info.get("receipt", {}).get("result") != "SUCCESS"
                or info.get("blockNumber") != n or header["blockID"] != row["blockID"] or header["timestamp"] != info.get("blockTimeStamp")):
            raise ValueError("independent signed transaction does not match confirmed holder ledger")
        follows.append(dict(owner=owner, tx=tx_fixture(tx), info=info, header=header))
        pending.remove(owner)
    if pending or not follows:
        raise ValueError("no independent transfer for every sender")
    topics = ["0x" + keccak.new(digest_bits=256, data=s).hexdigest() for s in
              (b"AddedBlackList(address)", b"RemovedBlackList(address)")]
    heights = [block["number"]] + [x["header"]["number"] for x in follows]
    first, last = min(heights), max(heights)
    if guard_from is not None:
        if not preceding or not 0 < guard_from <= first:
            raise ValueError("shortened historical guard interval")
        first = guard_from
    if last - first > 30000:
        raise ValueError("independent transfer outside bounded day")
    intervals = [(73882652, 73882652)]  # receipt-backed positive control using the same query
    intervals += [(n, min(n + 1499, last)) for n in range(first, last + 1, 1500)]
    ranges = []
    for i, (start, end) in enumerate(intervals):
        filt = dict(fromBlock=hex(start), toBlock=hex(end), address="0x" + base58_hex(TOKEN)[2:], topics=[topics])
        logs = cache.rpc("eth_getLogs", [filt])
        if (not isinstance(logs, list) or (i == 0 and not any(x["transactionHash"] == "0x" + CONTROL_TX for x in logs))
                or (i != 0 and logs)):
            raise ValueError("cannot establish a change-free blacklist interval")
        ranges.append(dict(filter=filt, logs=logs))
    return {"rpc": RPC, "precedes" if preceding else "follows": follows, "ranges": ranges}


def linked_headers(fixture, recent, older, distance):
    """Use only header projections bound to the target and walk back from its parent."""
    if hashlib.sha256(recent).hexdigest() != fixture["headerEvidenceSHA256"]:
        raise ValueError("wrong linked header source")
    chain = json.loads(recent)["headers"]
    if older is not None:
        if hashlib.sha256(older).hexdigest() != fixture["hashHistorySHA256"]:
            raise ValueError("wrong extended header source")
        chain.extend(json.loads(older)["headers"])
    if not 0 <= distance < len(chain) or chain[0]["blockID"] != fixture["parentHeader"]["blockID"]:
        raise ValueError("balance record outside rehashed header interval")
    return list(reversed(chain[:distance+1]))


def capture(fixture, indices, cache, ledger, *, recent=None, older=None, preceding=False, guard_from=None):
    block, parent = fixture["block"], fixture["parentHeader"]
    body = cache.request("signed target", PRIMARY + "/getblockbynum", {"num": block["number"]})
    if block_fixture(body) != block or parent["blockID"] != block["parentHash"] or parent["number"] + 1 != block["number"]:
        raise ValueError("wrong native block or parent")
    if not indices or indices != sorted(set(indices)) or indices[0] < 0 or indices[-1] >= len(block["transactions"]):
        raise ValueError("need distinct, ordered signed transaction indices")
    cases = []
    for i in indices:
        tx = body["transactions"][i]
        contracts = tx["raw_data"]["contract"]
        if len(contracts) != 1 or contracts[0]["type"] != "TriggerSmartContract":
            raise ValueError(f"{i}: not a direct trigger")
        op = contracts[0]["parameter"]["value"]
        if (op["contract_address"] != base58_hex(TOKEN) or len(op["data"]) != 136 or
                not op["data"].startswith("a9059cbb") or op.get("call_value", 0) or op.get("call_token_value", 0)):
            raise ValueError(f"{i}: not a zero-native-value USDT transfer")
        owner = op["owner_address"]
        query = {"account_identifier": {"address": owner},
                 "block_identifier": {"number": parent["number"], "hash": parent["blockID"]}}
        replies = [cache.request("parent liquid balance", ep + "/getaccountbalance", query)
                   for ep in (PRIMARY, SECONDARY)]
        if replies[0] != replies[1] or type(replies[0].get("balance")) is not int or replies[0]["balance"] <= 0:
            raise ValueError(f"{i}: missing or conflicting positive parent balance")
        addr58 = address58(owner)
        url = BLACKLIST + "?" + urlencode(dict(tokenAddress=TOKEN, blackAddress=addr58, sort=2,
                                                direction=1, start=0, limit=20))
        blacklist = cache.request("sender blacklist interval", url)
        if type(blacklist.get("total")) is not int or blacklist["total"] != 0 or blacklist.get("data") != []:
            raise ValueError(f"{i}: not an explicitly empty blacklist history")
        cases.append(dict(index=i, txID=tx["txID"], owner=owner, query=query, balances=replies,
                          blacklist=dict(holder=addr58, query=url, response=blacklist)))
    first = min(case["balances"][0]["block_identifier"]["number"] for case in cases)
    distance = parent["number"] - first
    if recent is not None:
        headers = linked_headers(fixture, recent, older, distance)
    else:
        if not 0 <= distance <= 128:
            raise ValueError("balance record outside bounded canonical header walk")
        headers = [header_fixture(cache.request("last change chain", PRIMARY + "/getblock",
                                                {"id_or_num": str(n), "detail": False}))
                   for n in range(first, parent["number"])]
        headers.append(parent)
    for j, header in enumerate(headers):
        if header["number"] != first + j or (j and header["parentHash"] != headers[j - 1]["blockID"]):
            raise ValueError("disconnected last-change header chain")
    for case in cases:
        record = case["balances"][0]["block_identifier"]
        if not first <= record["number"] <= parent["number"] or headers[record["number"] - first]["blockID"] != record["hash"]:
            raise ValueError("balance record not on target parent chain")
    return dict(schemaVersion=1, parent=parent["blockID"], target=block["blockID"],
                balanceNodes=[PRIMARY, SECONDARY], cases=cases, headers=headers,
                membership=membership(cache, block, cases, ledger, preceding=preceding, guard_from=guard_from))


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fixture", type=Path, default=ROOT / "test/differential/testdata/contract_block.json")
    p.add_argument("--holder-ledger", type=Path, default=ROOT / "test/differential/testdata/contract_block_liquid_holders.json")
    p.add_argument("--index", type=int, action="append", help="repeat in block order; default: 5, 6")
    p.add_argument("--cache-dir", type=Path, default=ROOT / ".cache/transfer-funding/raw")
    p.add_argument("--out", type=Path, default=ROOT / ".cache/transfer-funding/contract_block_liquid.json")
    p.add_argument("--fetch", action="store_true")
    a = p.parse_args()
    evidence = capture(json.loads(a.fixture.read_bytes()), a.index or [5, 6], Capture(a.cache_dir, a.fetch), a.holder_ledger)
    data = (json.dumps(evidence, indent=2, sort_keys=True) + "\n").encode()
    a.out.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(dir=a.out.parent, delete=False) as tmp:
        tmp.write(data)
    Path(tmp.name).replace(a.out)
    print(f"{len(evidence['cases'])} liquid balances; {len(evidence['headers'])} parent-linked headers; SHA-256 {hashlib.sha256(data).hexdigest()}")


if __name__ == "__main__":
    main()
