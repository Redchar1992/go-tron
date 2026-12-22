#!/usr/bin/env python3
"""Plan and check G03 fixture resource lookups. Coverage planning reads prior JSON only."""
import argparse
import base64
import hashlib
import io
import json
from pathlib import Path
import re
import sys
import warnings
import zipfile


FORMAT = "g03-fixture-resource-v1"
ROLES = ("control", "instrumented")
PARENT = "bootstrap-only"
MAX_JAR = 16 << 10
MAX_RESULT = 64 << 10
CHOICE = "g03/fixture/choice.txt"
CLASS = "g03/fixture/Marker.class"
REPEAT = "g03/fixture/repeat.txt"
VARIANT = "g03/fixture/variant.txt"
ABSENT = "g03/fixture/absent.txt"
SERVICE = "META-INF/services/g03.fixture.TestService"
SERVICES = "META-INF/services/"
QUERIES = (("resource", CHOICE), ("class-resource", CLASS), ("resource", REPEAT), ("resource", VARIANT),
           ("service", SERVICE), ("resource", ABSENT))
RECIPES = {
    "alpha": ((CHOICE, b"same bytes\n"), (CLASS, b"inert class-name fixture alpha\n"),
              (REPEAT, b"same physical entry\n"), (REPEAT, b"same physical entry\n"),
              (VARIANT, b"first in one JAR\n"), (VARIANT, b"second in one JAR\n"),
              (SERVICE, b"# first file\n g03.fixture.First\n\ng03.fixture.Shared # keep order\n")),
    "beta": ((CHOICE, b"different bytes\n"),
             (SERVICE, b"g03.fixture.Shared\ng03.fixture.Second\ng03.fixture.Shared\n")),
    "gamma": ((CHOICE, b"same bytes\n"), (CLASS, b"inert class-name fixture gamma\n"),
              (SERVICE, b"g03.fixture.Last\n")),
}
JDK_KEYS = ("version", "releaseSHA256", "javaSHA256", "imageSHA256")


def need(ok, message):
    if not ok:
        raise ValueError(message)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def require_pin(value):
    need(isinstance(value, str) and re.fullmatch(r"[a-f0-9]{64}", value), "invalid SHA-256 pin")
    return value


def file_sha(path, limit):
    need(path.is_file() and not path.is_symlink() and path.resolve() == path, "not a pinned regular file: " + path.name)
    need(path.stat().st_size <= limit, "digest budget exceeded: " + path.name)
    h = hashlib.sha256()
    left = limit
    with path.open("rb") as f:
        while True:
            block = f.read(min(left + 1, 256 << 10))
            if not block:
                return h.hexdigest()
            left -= len(block)
            need(left >= 0, "digest budget exceeded while reading")
            h.update(block)


def read(path, limit):
    if not path.exists():
        raise FileNotFoundError(path)
    need(path.is_file() and not path.is_symlink() and path.resolve() == path, "not a plain input file: " + path.name)
    with path.open("rb") as f:
        result = f.read(limit + 1)
    need(len(result) <= limit, "input exceeds byte budget: " + path.name)
    return result


def json_pin(path, pin):
    def unique(members):
        obj = {}
        for k, v in members:
            need(k not in obj, "duplicate JSON key: " + k)
            obj[k] = v
        return obj

    raw = read(path, 1 << 20)
    need(sha(raw) == require_pin(pin), "JSON SHA-256 mismatch: " + path.name)
    obj = json.loads(raw, object_pairs_hook=unique)
    need(isinstance(obj, dict), "expected JSON object: " + path.name)
    return obj


def json_bytes(result):
    return (json.dumps(result, sort_keys=True, indent=2) + "\n").encode("ascii")


def write_new(path, data):
    with path.open("xb") as dst:
        dst.write(data)


def encode_rows(rows):
    return "".join("\t".join(row) + "\n" for row in rows).encode("ascii")


def plan_rows(doc, role):
    return [
        ("PLAN", FORMAT, role, PARENT, *(doc["jdk"][f] for f in JDK_KEYS), doc["probeSHA256"]),
        *(("A", a["id"], a["sha256"]) for a in doc["roles"][role]["classpath"]),
        *(("Q", kind, path) for kind, path in QUERIES),
    ]


def fixture_manifest(root, jdk, probe_sha):
    """Build metadata independently of any probe output."""
    doc = {"schema": FORMAT, "parent": PARENT, "jdk": jdk, "probeSHA256": probe_sha,
           "queries": [list(q) for q in QUERIES], "roles": {}, "runtimeVerified": False}
    for role in ROLES:
        cp = [{"id": name, "sha256": file_sha(root / role / (name + ".jar"), MAX_JAR)} for name in RECIPES]
        doc["roles"][role] = {"classpath": cp}
        doc["roles"][role]["planSHA256"] = sha(encode_rows(plan_rows(doc, role)))
    return doc


def stage(root, home):
    # A new work area may contain only the one compiled fixture probe.
    need({p.name for p in root.iterdir()} == {"probe-classes"}, "fixture work directory is not fresh")
    classes = root / "probe-classes"
    probe = read(classes / "ResourceProbe.class", 64 << 10)
    need({p.name for p in classes.iterdir()} == {"ResourceProbe.class"}
         and probe[:8] == bytes.fromhex("cafebabe00000034"), "expected one Java 8 probe class")
    release = read(home / "release", 64 << 10)
    found = re.findall(rb'^JAVA_VERSION="([A-Za-z0-9_.+-]+)"$', release, flags=re.M)
    need(len(found) == 1, "cannot pin JDK version from release")
    images = [p for p in (home / "lib/modules", home / "jre/lib/rt.jar", home / "lib/rt.jar") if p.is_file()]
    need(len(images) == 1, "cannot identify the JDK runtime image")
    jdk = {"version": found[0].decode("ascii"), "releaseSHA256": sha(release),
           "javaSHA256": file_sha(home / "bin/java", 8 << 20),
           "imageSHA256": file_sha(images[0], 384 << 20)}
    for index, role in enumerate(ROLES):
        directory = root / role
        directory.mkdir(mode=0o700)
        for name, entries in RECIPES.items():
            with zipfile.ZipFile(directory / (name + ".jar"), "x") as archive, warnings.catch_warnings():
                warnings.filterwarnings("ignore", "Duplicate name:", UserWarning)
                for key, content in entries:
                    # Distinct archive identities per role with identical resource semantics.
                    archive.writestr(zipfile.ZipInfo(key, date_time=(1980, 1, 1 + index, 0, 0, 0)), content)
    doc = fixture_manifest(root, jdk, sha(probe))
    data = json_bytes(doc)
    write_new(root / "manifest.json", data)
    for role in ROLES:
        write_new(root / role / "plan.tsv", encode_rows(plan_rows(doc, role)))
    return {"fixtureOnly": True, "manifestSHA256": sha(data), "jdk": doc["jdk"],
            "probeSHA256": doc["probeSHA256"], "roles": doc["roles"], "runtimeVerified": False}


def check_jar(path, expected_pin, recipe):
    raw = read(path, MAX_JAR)
    need(sha(raw) == expected_pin, "fixture jar SHA-256 mismatch: " + path.name)
    # Count physical ZIP occurrences independently of JVM URL enumeration.
    with zipfile.ZipFile(io.BytesIO(raw)) as archive:
        members = archive.infolist()
        need(len(members) == len(recipe), "fixture physical occurrence count changed: " + path.name)
        for info, (name, content) in zip(members, recipe):
            need(info.orig_filename == info.filename == name and info.file_size == len(content)
                 and info.compress_type == zipfile.ZIP_STORED,
                 "fixture physical entry path, size or order changed: " + path.name)
            need(archive.read(info) == content, "fixture physical entry bytes or order changed: " + path.name)


def validate_manifest(root, pin, doc):
    need(doc["schema"] == FORMAT and doc["parent"] == PARENT and doc["runtimeVerified"] is False
         and doc["queries"] == [list(q) for q in QUERIES] and set(doc["roles"]) == set(ROLES)
         and set(doc["jdk"]) == set(JDK_KEYS), "not the complete G03 fixture manifest")
    need(re.fullmatch(r"[A-Za-z0-9_.+-]+", doc["jdk"]["version"]), "invalid JDK version receipt")
    for field in JDK_KEYS[1:]:
        require_pin(doc["jdk"][field])
    probe = read(root / "probe-classes" / "ResourceProbe.class", 64 << 10)
    need(sha(probe) == require_pin(doc["probeSHA256"])
         and probe[:8] == bytes.fromhex("cafebabe00000034"), "fixture probe digest or Java 8 version differs")
    for role in ROLES:
        entry = doc["roles"][role]
        ids = [a["id"] for a in entry["classpath"]]
        need(ids == list(RECIPES), "unexpected classpath order or fixture source")
        expected = encode_rows(plan_rows(doc, role))
        need(sha(expected) == require_pin(entry["planSHA256"])
             and read(root / role / "plan.tsv", 8192) == expected, "fixture plan digest or rows differ")
        for art in entry["classpath"]:
            ident = art["id"]
            check_jar(root / role / (ident + ".jar"), require_pin(art["sha256"]), RECIPES[ident])
    return {"manifestSHA256": pin, "jdk": doc["jdk"], "probeSHA256": doc["probeSHA256"], "parent": PARENT}


def expected_sources(kind, name):
    result = []
    for index, (ident, entries) in enumerate(RECIPES.items()):
        bodies = [data for p, data in entries if p == name]
        if not bodies:
            continue
        # URL enumeration is per source, not per physical ZIP occurrence. Do
        # not guess a JVM's same-JAR winner. The exact physical recipe already
        # passed check_jar; compare the two roles' actual chosen bytes below.
        result.append(tuple((str(index), ident, name, str(len(data)), sha(data),
                             base64.b64encode(data).decode("ascii") if kind == "service" else "-")
                            for data in bodies))
    return result


def row_dict(fields, kind):
    index, source, path, size, digest, body = fields
    item = {"classpathIndex": int(index), "sourceId": source, "entry": path,
            "bytes": int(size), "sha256": digest}
    if kind == "service":
        raw = base64.b64decode(body, validate=True)
        need(len(raw) == item["bytes"] and sha(raw) == digest, "service text digest or size differs")
        declarations = []
        for ordinal, line in enumerate(raw.decode("ascii").splitlines(), start=1):
            provider = line.partition("#")[0].strip()
            if provider:
                need(re.fullmatch(r"g03\.fixture\.[A-Za-z][A-Za-z0-9]*", provider), "non-fixture provider declaration")
                declarations.append({"fileLine": ordinal, "provider": provider})
        item["serviceTextBase64"] = body
        item["providerDeclarations"] = declarations
    return item


def parse_result(raw, manifest, role):
    need(raw and len(raw) <= MAX_RESULT and raw.endswith(b"\n"), "empty or incomplete JVM stdout")
    lines = raw.decode("ascii").split("\n")
    cursor = 0

    def take(what, *rows):
        nonlocal cursor
        need(cursor < len(lines) - 1, what)
        actual = tuple(lines[cursor].split("\t"))
        need(actual in rows, what)
        cursor += 1
        return actual

    manifest_role = manifest["roles"][role]
    take("role, plan, JDK, probe or parent binding mismatch",
         ("RESULT", FORMAT, role, manifest_role["planSHA256"], PARENT,
          *(manifest["jdk"][key] for key in JDK_KEYS), manifest["probeSHA256"], "runtimeVerified=false"))
    for a in manifest_role["classpath"]:
        take("classpath origin, digest or order mismatch", ("A", a["id"], a["sha256"]))
    result = []
    for kind, path in QUERIES:
        take("omitted, unexpected or reordered resource query: " + path, ("Q", kind, path))
        expected = expected_sources(kind, path)
        selected = take("getResource selection, origin or digest mismatch: " + path,
                        *(("S", *row) for row in (expected[0] if expected else (("-",),))))
        seen = []
        for candidates in expected:
            line = take("getResources occurrence, origin, order or digest differs: " + path,
                        *(("E", *row) for row in candidates))
            seen.append(row_dict(line[1:], kind))
        take("resource occurrence count mismatch or trailing source: " + path, ("N", str(len(seen))))
        chosen = row_dict(selected[1:], kind) if expected else None
        need(chosen == (seen[0] if seen else None), "selection differs from first enumerated resource: " + path)
        result.append({"path": path, "kind": kind, "selected": chosen,
                       "enumerated": seen, "count": len(seen),
                       "physicalFixtureOccurrences": sum(map(len, expected))})
    take("missing complete JVM footer", ("DONE", str(len(QUERIES))))
    need(cursor == len(lines) - 1, "unexpected data after JVM footer")
    return result


def check_results(root, pin, report):
    doc = json_pin(root / "manifest.json", pin)
    report["binding"] = validate_manifest(root, pin, doc)
    report["roles"] = {}
    for role in ROLES:
        directory = root / role
        code = read(directory / "probe.code", 16).decode("ascii").strip()
        raw = read(directory / "probe.tsv", MAX_RESULT)
        stderr = read(directory / "probe.err", 4096)
        receipt = {"exitCode": int(code), "stdoutSHA256": sha(raw), "stderrSHA256": sha(stderr),
                   "orderedClasspath": doc["roles"][role]["classpath"], "planSHA256": doc["roles"][role]["planSHA256"]}
        report["roles"][role] = receipt
        need(code == "0" and not stderr, "fixture probe failed or emitted diagnostics: " + role)
        receipt["queries"] = parse_result(raw, doc, role)
    need(report["roles"]["control"]["queries"] == report["roles"]["instrumented"]["queries"],
         "role resource observations differ")
    report["status"] = "FIXTURE_RESOURCE_MATCH"


def coverage(g01, pin01, g02, pin02):
    baseline = json_pin(g01 / "verification.json", pin01)
    review = json_pin(g02 / "verification.json", pin02)
    need(baseline["task"] == "G01" and baseline["archiveState"] == "REVIEW_REQUIRED"
         and baseline["runtimeVerified"] is False and review["task"] == "G02"
         and review["g01ReportSHA256"] == pin01 and review["runtimeVerified"] is False
         and review["status"] == "STATIC_LINE_MATCH", "not the pinned G01/G02 static evidence")
    prior = baseline["receipts"]
    single = json_pin(g01 / "inspection.json", prior["inspection"]["reportSHA256"])
    pair = json_pin(g01 / "comparison.json", prior["comparison"]["reportSHA256"])
    need(prior["inspection"]["exitCode"] == prior["comparison"]["exitCode"] == 2
         and single["status"] == pair["status"] == "REVIEW_REQUIRED"
         and single["runtimeVerified"] is False and pair["runtimeVerified"] is False
         and single["jarSHA256"] == pair["instrumentedSHA256"]
         and all(pair[r + "SHA256"] == baseline["layouts"][r]["jarSHA256"] for r in ROLES)
         and pair["duplicateDifferences"] == [] and pair["serviceDifferences"] == []
         and not any(pair["providerChanges"].values()), "unexpected G01 coverage state")
    targets = {}
    for path, pins in sorted(single["duplicateClasses"].items()):
        if len(set(pins)) > 1:
            need(path.endswith(".class") and all(require_pin(pin) for pin in pins),
                 "invalid static class occurrence record")
            targets[path] = {"path": path, "groups": ["class-resource"], "orderedStaticOccurrenceSHA256": pins,
                             "staticOccurrencesAgreeAcrossRoles": True,
                             "pending": ["actual getResource URL/digest", "ordered getResources observations"],
                             "classDefinitionVerified": False}
    count_class = len(targets)
    resources = single["duplicateResources"]
    need(len(set(resources)) == len(resources) and not set(resources) & set(targets), "ambiguous static path inventory")
    services = sorted(p for p in set(resources) | set(pair["occurrences"]) if p.startswith(SERVICES))
    for path in resources:
        targets[path] = {"path": path, "groups": ["duplicate-resource"],
                         "pending": ["pin physical occurrence list", "actual URL/digest and enumeration"]}
    for path in services:
        entry = targets.setdefault(path, {"path": path, "groups": [], "pending": []})
        entry["groups"].append("service-descriptor")
        entry["pending"].extend(["pin ordered descriptor bytes", "observe raw declarations without instantiation"])
    totals = {"differentClassPaths": count_class, "duplicateResourcePaths": len(resources), "servicePaths": pair["servicePaths"]}
    need(totals == review["remainingRuntime"] and count_class == single["differentClassPaths"]
         and len(resources) == pair["duplicateResourcePaths"]
         and len(services) <= pair["servicePaths"], "static coverage counts do not reconcile")
    missing = pair["servicePaths"] - len(services)
    return {
        "schema": "s5-resource-coverage-plan-only", "status": "REAL_LOOKUP_NOT_RUN", "runtimeVerified": False,
        "g01VerificationSHA256": pin01, "g02VerificationSHA256": pin02,
        "staticInspectionSHA256": prior["inspection"]["reportSHA256"],
        "staticComparisonSHA256": prior["comparison"]["reportSHA256"],
        "expectedJARSHA256": {role: pair[role + "SHA256"] for role in ROLES}, "counts": totals,
        "namedTargetPaths": len(targets), "targets": [targets[k] for k in sorted(targets)],
        "serviceInventory": {"total": pair["servicePaths"], "knownPaths": services,
                             "overlapWithDuplicateResources": len(set(services) & set(resources)),
                             "unnamedPaths": missing, "complete": missing == 0},
        "authorizationNeeded": ["read-only complete name/occurrence/digest inventory from both fixed originals",
                                "dedicated offline Linux/JDK8 resource-only lookup with independently fixed loader, "
                                "artifact order and request manifest; no class definition, provider execution or node"],
        "runtimeObservationCounts": {"classResource": 0, "duplicateResource": 0, "serviceDescriptor": 0},
    }


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    modes = parser.add_subparsers(dest="mode", required=True)
    prep = modes.add_parser("fixtures", help="generate only the built-in synthetic fixture recipes")
    prep.add_argument("--work", type=Path, required=True)
    prep.add_argument("--jdk-home", type=Path, required=True)
    verify = modes.add_parser("check", help="check the two built-in fixture transcripts")
    verify.add_argument("--work", type=Path, required=True)
    verify.add_argument("--expect-manifest-sha256", required=True)
    plan = modes.add_parser("coverage", help="construct a non-executable coverage plan using just static JSON")
    for step in ("g01", "g02"):
        plan.add_argument("--" + step, type=Path, required=True)
        plan.add_argument("--expect-" + step + "-sha256", required=True)
    args = parser.parse_args(argv)
    result = {"schema": FORMAT, "runtimeVerified": False, "classDefinitionVerified": False,
              "serviceLoaderEnumerated": False, "providerInstantiated": False, "nodeBehaviorVerified": False}
    rc = 0
    try:
        if args.mode == "fixtures":
            result.update(status="FIXTURE_READY", **stage(args.work.resolve(strict=True), args.jdk_home.resolve(strict=True)))
        elif args.mode == "check":
            check_results(args.work.resolve(strict=True), args.expect_manifest_sha256, result)
        else:
            result = coverage(args.g01.resolve(strict=True), args.expect_g01_sha256,
                              args.g02.resolve(strict=True), args.expect_g02_sha256)
    except (FileNotFoundError, PermissionError) as err:
        rc = 3
        result.update(status="BLOCKED", error=str(err))
    except (OSError, ValueError, TypeError, IndexError, KeyError, AttributeError, zipfile.BadZipFile) as err:
        rc = 1
        result.update(status="FAIL", error=str(err))
    sys.stdout.write(json_bytes(result).decode("ascii"))
    return rc


if __name__ == "__main__":
    raise SystemExit(main())
