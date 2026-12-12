#!/usr/bin/env python3
"""Capture an ordered, independently reconciled TRON USDT holder-day ledger.

Run for the checked-in cohort with --fetch. Default is offline cache-only.
Writes staging artifacts, never substitutes latest state, and does not update the block fixture.
"""
import argparse
import csv
import gzip
import hashlib
import io
import json
import os
import re
import subprocess
import tempfile
import time
from pathlib import Path
from urllib.parse import urlencode

from capture_contract_corpus import base58_hex

ROOT = Path(__file__).resolve().parents[2]
RPC = "https://api.trongrid.io/jsonrpc"
DAILY = "https://apilist.tronscanapi.com/api/account/holderToken/asset/changeBalance"
TOKEN = "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
TRANSFER = "ddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
DAY = 86_400
HOLDERS = ("TNXoiAJ3dct8Fjg4M9fkLFh9S2v9TXc32G", "TSZX1URjdW1KLK1u2xHsvpM5Gh8mviADHj",
           "TYkb8eDzCkUT1EiqooEykrk4TJkHAxkTeQ", "TG7k6APuBX8KhpAFwdQCmHP2PaFsF18f29")
COLUMNS = ["height", "timestampSeconds", "blockID", "transactionIndex", "logIndex", "txID", "from", "to", "rawAmount"]


def hexdata(value, size):
    if not isinstance(value, str) or not re.fullmatch("0x[0-9a-f]{" + str(size * 2) + "}", value):
        raise ValueError(f"invalid {size}-byte RPC value")
    return value[2:]


def quantity(value):
    if not isinstance(value, str) or not re.fullmatch(r"0x(?:0|[1-9a-f][0-9a-f]*)", value):
        raise ValueError("missing or malformed RPC quantity")
    return int(value, 16)


def raw_amount(value):
    if not isinstance(value, str) or not re.fullmatch(r"0|[1-9][0-9]*", value) or int(value).bit_length() > 256:
        raise ValueError("invalid unsigned token amount")
    return int(value)


class Cache:
    """Request-addressed cache; publish only complete, successful JSON responses."""

    def __init__(self, path, fetch):
        self.path, self.fetch, self.last = path, fetch, 0.0
        path.mkdir(exist_ok=True, parents=True)

    @staticmethod
    def key(url, body):
        data = json.dumps([url, body], sort_keys=True, separators=(",", ":")).encode()
        return hashlib.sha256(data).hexdigest() + ".json"

    retry_delay = 12

    def fetch_bytes(self, url, body):
        headers = "Content-Type: application/json\n"
        key = os.environ.get("TRON_PRO_API_KEY") if url == RPC else None
        if key:
            if "\n" in key or "\r" in key:
                raise ValueError("invalid API-key header")
            headers += "TRON-PRO-API-KEY: " + key + "\n"
        # Keep credentials out of argv. No redirects or host/key rotation.
        command = ["curl", "-sS", "--compressed", "--max-time", "75", "--max-filesize", str(20 << 20),
                   "-w", "\n%{http_code}", url, "-H", "@-"]
        if body is not None:
            command += ["--data-binary", json.dumps(body)]
        for attempt in range(3):
            time.sleep(max(0, 8 - (time.monotonic() - self.last)))
            self.last = time.monotonic()
            wire = subprocess.check_output(command, input=headers.encode())
            raw, code = wire.rsplit(b"\n", 1)
            if code == b"200":
                return raw
            wait = re.search(rb"suspended for (\d+) s", raw[:1024])
            if code != b"429" or not wait or int(wait[1]) > 60 or attempt == 2:
                raise ValueError(f"HTTP {code.decode()}; stopped without using a partial ledger")
            time.sleep(max(int(wait[1]), self.retry_delay * (attempt + 1)))

    def read(self, url, body=None):
        path = self.path / self.key(url, body)
        raw = None
        if path.exists():
            response = json.loads(path.read_bytes())
        elif self.fetch:
            raw = self.fetch_bytes(url, body)
            response = json.loads(raw)
        else:
            raise ValueError(f"cache miss: {path.name}; use --fetch for public read-only requests")

        if not isinstance(response, dict):
            raise ValueError("not a JSON response object")
        if body is not None:
            if response.get("id") != 1 or "error" in response or "result" not in response:
                raise ValueError("invalid RPC response")
        elif not isinstance(response.get("data"), list) or response.get("success") is False:
            raise ValueError("missing rows or unsuccessful indexer response")
        if raw is not None:
            # A killed fetch must not leave a truncated cache hit on the next run.
            with tempfile.NamedTemporaryFile(dir=self.path, delete=False) as tmp:
                try:
                    tmp.write(raw)
                    tmp.close()
                    os.replace(tmp.name, path)
                finally:
                    Path(tmp.name).unlink(missing_ok=True)
        return response if body is None else response["result"]

    def rpc(self, method, params):
        return self.read(RPC, {"jsonrpc": "2.0", "id": 1, "method": method, "params": params})


def parse_log(e, start, end, token, holders, direction):
    height, ts, tx_index, log_index = (quantity(e[k]) for k in
                                      ("blockNumber", "blockTimestamp", "transactionIndex", "logIndex"))
    block, tx = hexdata(e["blockHash"], 32), hexdata(e["transactionHash"], 32)
    topics = [hexdata(x, 32) for x in e["topics"]]
    if (e.get("removed") is not False or not start <= height <= end or int(block[:16], 16) != height or
            hexdata(e["address"], 20) != token or len(topics) != 3 or topics[0] != TRANSFER or
            any(x[:24] != "0" * 24 for x in topics[1:])):
        raise ValueError("not a confirmed Transfer for the requested range/token")
    sender, receiver = topics[1][24:], topics[2][24:]
    if (sender if direction == "from" else receiver) not in holders:
        raise ValueError("wrong holder/direction in indexed log")
    return height, ts, block, tx_index, log_index, tx, sender, receiver, int(hexdata(e["data"], 32), 16)


def nontransfer_checks(cache, b, day):
    """A Transfer-only balance ledger is not valid across unmodeled mint/burn or migration."""
    endpoint = f"https://api.trongrid.io/v1/contracts/{TOKEN}/events"
    tests = [("Transfer", b["timestamp"], b["timestamp"], 2)]
    tests.extend((name, day * 1000, (day + DAY) * 1000 - 1, 200)
                 for name in ("DestroyedBlackFunds", "Issue", "Redeem", "Deprecate"))
    captured = []
    ids = {tx["txID"] for tx in b["transactions"]}
    for name, start, end, limit in tests:
        query = urlencode(dict(only_confirmed="true", event_name=name, min_block_timestamp=start,
                               max_block_timestamp=end, limit=limit, order_by="block_timestamp,asc"))
        url = endpoint + "?" + query
        reply = cache.read(url)
        rows, meta = reply.get("data"), reply.get("meta", {})
        if reply.get("success") is not True or not isinstance(rows, list) or meta.get("page_size") != len(rows):
            raise ValueError(f"incomplete {name} query")
        more = bool(meta.get("fingerprint") or meta.get("links", {}).get("next"))
        if name == "Transfer":
            if not rows or len(rows) > limit:
                raise ValueError("missing positive control for historical event indexing")
            for row in rows:
                if (row.get("event_name") != name or row.get("contract_address") != TOKEN or
                        row.get("block_number") != b["number"] or row.get("block_timestamp") != start or
                        row.get("transaction_id") not in ids):
                    raise ValueError("event name, address, height or time filter not honored")
        elif rows or more:
            raise ValueError(f"unmodeled {name} or incomplete page; Transfer-only ledger refused")
        captured.append({"name": name, "source": url, "count": len(rows), "hasNext": more,
                         "txIDs": [row["transaction_id"] for row in rows]})
    return captured


def lifetime_query(holder, day, *, before_ms=None):
    end = (day + DAY)*1000
    if before_ms is not None:
        if not day*1000 < before_ms <= end:
            raise ValueError("lifetime cutoff outside holder day")
        end = before_ms
    params = dict(only_confirmed="true", contract_address=TOKEN, min_timestamp=0,
                  max_timestamp=end-1, order_by="block_timestamp,asc", limit=5)
    return f"https://api.trongrid.io/v1/accounts/{holder}/transactions/trc20?" + urlencode(params)


def first_day_rows(page, holder, day):
    """A missing previous close alone is not a zero. Require the complete
    confirmed token index since timestamp zero to fit on one nonempty page."""
    meta, rows = page.get("meta", {}), page.get("data")
    if (page.get("success") is not True or not isinstance(rows, list)
            or not 0 < len(rows) < 5 or type(meta.get("page_size")) is not int or meta["page_size"] != len(rows)
            or meta.get("fingerprint") or meta.get("links", {}).get("next")):
        raise ValueError("incomplete holder history")
    result = []
    prev = day * 1000
    for row in rows:
        token, ts = row.get("token_info", {}), row.get("block_timestamp")
        if (token.get("address") != TOKEN or token.get("decimals") != 6
                or row.get("type") != "Transfer" or type(ts) is not int
                or not prev <= ts < (day + DAY) * 1000
                or not re.fullmatch(r"[0-9a-f]{64}", row.get("transaction_id", ""))
                or holder not in (row.get("from"), row.get("to"))):
            raise ValueError("not a first-day USDT Transfer")
        prev = ts
        result.append(dict(txID=row["transaction_id"], timestamp=ts, sender=base58_hex(row["from"]),
                           recipient=base58_hex(row["to"]), amount=str(raw_amount(row["value"]))))
    return result


def reconcile_first_day(holder, transfers, rows, end):
    # Compare multisets, not just net amounts. The index uses milliseconds;
    # never truncate a conflicting timestamp to match an RPC second.
    indexed = [(x["timestamp"], x["txID"], x["sender"][2:], x["recipient"][2:], int(x["amount"]))
               for x in transfers]
    rpc = [(x[1] * 1000, x[5], x[6], x[7], x[8]) for x in rows
           if holder[2:] in (x[6], x[7]) and x[1] < end]
    if sorted(indexed) != sorted(rpc):
        raise ValueError("first-day history and Transfer logs disagree")


def transfer_pages(cache, token, holders, first, last, step, incoming_step):
    """Query a denser outgoing stream separately from incoming transfers.
    Count each direction before deduplication. A transfer between two watched
    accounts must occur at the same position in *both* responses."""
    if first > last or not 1 <= step <= 5000 or not 1 <= incoming_step <= 5000:
        raise ValueError("invalid transfer window")
    topics = sorted("0x" + "0" * 24 + x for x in holders)
    parts = [dict(fromBlock=n, toBlock=min(n+step-1, last), fromCount=0, toCount=0)
             for n in range(first, last+1, step)]
    rows, incoming, both = {}, [], set()
    for direction, span, query in (("from", step, ["0x"+TRANSFER, topics]),
                                   ("to", incoming_step, ["0x"+TRANSFER, None, topics])):
        for start in range(first, last+1, span):
            end = min(last, start+span-1)
            filt = dict(fromBlock=hex(start), toBlock=hex(end), address="0x"+token, topics=query)
            page = cache.rpc("eth_getLogs", [filt])
            if not isinstance(page, list) or len(page) >= 10000:
                raise ValueError("missing or potentially truncated log response")
            if direction == "to":
                incoming.append(dict(fromBlock=start, toBlock=end, toCount=len(page)))
            for item in page:
                row = parse_log(item, start, end, token, holders, direction)
                pos = row[0], row[4]
                if pos in rows:
                    if direction != "to" or pos not in both or rows[pos] != row:
                        raise ValueError("duplicate or contradictory global log index")
                    both.remove(pos)
                else:
                    if row[6] in holders and row[7] in holders:
                        if direction == "to":
                            raise ValueError("missing outbound copy of watched transfer")
                        both.add(pos)
                    rows[pos] = row
                parts[(row[0]-first)//step][direction+"Count"] += 1
    if both:
        raise ValueError("missing inbound copy of watched transfer")
    return rows, parts, incoming


def generate(f, holders58, first, last, step, cache, *, allow_first_day=False, controls=None, incoming_step=None):
    b = f["block"]
    height, day = b["number"], b["timestamp"] // (DAY * 1000) * DAY
    if not first < height - 1 < height < last or not 1 <= step <= 5000:
        raise ValueError("invalid bounding block range")
    token = base58_hex(TOKEN)[2:]
    holders = {base58_hex(a)[2:]: a for a in holders58}
    if not holders or len(holders) != len(holders58):
        raise ValueError("missing or duplicate holder")

    anchors = []
    for n in (first, height - 1, height, last):
        header = cache.rpc("eth_getBlockByNumber", [hex(n), False])
        actual, block_id = quantity(header["number"]), hexdata(header["hash"], 32)
        if actual != n or int(block_id[:16], 16) != n:
            raise ValueError("wrong boundary header")
        anchors.append({"number": n, "blockID": block_id, "timestamp": quantity(header["timestamp"])})
    parent = f["parentHeader"]
    if (anchors[0]["timestamp"] >= day or anchors[-1]["timestamp"] < day + DAY or
            anchors[1]["blockID"] != parent["blockID"] or anchors[1]["timestamp"] * 1000 != parent["timestamp"] or
            anchors[2]["blockID"] != b["blockID"] or anchors[2]["timestamp"] * 1000 != b["timestamp"]):
        raise ValueError("range does not bracket UTC day or is on a different fork")

    statements = []
    for addr, base58 in sorted(holders.items()):
        url = f"{DAILY}?accountAddress={base58}&tokenAddress={TOKEN}&endTime={(day + DAY) * 1000 - 1}"
        reply = cache.read(url)
        prior = [x["statistics"] for x in reply["data"] if x["date"] == day - DAY]
        close = [x["statistics"] for x in reply["data"] if x["date"] == day]
        if reply.get("tokenDecimal") != 6 or len(close) != 1 or close[0]["date"] != day:
            raise ValueError(f"missing explicit UTC close for {base58}")
        proof = {}
        if len(prior) == 1 and prior[0]["date"] == day - DAY:
            opening = raw_amount(prior[0]["balance"])
        elif allow_first_day and not prior and len(reply["data"]) == 1:
            query = lifetime_query(base58, day)
            page = cache.read(query)
            events = first_day_rows(page, base58, day)
            meta = page["meta"]
            more = bool(meta.get("fingerprint") or meta.get("links", {}).get("next"))
            proof["firstDay"] = dict(query=query, pageSize=meta["page_size"], hasNext=more, transfers=events)
            opening = 0  # conditional on complete history; also reconcile every row below
        else:
            raise ValueError(f"two explicit UTC closes required for {base58}, not a presumed zero")
        statements.append({"address": base58, "hex": "41" + addr, "opening": str(opening),
                           "closing": str(raw_amount(close[0]["balance"])), "source": url, **proof})

    all_rows, parts, incoming = transfer_pages(cache, token, holders, first, last, step,
                                                step if incoming_step is None else incoming_step)

    csvbuf = io.StringIO(newline="")
    out = csv.writer(csvbuf, lineterminator="\n")
    out.writerow(COLUMNS)
    balances = {s["hex"][2:]: int(s["opening"]) for s in statements}
    for pos, row in sorted(all_rows.items()):
        out.writerow(row)
        if not day <= row[1] < day + DAY:
            continue
        sender, receiver, amount = row[-3:]
        if sender in balances:
            balances[sender] -= amount
        if receiver in balances:
            balances[receiver] += amount
        if any(v < 0 or v.bit_length() > 256 for v in balances.values()):
            raise ValueError(f"token balance outside uint256 at {pos}")
    for s in statements:
        if "firstDay" in s:
            reconcile_first_day(s["hex"], s["firstDay"]["transfers"], all_rows.values(), day + DAY)
        if balances[s["hex"][2:]] != int(s["closing"]):
            raise ValueError(f"{s['address']}: event ledger does not reconcile to independent UTC close")
    body = csvbuf.getvalue().encode("ascii")
    if controls is not None:
        if (controls["token"] != TOKEN or controls["anchors"] != anchors or controls["dayStart"] != day
                or [row["name"] for row in controls["nonTransferChecks"]] !=
                ["Transfer", "DestroyedBlackFunds", "Issue", "Redeem", "Deprecate"]):
            raise ValueError("non-transfer controls for a different token or interval")
        checks = controls["nonTransferChecks"]
    else:
        checks = nontransfer_checks(cache, b, day)
    manifest = {"schemaVersion": 1, "rpc": RPC, "token": TOKEN, "topic0": TRANSFER, "dayStart": day,
                "anchors": anchors, "holders": statements, "ranges": parts, "rows": len(all_rows),
                "nonTransferChecks": checks, "csvSHA256": hashlib.sha256(body).hexdigest()}
    if incoming_step is not None:
        manifest["incomingRanges"] = incoming
    return manifest, body


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fixture", type=Path, default=ROOT / "test/differential/testdata/contract_block.json")
    p.add_argument("--holder", action="append", help="Base58 holder; repeat (default: four checked-in addresses)")
    p.add_argument("--from-block", type=int, default=86483008)
    p.add_argument("--to-block", type=int, default=86512008)
    p.add_argument("--step", type=int, default=1500)
    p.add_argument("--cache-dir", type=Path, default=ROOT / ".cache/holder-ledger/raw")
    p.add_argument("--out-dir", type=Path, default=ROOT / ".cache/holder-ledger")
    p.add_argument("--fetch", action="store_true", help="fetch missing cache entries (otherwise strictly offline)")
    a = p.parse_args()
    manifest, body = generate(json.loads(a.fixture.read_bytes()), a.holder or HOLDERS, a.from_block, a.to_block,
                              a.step, Cache(a.cache_dir, a.fetch))
    a.out_dir.mkdir(exist_ok=True, parents=True)
    with (a.out_dir / "contract_block_holders.csv.gz").open("wb") as out:
        with gzip.GzipFile(filename="", fileobj=out, mode="wb", mtime=0) as g:
            g.write(body)
    (a.out_dir / "contract_block_holders.json").write_text(json.dumps(manifest, indent=2) + "\n")
    print(f"{manifest['rows']} distinct log positions; {len(manifest['holders'])} independently reconciled holders")


if __name__ == "__main__":
    main()
