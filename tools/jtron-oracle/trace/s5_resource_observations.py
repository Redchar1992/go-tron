#!/usr/bin/env python3
"""G07: freeze S5 lookup inputs and validate observations, never launch a JVM."""
import argparse
import base64
from collections import Counter
import json
import os
from pathlib import Path
import re
import stat
import sys
from types import SimpleNamespace
from urllib.parse import unquote_to_bytes

from inspect_s5_inventory import ROLES, Difference, file_identity, receipts, same
from jar_zip import JarArchive, jar_sha256
from resource_probe import json_pin, read, require_pin, sha


# Independently recorded in the plan and earlier receipts, not taken from the
# candidate files or accepted from a probe. These pins are specific to S5 v37.
RECEIPTS = {
    "s4": ("trace-v37-s4.1RuC8SOK", "58d7704f9dd5aee2c061e0941fb9caa3c791f75abfe3c375a006b9cd525044a9"),
    "s5": ("trace-linux-build-v37.py6GczTm", "1b578791b297c9b5e6ed8ee1cc3a96bd02cbd240f0290da03a48da9e351b085b"),
    "g01": ("g01-s5-zip.qdct0pbK", "dbe8466e23f3439dd544d6f085ea899ab851711d53b5b0288bbb47e54599367b"),
    "g02": ("g02-s5-inner.4elIo2NS", "80aa4a311adc4b78c035066fe35df16d58b67476b895488e0df7687f38b598be"),
    "g03": ("g03-s5-probe.rvuYMgpa", "effd83533e2e7bfbfa149fab8c6a2ee4b481f995397d799910c3e1ca2204413f"),
    "g04": ("g04-s5-inventory.69fBaoJX", "9cdce776c970a5c8bdf69064175dc83724551244d5283cf8e8c7844c2a9a4a8a"),
}
INVENTORY_PIN = "8ff6e4bc683690404971bd28312a261359e6c18414548905d9fbd15cc78699d1"
ORIGINALS = dict(
    control="39ee3f1276e0690d30f34635d261cae4a847654c66bbfdb85b95856b9df33264",
    instrumented="e14aaca77d5959b507f211098ad26e3ee45bda8cc59b5a58cd7eec8cd97f9ea0",
)
COUNTS = {"class-resource": 228, "duplicate-resource": 26, "service-descriptor": 17}
METADATA = ("META-INF/MANIFEST.MF", "META-INF/INDEX.LIST")
JDK_FILES = (
    "release", "bin/java", "jre/lib/rt.jar", "jre/lib/amd64/server/libjvm.so",
    "jre/lib/amd64/libjava.so", "jre/lib/amd64/libzip.so", "jre/lib/amd64/libnet.so",
)
PLAN = "s5-v37-resource-inputs-v2"
REVIEW = "s5-v37-resource-entry-review-v2"
LAUNCH = "s5-v37-resource-launch-v2"
OUTPUT = "s5-v37-resource-observation-v2"
VIEW = {"parent": "bootstrap-only (null)", "serialProcesses": list(ROLES),
        "startupArtifact": "isolated independent probe only",
        "routing": "verbatim metadata; peer stat permitted, secondary archive reads denied"}
CHECKS = ("nonRoot", "networkDenied", "writesDenied", "offPathReadsDenied",
          "peerJarReadDenied", "classpathOverridesAbsent", "originalBytesPinned", "metadataRoutingConfined")
PATH = re.compile(r"[A-Za-z0-9_.$/+-]+")


def req(condition, phase, field, expected, actual, **where):
    if not condition:
        raise Difference(phase, field, expected, actual, **where)


def integer(n, lo=0, hi=1 << 30):
    return type(n) is int and lo <= n <= hi


def absolute_linux_path(value):
    return (isinstance(value, str) and value.startswith("/") and PATH.fullmatch(value)
            and all(part not in ("", ".", "..") for part in value[1:].split("/")))


def lookup_urls(s5):
    # The pinned build receipt, never a probe or a caller-supplied classpath,
    # identifies the original files in the two separate build directories.
    paths = {role: s5["roles"][role]["jar"] for role in ROLES}
    req(all(absolute_linux_path(p) for p in paths.values())
        and len({Path(p).parent for p in paths.values()}) == len(ROLES),
        "S5 binding", "archive paths", "distinct absolute role directories", paths)
    return {role: "file:" + path for role, path in paths.items()}


def load_inventory(cache):
    location, receipt_pin = RECEIPTS["g04"]
    g04 = json_pin(cache / location / "verification.json", receipt_pin)
    doc = json_pin(cache / location / "inventory.json", INVENTORY_PIN)
    same((g04["result"], g04["inventoryExit"], g04["inventorySHA256"], g04["evidence"]),
         ("PASS", 2, INVENTORY_PIN, doc["evidence"]), "G04 binding", "receipt")
    for item in (g04, doc):
        same((item["status"], item["runtimePlanReady"], item["runtimeVerified"], item["G05SignedOff"]),
             ("REVIEW_REQUIRED", False, False, False), "G04 binding", "scope")
    same((doc["schema"], doc["staticInventoryComplete"]),
         ("s5-original-zip-occurrence-inventory-v1", True), "G04 binding", "static inventory")
    groups = Counter()
    counts = Counter()
    paths = []
    same(sorted(doc["archives"]), list(ROLES), "G04 binding", "roles")
    for role, pin in ORIGINALS.items():
        same(doc["archives"][role]["sha256"], pin, "G04 binding", "archive pin", role=role)
    for target in doc["targets"]:
        path = target["path"]
        req(PATH.fullmatch(path) and all(x not in ("", ".", "..") for x in path.split("/")),
            "queries", "path", "canonical archive member", path)
        paths.append(path)
        tags = target["groups"]
        req(tags and len(tags) == len(set(tags)) and set(tags) <= COUNTS.keys(),
            "queries", "groups", list(COUNTS), tags, path=path)
        groups.update(tags)
        same(sorted(target["roles"]), list(ROLES), "queries", "roles", path=path)
        for role in ROLES:
            rows = target["roles"][role]["occurrences"]
            same(target["roles"][role]["sourceRole"], role, "queries", "sourceRole", role=role, path=path)
            same(target["roles"][role]["occurrenceCount"], len(rows), "queries", "occurrence count",
                 role=role, path=path)
            req(rows, "queries", "static candidates", "nonempty", len(rows), role=role, path=path)
            for n, row in enumerate(rows, 1):
                same(row["occurrenceOrdinal"], n, "queries", "occurrence ordinal", role=role, path=path)
                require_pin(row["sha256"])
                req(integer(row["uncompressedBytes"]), "queries", "size", "bounded integer",
                    row["uncompressedBytes"], role=role, path=path, occurrenceOrdinal=n)
            counts[role] += len(rows)
    same(paths, sorted(set(paths)), "queries", "canonical query order")
    same((len(paths), dict(groups), dict(counts)),
         (267, COUNTS, dict.fromkeys(ROLES, 707)), "queries", "G04 denominators")
    return doc


def jdk_pins(cache, s5):
    location, pin = RECEIPTS["s4"]
    d = cache / location
    s4 = json_pin(d / "verification.json", pin)
    pins = json_pin(d / "pins.json", s4["pinsSHA256"])
    manifest = read(d / "target/SHA256SUMS", 8192)
    same(sha(manifest), s4["remoteSHA256SUMS"], "S4 binding", "target manifest")
    target_pins = {}
    for line in manifest.decode("ascii").splitlines():
        digest, name = line.split(maxsplit=1)
        req(name not in target_pins, "S4 binding", "manifest entry", "unique", name)
        target_pins[name] = require_pin(digest)
    preflight = json_pin(d / "target/preflight.json", target_pins["preflight.json"])
    tree = json_pin(d / "jdk-tree.json", pins["treeSHA256"])
    installed = json_pin(d / "target/jdk-verification.json", target_pins["jdk-verification.json"])
    wanted_platform = ("Linux", "amd64", "1.8.0_514")
    pf = preflight["jdk"]
    same((pf["os"], pf["arch"], pf["version"], pf["elfX86_64"]), (*wanted_platform, True),
         "S4 binding", "Linux x86_64 Java 8")
    rel = pins["releaseFields"]
    same((rel["OS_NAME"], rel["OS_ARCH"], rel["JAVA_VERSION"], rel["FULL_VERSION"], pins["gpgvExit"]),
         (*wanted_platform, "1.8.0_514-b01", 0), "S4 binding", "vendor release")
    same((preflight["status"], preflight["buildStarted"], preflight["blocked"], preflight["errors"]),
         ("READY_TO_BUILD", False, [], []), "S4 binding", "preflight state")
    same(s5["s4PreflightSHA256"], s4["preflightReportSHA256"], "S5 binding", "S4 preflight pin")
    same(target_pins["preflight.json"], s4["preflightReportSHA256"], "S4 binding", "preflight pin")
    same((installed["pinsSHA256"], installed["jdkArchiveSHA256"], installed["jdkTreeSHA256"],
          installed["completeTreeVerified"]),
         (s4["pinsSHA256"], pins["archiveSHA256"], pins["treeSHA256"], True), "S4 binding", "tree receipt")
    regular = tree["regular"]
    same((installed["binJavaSHA256"], pf["sha256"]["java"], regular["bin/java"]),
         (pins["launchers"]["java"],) * 3, "S4 binding", "launcher")
    return {"platform": "Linux/x86_64", "release": rel["FULL_VERSION"], "origin": pins["jdkURL"],
            "vendorArchiveSHA256": pins["archiveSHA256"], "treeSHA256": pins["treeSHA256"],
            "filesSHA256": {p: require_pin(regular[p]) for p in JDK_FILES}}


def identity(info):
    return info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns, info.st_ctime_ns


def archive_metadata(path, role, pinned):
    before = file_identity(path)  # G01 plain absolute 0400 file rule
    same(before[2], pinned["bytes"], "original", "bytes", role=role)
    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as src:
        info = os.fstat(src.fileno())
        same((identity(info), stat.S_IMODE(info.st_mode)), (before, 0o400),
             "original", "opened identity", role=role)
        same(jar_sha256(src), ORIGINALS[role], "original", "SHA-256", role=role)
        jar = JarArchive(src)
        same(jar.layout, pinned["zipLayout"], "original", "G01 ZIP layout", role=role)
        metadata = {name: [] for name in METADATA}
        for ordinal, member in enumerate(jar.members, 1):
            name = member.name.upper()
            if name not in metadata:
                continue
            digest, payload = jar.payload(member, retain_up_to=1 << 20)
            # Keep every manifest/index byte but do not emulate routing or
            # predict which duplicate index the target JDK will consult.
            metadata[name].append({
                "centralOrdinal": ordinal, "actualName": member.name, "sha256": digest, "bytes": len(payload),
                "rawBase64": base64.b64encode(payload).decode("ascii"), "localHeaderReferenceOffset": member.offset,
                "requiresRoutingReview": name == METADATA[1] or member.name != name or any(
                    re.match(rb"(?i)^class-path:", line) for line in payload.splitlines()
                ),
            })
        manifest = metadata[METADATA[0]]
        req(len(manifest) <= 1, "metadata", "manifest occurrence count", "zero or one", len(manifest),
            role=role, path=METADATA[0])
        same(identity(os.fstat(src.fileno())), before, "original", "unchanged descriptor", role=role)
    same(file_identity(path), before, "original", "unchanged path", role=role)
    return metadata


def match_metadata(metadata, targets_by_path, role):
    # INDEX.LIST can itself be a lookup target. Bind those reads to the
    # exact G04 ordinal/offset/digest sequence, not just a set of digests.
    for path, items in metadata.items():
        if path not in targets_by_path:
            continue
        prior = targets_by_path[path]["roles"][role]["occurrences"]
        same(len(items), len(prior), "metadata", "G04 occurrence count", role=role, path=path)
        fields = ("centralOrdinal", "localHeaderReferenceOffset", "sha256")
        for n, (item, ref) in enumerate(zip(items, prior), 1):
            same((*(item[k] for k in fields), item["bytes"]),
                 (*(ref[k] for k in fields), ref["uncompressedBytes"]),
                 "metadata", "G04 occurrence binding", role=role, path=path, occurrenceOrdinal=n)


def freeze(cache):
    doc = load_inventory(cache)
    report = {}
    args = {}
    for key in ("s5", "g01", "g02", "g03"):
        location, pin = RECEIPTS[key]
        args[key] = cache / location
        args["expect_" + key + "_sha256"] = pin
    g01, originals, _, comparison, _, _ = receipts(SimpleNamespace(**args), report)
    same(doc["evidence"], report["evidence"], "G04 binding", "earlier receipt chain")
    s5 = json_pin(args["s5"] / "verification.json", RECEIPTS["s5"][1])
    jdk = jdk_pins(cache, s5)
    archives = {}
    by_path = {t["path"]: t for t in doc["targets"]}
    for role in ROLES:
        pinned = doc["archives"][role]
        same((originals[role]["jarSHA256"], originals[role]["bytes"], comparison["zipLayout"][role]),
             (ORIGINALS[role], pinned["bytes"], pinned["zipLayout"]), "original", "independent receipts", role=role)
        metadata = archive_metadata(g01 / "originals" / (role + ".jar"), role, pinned)
        archives[role] = {"sha256": ORIGINALS[role], "bytes": pinned["bytes"], "metadata": metadata}
        match_metadata(metadata, by_path, role)
    return {"schema": PLAN, "status": "BLOCKED", "archiveState": "REVIEW_REQUIRED",
            "inputPinsVerified": True, "runtimePlanReady": False, "runtimeVerified": False,
            "lookupPerformed": False, "actualQueries": dict.fromkeys(ROLES, 0), "jdk": jdk,
            "inventorySHA256": INVENTORY_PIN, "priorReceiptSHA256": {k: v[1] for k, v in RECEIPTS.items()},
            "view": VIEW, "lookupURLs": lookup_urls(s5),
            "order": [t["path"] for t in doc["targets"]], "archives": archives,
            "missing": ["reviewed Linux x86_64 entry with pre-query network, write and content read denials",
                        "independently reviewed resource-only probe source/class and runner pins"]}


def check_plan(plan, inv):
    same((plan["schema"], plan["status"], plan["archiveState"], plan["inventorySHA256"], plan["view"]),
         (PLAN, "BLOCKED", "REVIEW_REQUIRED", INVENTORY_PIN, VIEW), "plan", "scope")
    req(plan["inputPinsVerified"] is True and plan["runtimePlanReady"] is False
        and plan["runtimeVerified"] is False and plan["lookupPerformed"] is False,
        "plan", "static scope flags", "frozen inputs only", "contradictory flags")
    same(plan["priorReceiptSHA256"], {k: v[1] for k, v in RECEIPTS.items()}, "plan", "prior receipts")
    same(plan["order"], [t["path"] for t in inv["targets"]], "plan", "query order")
    same(sorted(plan["archives"]), list(ROLES), "plan", "archives")
    by_path = {t["path"]: t for t in inv["targets"]}
    for role, archive in plan["archives"].items():
        same((archive["sha256"], archive["bytes"]), (ORIGINALS[role], inv["archives"][role]["bytes"]),
             "plan", "original identity", role=role)
        same(sorted(archive["metadata"]), sorted(METADATA), "plan", "original metadata keys", role=role)
        for path, items in archive["metadata"].items():
            ordinals = [r["centralOrdinal"] for r in items]
            same(ordinals, sorted(set(ordinals)), "plan", "metadata order", role=role, path=path)
            for item in items:
                payload = base64.b64decode(item["rawBase64"], validate=True)
                same((len(payload), sha(payload)), (item["bytes"], item["sha256"]),
                     "plan", "metadata bytes", role=role, path=path)
        match_metadata(archive["metadata"], by_path, role)


class Blocked(ValueError):
    """A missing independently established execution prerequisite."""


def metadata_pin(archive):
    return sha(json.dumps(archive["metadata"], sort_keys=True, separators=(",", ":")).encode("ascii"))


def check_review(review, plan, plan_pin):
    # This record is only admissible with a pin obtained outside the probe.
    # Checking its bytes is not how the isolation or approval is established.
    same((review["schema"], review["scope"], review["platform"], review["planSHA256"], review["view"]),
         (REVIEW, "resource-only", "Linux/x86_64", plan_pin, VIEW), "entry review", "scope")
    req(isinstance(review["entryId"], str) and bool(review["entryId"].strip()), "entry review",
        "entryId", "approved existing entry identifier", review["entryId"])
    req(absolute_linux_path(review["runRoot"]), "entry review", "runRoot",
        "canonical absolute private run directory", review["runRoot"])
    for field in ("policySHA256", "runnerSHA256", "osRuntimeSHA256", "probeSourceSHA256", "probeClassesSHA256"):
        require_pin(review[field])
    same(review["routingReview"], {"visibility": VIEW["routing"],
                                    "metadataSHA256": {r: metadata_pin(a) for r, a in plan["archives"].items()}},
         "entry review", "original metadata and routing")


def check_run(directory, role, run_pin, plan, plan_pin, review, review_pin, previous=None):
    launch = json_pin(directory / "launch.json", run_pin)
    archive = plan["archives"][role]
    root = review["runRoot"]
    view = {**VIEW, "workingDirectory": root + "/" + role,
            "launchClasspath": [root + "/probe/classes"], "lookupClasspath": [plan["lookupURLs"][role]]}
    binds = {"role": role, "planSHA256": plan_pin, "entryReviewSHA256": review_pin,
             "inventorySHA256": INVENTORY_PIN, "archiveSHA256": archive["sha256"], "view": view,
             "jdkTreeSHA256": plan["jdk"]["treeSHA256"], "policySHA256": review["policySHA256"],
             "probeClassesSHA256": review["probeClassesSHA256"]}
    for k, expected in binds.items():
        same(launch[k], expected, "launch receipt", k, role=role)
    same(launch["schema"], LAUNCH, "launch receipt", "schema", role=role)
    # Trusted runner timestamps on one host, not the order of files on disk.
    pid, start, end = launch["pid"], launch["startNs"], launch["exitNs"]
    req(integer(pid, 1) and integer(start, 0, 2**63 - 1) and integer(end, start + 1, 2**63 - 1),
        "launch receipt", "process interval", "PID and monotonic start < exit", [pid, start, end], role=role)
    if role == "instrumented":
        req(previous and previous["pid"] != pid and previous["exitNs"] <= start,
            "launch receipt", "serial processes", "fresh process after control exit", [pid, start], role=role)
    peer = "instrumented" if role == "control" else "control"
    proof = json_pin(directory / "guard.json", launch["beforeLookupSHA256"])
    for k, expected in {
        **binds, "stage": "before-lookup", "entryId": review["entryId"], "jdk": plan["jdk"],
        "pid": pid, "peerJarFileURL": plan["lookupURLs"][peer],
        "runnerSHA256": review["runnerSHA256"], "osRuntimeSHA256": review["osRuntimeSHA256"],
        "metadataSHA256": metadata_pin(archive),
        "checks": dict.fromkeys(CHECKS, True),
    }.items():
        same(proof[k], expected, "before lookup", k, role=role)
    req(all(proof["checks"][k] is True for k in CHECKS), "before lookup", "typed denial checks",
        "all required booleans true", proof["checks"], role=role)
    # A stat result is optional context. Neither result proves or replaces a denied read.
    if "peerMetadataVisible" in proof:
        req(type(proof["peerMetadataVisible"]) is bool, "before lookup", "peerMetadataVisible",
            "boolean if recorded", proof["peerMetadataVisible"], role=role)
    raw_proof = read(directory / "guard.log", 64 << 10)
    req(raw_proof and sha(raw_proof) == proof["checksLogSHA256"], "before lookup",
        "denial check evidence", "nonempty independently pinned guard.log", sha(raw_proof), role=role)
    same(launch["afterArchiveSHA256"], archive["sha256"], "launch receipt", "unchanged archive", role=role)
    exit_code = read(directory / "probe.code", 16)
    stderr = read(directory / "probe.err", 64 << 10)
    req(integer(launch["exitCode"], 0, 255), "probe process", "raw exit type", "integer exit code",
        launch["exitCode"], role=role)
    same((exit_code.decode("ascii"), launch["exitCode"], len(stderr)), ("0\n", 0, 0),
         "probe process", "exit and stderr", role=role)
    same(sha(stderr), launch["stderrSHA256"], "probe process", "stderr SHA-256", role=role)
    observed = json_pin(directory / "probe.json", launch["stdoutSHA256"])
    same(sorted(observed), sorted((*binds, "schema", "queries", "footer")),
         "probe stdout", "fields", role=role)
    for k, value in binds.items():
        same(observed[k], value, "probe stdout", k, role=role)
    same(observed["schema"], OUTPUT, "probe stdout", "schema", role=role)
    return observed, {"launchSHA256": run_pin, "guardSHA256": launch["beforeLookupSHA256"],
                      "pid": pid, "startNs": start, "exitNs": end, "view": view,
                      "peerMetadataVisible": proof.get("peerMetadataVisible"),
                      "stdoutSHA256": launch["stdoutSHA256"], "stderrSHA256": launch["stderrSHA256"],
                      "exitCode": launch["exitCode"]}


def read_observation(item, candidates, role, path, slot, source):
    location = {"role": role, "path": path, "slot": slot}
    req(isinstance(item, dict), "observation", "resource", "nonempty resource", item, **location)
    same(sorted(item), ["bytes", "entry", "jarFileURL", "sha256", "url"],
         "observation", "resource fields", **location)
    same(item["jarFileURL"], source, "observation", "source URL", **location)
    same(item["entry"], path, "observation", "member", **location)
    prefix = "jar:" + source + "!/"
    url = item["url"]
    req(isinstance(url, str) and url.startswith(prefix)
        and not any(x in url for x in ("?", "#", "\\", "\n", "\r"))
        and unquote_to_bytes(url[len(prefix):]) == path.encode("ascii"),
        "observation", "exact in-role resource URL", prefix + path, url, **location)
    req(isinstance(item["sha256"], str) and re.fullmatch(r"[a-f0-9]{64}", item["sha256"]),
        "observation", "SHA-256 syntax", "lowercase hex digest", item["sha256"], **location)
    req(integer(item["bytes"]), "observation", "size", "bounded integer", item["bytes"], **location)
    hits = [r["occurrenceOrdinal"] for r in candidates
            if (r["sha256"], r["uncompressedBytes"]) == (item["sha256"], item["bytes"])]
    req(hits, "observation", "static content candidate", "matching sha256 and size in this role",
        {"sha256": item["sha256"], "bytes": item["bytes"]}, **location)
    return {**item, "classpathIndex": 0, "possibleStaticOrdinals": hits}


def record_queries(observed, inv, role, recorded, source):
    expected = inv["targets"]
    queries = observed["queries"]
    req(isinstance(queries, list), "observation", "queries", "ordered list", type(queries).__name__, role=role)
    for index, target in enumerate(expected):
        path = target["path"]
        req(index < len(queries), "observation", "missing query", path, None, role=role, path=path)
        row = queries[index]
        req(isinstance(row, dict), "observation", "query fields", "object", type(row).__name__, role=role, path=path)
        same(sorted(row), ["count", "enumerated", "path", "selected"], "observation", "query fields",
             role=role, path=path)
        same(row["path"], path, "observation", "query order", role=role, path=path)
        candidates = target["roles"][role]["occurrences"]
        selected = read_observation(row["selected"], candidates, role, path, "getResource", source)
        items = row["enumerated"]
        req(isinstance(items, list) and 0 < len(items) <= 64, "observation", "enumeration",
            "complete nonempty URL list", items, role=role, path=path)
        req(integer(row["count"], 1, 64) and row["count"] == len(items), "observation", "enumeration count",
            len(items), row["count"], role=role, path=path)
        values = [read_observation(x, candidates, role, path, index, source)
                  for index, x in enumerate(items, 1)]
        # Repeated URLs are retained, but one stable in-role URL returning
        # contradictory bytes is evidence of ambiguity, not a passing match.
        same(values[0], selected, "observation", "selection vs first enumeration", role=role, path=path)
        by_url = {}
        for n, value in enumerate(values, 1):
            key = (value["jarFileURL"], value["entry"])
            fingerprint = (value["sha256"], value["bytes"])
            same(fingerprint, by_url.setdefault(key, fingerprint), "observation", "ambiguous URL bytes",
                 role=role, path=path, slot=n)
        recorded.append({"path": path, "groups": target["groups"], "staticOccurrenceCount": len(candidates),
                         "selected": selected, "enumerated": values, "count": len(values)})
    same(len(queries), len(expected), "observation", "extra query count", role=role)
    footer = observed.get("footer")
    req(isinstance(footer, dict) and footer.get("complete") is True
        and integer(footer.get("queryCount")) and footer == {"complete": True, "queryCount": len(expected)},
        "observation", "completion footer", {"complete": True, "queryCount": len(expected)}, footer, role=role)


def compare(control, instrumented):
    # Each absolute URL has already matched its own pinned S5 archive.
    # Drop only that prefix; keep the exact encoded member and URL order.
    def content(x):
        return x["classpathIndex"], x["url"].partition("!/")[2], x["entry"], x["bytes"], x["sha256"]

    same(len(instrumented), len(control), "pair", "query count")
    for a, b in zip(control, instrumented):
        path = a["path"]
        same(b["path"], path, "pair", "query order", path=path)
        same(content(b["selected"]), content(a["selected"]), "pair", "selected", path=path)
        same(b["count"], a["count"], "pair", "enumerated count", path=path)
        for index, (x, y) in enumerate(zip(a["enumerated"], b["enumerated"]), 1):
            same(content(y), content(x), "pair", "ordered enumeration", path=path, slot=index)


def check(args, out):
    plan = json_pin(args.plan.absolute(), args.expect_plan_sha256)
    inv = load_inventory(args.cache)
    check_plan(plan, inv)
    d, pin = RECEIPTS["s5"]
    s5 = json_pin(args.cache / d / "verification.json", pin)
    same(plan["lookupURLs"], lookup_urls(s5), "plan", "S5 role URLs")
    same(plan["jdk"], jdk_pins(args.cache, s5), "plan", "independent Linux/JDK 8 pin")
    out.update(planSHA256=args.expect_plan_sha256, inventorySHA256=INVENTORY_PIN,
               staticPaths=len(inv["targets"]), staticOccurrences=dict.fromkeys(ROLES, 707))
    required = (args.review, args.expect_review_sha256, args.results,
                args.expect_control_launch_sha256, args.expect_instrumented_launch_sha256)
    if not all(required):
        raise Blocked("no independently pinned approved entry review and two launch receipts; no observation read")
    review = json_pin(args.review.absolute(), args.expect_review_sha256)
    check_review(review, plan, args.expect_plan_sha256)
    out.update(entryReviewSHA256=args.expect_review_sha256, roles={})
    previous = None
    for role in ROLES:
        out["checkingRole"] = role
        seen, launch = check_run(args.results.absolute() / role, role,
                                 getattr(args, "expect_" + role + "_launch_sha256"),
                                 plan, args.expect_plan_sha256, review, args.expect_review_sha256, previous)
        previous = launch
        queries = []
        out["roles"][role] = {**launch, "queries": queries}
        try:
            record_queries(seen, inv, role, queries, plan["lookupURLs"][role])
        finally:
            out["validatedQueries"][role] = len(queries)
    out.pop("checkingRole")
    compare(*(out["roles"][role]["queries"] for role in ROLES))
    out.update(status="RESOURCE_MATCH_ONLY", resourceSelectionVerified=True)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="mode", required=True)
    snapshot = sub.add_parser("freeze", help="read only receipt chain and original ZIP metadata; no lookup")
    compare_files = sub.add_parser("check", help="verify saved, separately authorized resource observations only")
    for command in (snapshot, compare_files):
        command.add_argument("--cache", type=Path, default=Path(".cache"))
    compare_files.add_argument("--plan", type=Path, required=True)
    compare_files.add_argument("--expect-plan-sha256", required=True)
    compare_files.add_argument("--review", type=Path)
    compare_files.add_argument("--expect-review-sha256")
    compare_files.add_argument("--results", type=Path)
    for role in ROLES:
        compare_files.add_argument("--expect-" + role + "-launch-sha256")
    args = parser.parse_args(argv)
    args.cache = args.cache.absolute()
    out = {"schema": "s5-v37-resource-verdict-v2", "archiveState": "REVIEW_REQUIRED",
           "runtimeVerified": False, "resourceSelectionVerified": False,
           "classDefinitionVerified": False, "serviceLoaderEnumerated": False, "providerInstantiated": False,
           "nodeBehaviorVerified": False, "g0_5SignedOff": False, "validatedQueries": dict.fromkeys(ROLES, 0)}
    code = 3
    try:
        if args.mode == "freeze":
            out = freeze(args.cache)
        else:
            check(args, out)
            code = 0
    except (Blocked, FileNotFoundError, PermissionError) as exc:
        out.update(status="BLOCKED", error=str(exc))
    except Difference as exc:
        out.update(status="FAIL", error=str(exc), firstDifference=exc.detail)
        code = 1
    except (OSError, ValueError, TypeError, KeyError, IndexError, AttributeError) as exc:
        out.update(status="FAIL", error=str(exc), firstDifference={"field": "inputOrReceipt", "actual": str(exc)})
        code = 1
    print(json.dumps(out, sort_keys=True, indent=2))
    return code


if __name__ == "__main__":
    sys.exit(main())
