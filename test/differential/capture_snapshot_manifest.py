#!/usr/bin/env python3
"""Inventory mainnet LevelDB mirrors. Metadata only; never download an archive.

--fetch records a new observation. Without it, replay an existing capture offline.
"""
import argparse
from datetime import datetime, timezone
from email.utils import parsedate_to_datetime
import hashlib
from html.parser import HTMLParser
import http.client
import json
import os
from pathlib import Path
import re
import tempfile

ROOT = Path(__file__).resolve().parents[2]
SOURCE = "https://developers.tron.network/docs/main-net-database-snapshots"
# Official mainnet LevelDB sources only. The current native reader cannot
# consume RocksDB. The balance-history mirror only advertises Full archives.
MIRRORS = {
    "34.143.247.77": ("Singapore", False, False, ("lite", "full")),
    "34.86.86.229": ("US", False, False, ("lite", "full")),
    "35.247.128.170": ("Singapore", True, False, ("lite", "full")),
    "34.48.6.163": ("US", False, True, ("full",)),
}
ARCHIVES = {"lite": "LiteFullNode_output-directory.tgz", "full": "FullNode_output-directory.tgz"}
MAX_DATES = 2
MAX_INDEX = 64 * 1024
MAX_CHECKSUM = 512
MAX_CACHE = 8 * 1024 * 1024
EXIT = {"CANDIDATES": 0, "FAIL": 1, "BLOCKED": 2, "PARTIAL": 3}


class ProbeError(Exception):
    """A mirror did not provide the required metadata."""


class Links(HTMLParser):
    def __init__(self, body):
        super().__init__()
        self.names = set()
        self.feed(body)
        self.close()

    def handle_starttag(self, tag, attrs):
        if tag == "a":
            self.names.add(dict(attrs).get("href") or "")


def backup_dates(body):
    dates = []
    for name in Links(body).names:
        match = re.fullmatch(r"backup([0-9]{8})/", name)
        if match:
            try:
                dates.append(datetime.strptime(match[1], "%Y%m%d").date().isoformat())
            except ValueError:
                continue
    return sorted(dates, reverse=True)


def fetch(host, method, path):
    # Never follow links or redirects. Even a mirror response advertising a
    # different origin, path or filename cannot choose what we request.
    archive = re.fullmatch(r"/backup[0-9]{8}/(Lite)?FullNode_output-directory\.tgz", path)
    metadata = re.fullmatch(r"/(backup[0-9]{8}/((Lite)?FullNode_output-directory\.tgz\.md5sum)?)?", path)
    if host not in MIRRORS or not ((method == "HEAD" and archive) or (method == "GET" and metadata)):
        raise ValueError("refusing non-metadata request")
    conn = http.client.HTTPConnection(host, timeout=6)
    try:
        conn.request(method, path, headers={"Accept-Encoding": "identity", "Connection": "close"})
        with conn.getresponse() as response:
            record = {"status": response.status}
            if response.status != 200:
                return record
            for key in ("Content-Length", "Last-Modified", "Content-Type", "Accept-Ranges"):
                record[key] = response.getheader(key)
            if method == "GET":
                limit = MAX_CHECKSUM if path.endswith(".md5sum") else MAX_INDEX
                raw = response.read(limit + 1)
                if len(raw) > limit:
                    return {"error": "oversized metadata"}
                if record["Content-Length"] is not None and record["Content-Length"] != str(len(raw)):
                    return {"error": "incomplete metadata"}
                record["body"] = raw.decode("ascii")
            return record
    except (OSError, http.client.HTTPException, UnicodeError) as exc:
        return {"error": f"{type(exc).__name__}: {exc}"}
    finally:
        conn.close()


def candidate(request, host, date, kind, listing):
    name = ARCHIVES[kind]
    if not {name, name + ".md5sum"} <= listing:
        raise ProbeError("archive or checksum not listed")
    path = "/backup" + date.replace("-", "") + "/" + name
    head = request(host, "HEAD", path)
    length = head.get("Content-Length") or ""
    if not re.fullmatch(r"[1-9][0-9]{0,18}", length):
        raise ProbeError("missing or invalid archive size")
    mime = (head.get("Content-Type") or "").split(";")[0].strip().lower()
    if mime not in ("application/octet-stream", "application/gzip", "application/x-gzip", "application/x-tar"):
        raise ProbeError("unexpected archive content type")
    try:
        modified = parsedate_to_datetime(head.get("Last-Modified") or "")
        if modified.tzinfo is None:
            raise ValueError("ambiguous timestamp")
        modified = modified.astimezone(timezone.utc).isoformat()
    except (ValueError, OverflowError) as exc:
        raise ProbeError("missing or invalid Last-Modified") from exc
    sidecar = request(host, "GET", path + ".md5sum")["body"]
    # The balance-history mirror publishes md5sum's server-side absolute
    # name. Compare it literally, including the date; never open that path
    # or accept arbitrary paths just because they end in the right basename.
    names = {name}
    if host == "34.48.6.163":
        names.add("/data/databackup" + path)
    match = re.fullmatch(r"([0-9a-fA-F]{32}) [ *]([^\r\n]+)\r?\n?", sidecar)
    if not match or match[2] not in names:
        raise ProbeError("invalid or misbound MD5 sidecar")
    url = "http://" + host + path
    return dict(mirror=host, kind=kind, backupDate=date, url=url, checksumURL=url + ".md5sum",
                expectedMD5=match[1].lower(), compressedBytes=int(length), lastModified=modified,
                rangeAdvertised=(head.get("Accept-Ranges") or "").lower() == "bytes",
                stateTip=None, archiveVerified=False)


def inventory(capture, *, transport=None):
    """Run exactly the same selection and validation on live and recorded metadata."""
    records = capture["responses"]
    visited = set()

    def request(host, method, path):
        key = f"{method} http://{host}{path}"
        if key in visited:
            raise ValueError("duplicate request in capture plan")
        visited.add(key)
        if transport is not None:
            records[key] = transport(host, method, path)
        if key not in records:
            raise ValueError(f"missing observation: {key}")
        row = records[key]
        if "error" in row:
            raise ProbeError(row["error"])
        if row["status"] != 200:
            raise ProbeError(f"HTTP {row['status']}")
        return row

    sources, candidates, errors = [], [], []
    for host, (region, internal, balances, kinds) in MIRRORS.items():
        source = dict(mirror=host, region=region, internalTransactions=internal,
                      trxBalanceHistory=balances, kinds=list(kinds), listedDates=[], inspectedDates=[])
        sources.append(source)
        try:
            dates = backup_dates(request(host, "GET", "/")["body"])
            if not dates:
                raise ProbeError("no dated backup directories")
            source["listedDates"] = dates
        except ProbeError as exc:
            errors.append(dict(mirror=host, stage="index", reason=str(exc)))
            continue
        pending = list(kinds)
        for date in dates[:MAX_DATES]:
            if not pending:
                break
            source["inspectedDates"].append(date)
            try:
                path = "/backup" + date.replace("-", "") + "/"
                listing = Links(request(host, "GET", path)["body"]).names
            except ProbeError as exc:
                errors.append(dict(mirror=host, date=date, stage="directory", reason=str(exc)))
                continue
            for kind in pending.copy():
                try:
                    candidates.append(candidate(request, host, date, kind, listing))
                    pending.remove(kind)
                except ProbeError as exc:
                    errors.append(dict(mirror=host, date=date, kind=kind, stage="metadata", reason=str(exc)))
    if set(records) != visited:
        raise ValueError("unexpected observations in capture")
    # Metadata order is only a download preference, not the choice of a target
    # block. Never infer a chain height from a timestamp or directory name.
    candidates.sort(key=lambda x: x["backupDate"], reverse=True)
    candidates.sort(key=lambda x: x["kind"] != "lite")
    status = "BLOCKED" if not candidates else "PARTIAL" if errors else "CANDIDATES"
    return dict(schemaVersion=1, status=status, network="mainnet", engine="LEVELDB",
                checkedAt=capture["checkedAt"], source=SOURCE, metadataOnly=True,
                captureSHA256=hashlib.sha256(encode(capture)).hexdigest(),
                sources=sources, candidates=candidates, errors=errors)


def encode(obj):
    return (json.dumps(obj, sort_keys=True, indent=2, allow_nan=False) + "\n").encode()


def read_bounded(path):
    with path.open("rb") as stream:
        raw = stream.read(MAX_CACHE + 1)
    if len(raw) > MAX_CACHE:
        raise ValueError("oversized cached metadata")
    return raw


def record(directory, transport):
    if directory is None:
        root = ROOT / ".cache/snapshot-manifests"
        root.mkdir(parents=True, exist_ok=True)
        directory = Path(tempfile.mkdtemp(dir=root, prefix="mainnet-"))
    else:
        directory.mkdir(mode=0o700, parents=True, exist_ok=False)
    capture = dict(checkedAt=datetime.now(timezone.utc).isoformat(), responses={})
    manifest = inventory(capture, transport=transport)
    for filename, data in (("capture.json", capture), ("manifest.json", manifest)):
        with (directory / filename).open("xb") as output:
            output.write(encode(data))
    return directory, manifest


def replay(directory):
    raw = read_bounded(directory / "capture.json")
    data = json.loads(raw)
    if encode(data) != raw:
        raise ValueError("noncanonical capture")
    manifest = inventory(data)
    if encode(manifest) != read_bounded(directory / "manifest.json"):
        raise ValueError("manifest or captured metadata differs from offline rebuild")
    return manifest


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--fetch", action="store_true", help="probe only official directory and checksum metadata")
    parser.add_argument("--run-dir", type=Path, default=os.getenv("SNAPSHOT_DIR") or None,
                        help="fresh for --fetch, existing for offline verification")
    args = parser.parse_args()
    try:
        directory = args.run_dir
        if args.fetch:
            directory, manifest = record(directory, fetch)
        elif directory is not None:
            manifest = replay(directory)
        else:
            raise FileNotFoundError("set SNAPSHOT_DIR to a recorded directory, or opt in with --fetch")
        result = dict(status=manifest["status"], mode="probe" if args.fetch else "offline",
                      manifest=str(directory.resolve() / "manifest.json"),
                      candidates=len(manifest["candidates"]), errors=len(manifest["errors"]))
    except (OSError, ValueError, TypeError, KeyError, AttributeError) as exc:
        result = dict(status="BLOCKED" if isinstance(exc, FileNotFoundError) else "FAIL", reason=str(exc))
    print(json.dumps(result, sort_keys=True))
    return EXIT[result["status"]]


if __name__ == "__main__":
    raise SystemExit(main())
