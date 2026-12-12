#!/usr/bin/env python3
"""Historical energy activity for the signed sweep cohort. No historical state is synthesized."""
import argparse
import base64
import csv
import gzip
import json
from pathlib import Path
import subprocess
import tempfile
from urllib.parse import urlencode

from capture_contract_block import block_fixture, tx_fixture
from capture_holder_ledger import ROOT, RPC, TRANSFER, parse_log
from capture_internal_actions import fetch_sqd
from capture_ordered_transfers import CONTRACT, PacedCapture, sha
from capture_sweeps import PRIMARY, address58, select
from capture_transfer_window import PORTAL

DATA = ROOT / "test/differential/testdata"
N = 86495208
WINDOW = 28800
RECENT = 8192
START = N-WINDOW
LEDGER = 86483008


def interval(height, count):
    if count != WINDOW or height <= count:
        raise ValueError("expected the entire fixed parent window")
    return height-count, height-1


def check_page(page, first, target):
    """A descending page need not reach creation. It MUST pass the oldest covered block."""
    rows, meta = page["data"], page["meta"]
    more = bool(meta.get("fingerprint"))
    if (page.get("success") is not True or not 0 < len(rows) <= 200 or
            meta.get("page_size") != len(rows) or (more and len(rows) != 200) or
            more != bool(meta.get("links", {}).get("next"))):
        raise ValueError("missing or truncated address history")
    seen, kept, boundary = set(), [], None
    prev = target-1
    for t in rows:
        h, tid = t["blockNumber"], t["txID"]
        if not 0 < h <= prev or tid in seen:
            raise ValueError("unordered or repeated historical row")
        prev = h
        seen.add(tid)
        if h >= first:
            kept.append(t)
        elif boundary is None:
            boundary = t
    # A terminal page can have exactly 200 entries (#391). Even if there
    # is no cursor, a full page must cross the lower boundary.
    if len(rows) == 200 and not boundary:
        raise ValueError("address page may omit older transactions in window")
    return kept, boundary, more


def accounts_url(owner, timestamp):
    return "https://api.trongrid.io/v1/accounts/"+address58(owner)+"/transactions?"+urlencode(dict(
        only_confirmed="true", min_timestamp=0, max_timestamp=timestamp-1,
        order_by="block_timestamp,desc", limit=200))


def stream(cache, query):
    file = cache.path/cache.key(PORTAL, query)
    if not file.is_file():
        if not cache.fetch:
            raise ValueError("missing stream; use --fetch")
        raw = fetch_sqd(query)
        with tempfile.NamedTemporaryFile(dir=cache.path, delete=False) as tmp:
            tmp.write(raw)
        Path(tmp.name).replace(file)
    raw = file.read_bytes()
    return [json.loads(x) for x in raw.splitlines() if x], sha(raw)


def encode_headers(rows):
    # One fixed record per height, ascending. Parent references derive from the
    # preceding computed SHA-256, never the provider's block identifier.
    out = bytearray()
    for h in rows:
        address = bytes.fromhex(h["witnessAddress"])
        root = bytes.fromhex(h["txTrieRoot"])
        if len(address) != 21 or address[0] != 65 or len(root) != 32 or h["version"] != 37:
            raise ValueError("invalid historical header")
        out += h["timestamp"].to_bytes(8, "big")+bytes([h["version"]])+address+root
    return bytes(out)


def headers(cache, f):
    chain = {}
    for ext, pin in (("headers","headerEvidenceSHA256"),("hash-history","hashHistorySHA256")):
        raw = gzip.decompress((DATA/f"contract_block.{ext}.json.gz").read_bytes())
        if sha(raw) != f[pin]:
            raise ValueError("foreign ancestry")
        for h in json.loads(raw)["headers"]:
            chain[h["number"]] = dict(number=h["number"],hash=h["blockID"],parentHash=h["parentHash"],
                                      timestamp=h["timestamp"],txTrieRoot=h["txTrieRoot"])
    if sorted(chain) != list(range(N-RECENT,N)):
        raise ValueError("incomplete recent ancestry")
    lo = START
    while lo < N-RECENT:
        hi = min(lo+3599, N-RECENT-1)
        query = dict(type="tron", fromBlock=lo, toBlock=hi, includeAllBlocks=True, fields=dict(
            block=dict(number=True,hash=True,parentHash=True,timestamp=True,txTrieRoot=True,
                       version=True,witnessAddress=True)))
        batch,_ = stream(cache, query)
        if not 1 <= len(batch) <= hi-lo+1:
            raise ValueError("incomplete header stream")
        for row in batch:
            h = row["header"]
            if set(row) != {"header"} or h["number"] != lo:
                raise ValueError("gap in historical header stream")
            chain[lo] = h
            lo += 1
    newer = dict(parentHash=f["block"]["parentHash"],timestamp=f["block"]["timestamp"])
    for n in reversed(range(START,N)):
        h = chain[n]
        if h["hash"] != newer["parentHash"] or not h["timestamp"] < newer["timestamp"]:
            raise ValueError("fork or inverted historical time")
        newer = h
    return chain


def activity_query(first, last, owners, control=None):
    # Control extends the filter to a separate signed caller and known internal actions.
    trigger = sorted(owners)
    callers, receivers = set(owners), set(owners)
    if control:
        trigger.append(control[0])
        callers.add(control[1])
        receivers.add(CONTRACT)
    return dict(type="tron",fromBlock=first,toBlock=last,includeAllBlocks=True,
        fields=dict(block=dict(number=True,hash=True,parentHash=True,timestamp=True),
                    transaction=dict(transactionIndex=True,hash=True,type=True),
                    internalTransaction=dict(transactionIndex=True,hash=True,callerAddress=True,
                                             transferToAddress=True,note=True)),
        triggerSmartContractTransactions=[dict(owner=trigger)],
        internalTransactions=[dict(caller=sorted(callers)),dict(transferTo=sorted(receivers))])


def check_activity(rows, first, last, chain):
    if len(rows) != last-first+1:
        raise ValueError("short or long activity stream")
    hits = []
    for n,row in enumerate(rows,first):
        h = row["header"]
        if (not set(row) <= {"header","transactions","internalTransactions"} or
                any(h[k] != chain[n][k] for k in ("hash","number","parentHash","timestamp")) or
                row.get("internalTransactions")):
            raise ValueError("unbound history or internal resource activity")
        for t in row.get("transactions",[]):
            if t["type"] != "TriggerSmartContract":
                raise ValueError("unrecognized trigger")
            hits.append(dict(height=n,position=t["transactionIndex"],txID=t["hash"]))
    return hits


def usage_query(first, last, owners):
    return dict(type="tron", fromBlock=first, toBlock=last,
                fields=dict(block=dict(number=True,hash=True),
                            transaction=dict(transactionIndex=True,hash=True,type=True,
                                             energyUsage=True,energyUsageTotal=True,energyFee=True)),
                triggerSmartContractTransactions=[dict(owner=sorted(owners))])


def check_charges(rows, first, last, chain, hits):
    # This second index can return header-only progress markers. All call
    # positions, including those in the first/last block, must be accounted for.
    observed = {}
    previous = first-1
    for row in rows:
        h = row["header"]
        n = h["number"]
        if not previous < n <= last or chain[n]["hash"] != h["hash"]:
            raise ValueError("foreign or unordered energy reference")
        previous = n
        for t in row.get("transactions", []):
            stake = t["energyUsage"]
            key = (n,t["transactionIndex"],t["hash"])
            if (key in observed or t["type"] != "TriggerSmartContract" or
                    not isinstance(stake,str) or not stake.isdecimal() or int(stake) <= 0 or
                    stake != t["energyUsageTotal"] or t["energyFee"] not in (None,"0")):
                raise ValueError("invalid or mixed historical usage")
            observed[key] = int(stake)
    for call in hits:
        key = (call["height"],call["position"],call["txID"])
        if key not in observed:
            raise ValueError("missing independent charge")
        call["stake"] = observed.pop(key)
    if observed:
        raise ValueError("additional historical charges")


def activity(cache, f, native, calls, chain):
    owners = {x[2] for x in calls}
    signed = native["transactions"]
    def args(i):
        return signed[i]["raw_data"]["contract"][0]["parameter"]["value"]
    extra = args(538)["owner_address"],args(443)["contract_address"]
    q = activity_query(N,N,owners,extra)
    check,_ = stream(cache,q)
    want = [(i,signed[i]["txID"]) for i in [x[0] for x in calls]+[538]]
    if (len(check) != 1 or check[0]["header"]["hash"] != f["block"]["blockID"] or
            [(t["transactionIndex"],t["hash"]) for t in check[0]["transactions"]] != want):
        raise ValueError("unfiltered owner query")
    raw = gzip.decompress((DATA/f["source"]["internalActions"]).read_bytes())
    if sha(raw) != f["source"]["internalActionsSHA256"]:
        raise ValueError("invalid internal action companion")
    history, = [a["sqd"] for a in json.loads(raw)["blocks"] if a["sqd"]["header"]["number"] == N]
    subset = [{k:v[k] for k in q["fields"]["internalTransaction"]} for v in history["internalTransactions"]
              if v["callerAddress"] in q["internalTransactions"][0]["caller"]
              or v["transferToAddress"] in q["internalTransactions"][1]["transferTo"]]
    if len(subset) != 12 or subset != check[0]["internalTransactions"]:
        raise ValueError("missing internal positive controls")
    pages = []
    begin = START
    while begin < N:
        end = begin+(1800 if begin < N-21600 else 3600)-1
        q = activity_query(begin,end,owners)
        rows,digest = stream(cache,q)
        hits = check_activity(rows,begin,end,chain)
        charges, usage_digest = stream(cache,usage_query(begin,end,owners))
        check_charges(charges,begin,end,chain,hits)
        pages.append(dict(first=begin,last=end,internalHits=0,calls=hits,
                          sha256=digest,chargesSHA256=usage_digest))
        begin = end+1
    return pages


def confirmed_transfers(cache, chain, owners, f):
    # Corroborate every owner-filter hit with the earlier Transfer ledger or a
    # disjoint set of RPC queries, never with a target receipt.
    found = {}
    def record(h,stamp,bid,idx,tid,src,dst,qty):
        header = chain[h]
        if (header["timestamp"] != stamp*1000 or header["hash"] != bid or tid in found
                or "41"+src not in owners or qty <= 0):
            raise ValueError("foreign or repeated prior event")
        found[tid] = (h,idx,"41"+src,dst,qty)
    m = (DATA/"contract_block_sweeps_holders.json").read_bytes()
    packed = gzip.decompress((DATA/"contract_block_sweeps_holders.csv.gz").read_bytes())
    if sha(m) != f["source"]["sweepHolderSHA256"] or sha(packed) != json.loads(m)["csvSHA256"]:
        raise ValueError("wrong signed sweep ledger")
    for row in csv.reader(packed.decode("ascii").splitlines()[1:]):
        if int(row[0]) >= N:
            break
        if "41"+row[6] in owners:
            record(int(row[0]),int(row[1]),row[2],int(row[3]),row[5],row[6],row[7],int(row[8]))
    for n in range(START,LEDGER,5000):
        end = min(LEDGER-1,n+4999)
        topics = sorted("0x"+"0"*24+a[2:] for a in owners)
        args = dict(fromBlock=hex(n),toBlock=hex(end),address="0x"+CONTRACT[2:],topics=["0x"+TRANSFER,topics])
        body = dict(jsonrpc="2.0", method="eth_getLogs", params=[args], id=1)
        logs = cache.request("earlier outgoing transfers", RPC, body)["result"]
        if len(logs) >= 10000:
            raise ValueError("possibly truncated event response")
        for entry in logs:
            h,stamp,bid,idx,_,tid,src,dst,qty = parse_log(entry,n,end,CONTRACT[2:],{a[2:] for a in owners},"from")
            record(h,stamp,bid,idx,tid,src,dst,qty)
    return found


def build_accounts(cache, native, calls, chain, prior):
    accounts, pending = [], {}
    counts = set()
    ms = native["block_header"]["raw_data"]["timestamp"]
    for idx,tid,owner,_,_ in calls:
        url = accounts_url(owner,ms)
        reply = cache.request("confirmed address activity",url)
        kept,boundary,more = check_page(reply,START,N)
        rows = []
        for t in reversed(kept):
            h = t["blockNumber"]
            if t["block_timestamp"] != chain[h]["timestamp"] or t["txID"] in counts:
                raise ValueError("conflicting historical timestamp or repeated ID")
            counts.add(t["txID"])
            c, = t["raw_data"]["contract"]
            v = c["parameter"]["value"]
            tx = tx_fixture(t)
            if (sha(bytes.fromhex(tx["rawDataHex"])) != tx["txID"] or
                    tx["ret"] != [dict(ret="",contractRet="SUCCESS")]):
                raise ValueError(f"unconfirmed or reserialized activity {h}/{tx['txID']}")
            row = dict(number=h,tx=tx)
            if c["type"] == "TriggerSmartContract":
                event = prior.pop(t["txID"],None)
                if (not event or event[0] != h or event[2] != owner or v["owner_address"] != owner or
                        v["contract_address"] != CONTRACT or
                        v["data"] != "a9059cbb"+"0"*24+event[3]+f"{event[4]:064x}"):
                    raise ValueError("prior trigger not bound to an outgoing event")
                row["usage"] = dict(stake=t["energy_usage"],total=t["energy_usage_total"],fee=t["energy_fee"])
                row["eventPosition"] = event[1]
            if c["type"] == "TriggerSmartContract" or v.get("resource") == "ENERGY":
                pending.setdefault(h,[]).append(row)
            rows.append(row)
        older = None
        if boundary:
            older = dict(number=boundary["blockNumber"],timestamp=boundary["block_timestamp"],txID=boundary["txID"])
        accounts.append(dict(index=idx,txID=tid,owner=owner,query=url,pageSize=len(reply["data"]),
                             hasNext=more,older=older,rows=rows))
    if prior:
        raise ValueError("owner history omitted a Transfer")
    return accounts,pending


def inclusion(cache, chain, pending, proof):
    """Recompute complete txTrieRoots, then retain only the required branches."""
    batch, targets = [], []
    def flush():
        paths = json.loads(subprocess.check_output([proof],input=json.dumps(batch).encode(),timeout=25))
        if len(paths) != len(batch):
            raise ValueError("missing transaction proof")
        for siblings,row in zip(paths,targets):
            row["proof"]["siblings"] = siblings
        batch.clear()
        targets.clear()
    for n,items in sorted(pending.items()):
        b = block_fixture(cache.request("native activity block",PRIMARY+"/getblockbynum",dict(num=n)))
        if (b["blockID"] != chain[n]["hash"] or b["number"] != n or b["txTrieRoot"] != chain[n]["txTrieRoot"]
                or b["parentHash"] != chain[n]["parentHash"] or b["timestamp"] != chain[n]["timestamp"]):
            raise ValueError("transaction branch does not join header window")
        for row in items:
            index, = [i for i,t in enumerate(b["transactions"]) if t["txID"] == row["tx"]["txID"]]
            if b["transactions"][index] != row["tx"] or index != row.get("eventPosition",index):
                raise ValueError("indexed call differs from native transaction")
            row["proof"] = dict(position=index,count=len(b["transactions"]))
            batch.append(dict(block=b,index=index))
            targets.append(row)
            if len(batch) == 12:
                flush()
    if batch:
        flush()


def build(cache, out):
    f = json.loads((DATA/"contract_block.json").read_bytes())
    native = cache.request("target block",PRIMARY+"/getblockbynum",dict(num=N))
    if f["block"]["number"] != N or block_fixture(native) != f["block"]:
        raise ValueError("wrong signed target")
    calls,_ = select(native)
    chain = headers(cache,f)
    first,last = interval(f["block"]["number"],len(chain))
    older = encode_headers([chain[i] for i in range(first,N-RECENT)])
    pages = activity(cache,f,native,calls,chain)
    prior = confirmed_transfers(cache,chain,{x[2] for x in calls},f)
    if (len(prior) != 84 or sum(len(x["calls"]) for x in pages) != len(prior) or
            {c["txID"]:(c["height"],c["position"]) for x in pages for c in x["calls"]} !=
            {tid:event[:2] for tid,event in prior.items()}):
        raise ValueError("independent trigger filter and events disagree")
    accounts,pending = build_accounts(cache,native,calls,chain,prior)
    charges = {hit["txID"]:hit["stake"] for page in pages for hit in page["calls"]}
    for account in accounts:
        for row in account["rows"]:
            if "usage" not in row:
                continue
            expected = charges.pop(row["tx"]["txID"])
            if row["usage"] != dict(stake=expected,total=expected,fee=0):
                raise ValueError("independent index disagrees with account usage")
    if charges:
        raise ValueError("unmatched prior charges")
    with tempfile.TemporaryDirectory() as stage:
        proof = str(Path(stage)/"issueproof")
        subprocess.run(["go","build","-p=1","-o",proof,"./test/differential/cmd/issueproof"],
                       check=True,cwd=ROOT,timeout=90)
        inclusion(cache,chain,pending,proof)
    data = dict(schemaVersion=1,target=f["block"]["blockID"],parent=chain[last]["hash"],
                earlierParent=chain[first]["parentHash"],packedHeaders=base64.b64encode(older).decode("ascii"),
                activity=pages,accounts=accounts)
    raw = json.dumps(data,sort_keys=True,separators=(",",":")).encode()
    if len(raw) > 4 << 20:
        raise ValueError("oversize recovery evidence")
    f["energyActivitySHA256"] = sha(raw)
    out.mkdir(exist_ok=True,parents=True)
    (out/"contract_block.energy-activity.json.gz").write_bytes(gzip.compress(raw,mtime=0))
    (out/"contract_block.json").write_text(json.dumps(f,indent=2)+"\n")
    print(f"{len(chain)} headers, {len(accounts)} owners, {sum(map(len,pending.values()))} proofs in {len(pending)} blocks; SHA-256 {sha(raw)}")


if __name__ == "__main__":
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--cache-dir",type=Path,default=ROOT/".cache/sweep-activity/raw")
    ap.add_argument("--out-dir",type=Path,default=ROOT/".cache/sweep-activity")
    ap.add_argument("--fetch",action="store_true")
    options = ap.parse_args()
    build(PacedCapture(options.cache_dir,options.fetch),options.out_dir)
