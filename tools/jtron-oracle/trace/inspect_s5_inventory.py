#!/usr/bin/env python3
"""Freeze the S5 original JAR occurrence inventory as static evidence, not a probe plan."""
import argparse
from collections import Counter, defaultdict
import json
from pathlib import Path
import re
import stat
import sys
import zipfile

from jar_zip import JarArchive, jar_sha256
from prepare import TARGET
from resource_probe import json_pin, require_pin


ROLES = ("control", "instrumented")
SERVICES = "META-INF/services/"
SERVICE_LIMIT = 1 << 20
BINARY_NAME = re.compile(r"[A-Za-z_$][A-Za-z0-9_$]*(?:\.[A-Za-z_$][A-Za-z0-9_$]*)*")


class Difference(ValueError):
    def __init__(self, phase, field, expected, actual, **where):
        self.detail = dict(phase=phase, field=field, expected=expected, actual=actual, **where)
        label = ":".join(str(where[k]) for k in ("role", "path", "occurrenceOrdinal") if k in where)
        super().__init__(f"{phase}: {field} differs" + (f" ({label})" if label else ""))


def same(actual, expected, phase, field, **where):
    if actual != expected:
        raise Difference(phase, field, expected, actual, **where)


def same_paths(actual, expected, phase, **where):
    actual, expected = set(actual), set(expected)
    if actual != expected:
        path = min(actual ^ expected)
        raise Difference(phase, "pathPresent", path in expected, path in actual, path=path, **where)


def same_order(actual, expected, phase, field, **where):
    if actual != expected:
        for n, (a, e) in enumerate(zip(actual, expected), 1):
            if a != e:
                raise Difference(phase, field, e, a, sequenceOrdinal=n, **where)
        n = min(len(actual), len(expected))
        raise Difference(phase, field + "Count", len(expected), len(actual), sequenceOrdinal=n + 1,
                         nextExpected=expected[n:n+1], nextActual=actual[n:n+1], **where)


def parse_service(path, data):
    """Strict UTF-8 with ordinary Java descriptor line breaks; not ServiceLoader."""
    if not BINARY_NAME.fullmatch(path.removeprefix(SERVICES)):
        raise ValueError("invalid service binary name")
    text = data.decode("utf-8")
    # Do not accept line boundaries that have different meanings in Python's
    # splitlines and in a Java text reader. Preserve raw bytes via their hash.
    if any((ord(c) < 32 and c not in "\t\r\n") or 127 <= ord(c) < 160 or c in "\u2028\u2029"
           for c in text):
        raise ValueError("ambiguous descriptor control character")
    declarations = []
    for n, raw in enumerate(re.split(r"\r\n|\r|\n", text), 1):
        name = raw.partition("#")[0].strip(" \t")
        if name:
            if not BINARY_NAME.fullmatch(name):
                raise ValueError(f"invalid provider binary name on line {n}")
            declarations.append({"line": n, "provider": name})
    historical = [p for line in text.splitlines() if (p := line.partition("#")[0].strip())]
    if historical != [d["provider"] for d in declarations]:
        raise ValueError("disagrees with the G01 descriptor text interpretation")
    return declarations


def file_identity(path):
    info = path.lstat()
    same(stat.S_ISREG(info.st_mode) and path.resolve() == path, True, "archive identity",
         "regularPath", source=path.name)
    same(stat.S_IMODE(info.st_mode), 0o400, "archive identity", "readOnlyMode", source=path.name)
    return info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns, info.st_ctime_ns


def collect(stream, role, extra_paths=(), expected_layout=None):
    """Use G01's verified physical walk for payloads; cross-check central ordinals separately."""
    archive = JarArchive(stream)
    if expected_layout is not None:
        same(archive.layout, expected_layout, "G01 binding", "zipLayout", role=role)
    with zipfile.ZipFile(stream) as central:
        refs = central.infolist()
    same(len(refs), len(archive.members), "central metadata", "recordCount", role=role)
    for index, (ref, item) in enumerate(zip(refs, archive.members), 1):
        actual = (item.name, item.offset, item.header.size, item.header.packed, item.header.crc, item.header.method)
        prior = (ref.orig_filename, ref.header_offset, ref.file_size, ref.compress_size, ref.CRC, ref.compress_type)
        same(actual, prior, "central metadata", "record", role=role, centralOrdinal=index, path=item.name)
    counts = Counter(item.name for item in archive.members if not item.name.endswith("/"))
    duplicate_classes = {p for p, count in counts.items() if count > 1 and p.endswith(".class")}
    duplicate_resources = {p for p, count in counts.items() if count > 1 and not p.endswith(".class")}
    services = {p for p in counts if p.startswith(SERVICES)}
    selected = duplicate_classes | duplicate_resources | services | set(extra_paths)
    for path in sorted(extra_paths):
        same(path in counts, True, "G02 binding", "pathPresent", role=role, path=path)

    records, first, service_order = defaultdict(list), {}, []
    for central_ordinal, item in enumerate(archive.members, 1):
        name = item.name
        if name not in selected:
            continue
        path_ordinal = len(records[name]) + 1
        try:
            digest, data = archive.payload(item, retain_up_to=SERVICE_LIMIT if name in services else None)
            row = {"centralOrdinal": central_ordinal, "occurrenceOrdinal": path_ordinal,
                   "localHeaderReferenceOffset": item.offset, "aliasOfOccurrenceOrdinal": first.get(item.offset),
                   "uncompressedBytes": item.header.size, "crc32": f"{item.header.crc:08x}", "sha256": digest}
            if name in services:
                row["declarations"] = parse_service(name, data)
                service_order.append({"path": name, "centralOrdinal": central_ordinal,
                                      "occurrenceOrdinal": path_ordinal})
        except (OSError, ValueError) as exc:
            raise Difference("member read", "payloadOrDescriptor", "verified bytes and unambiguous text", str(exc),
                             role=role, path=name, occurrenceOrdinal=path_ordinal) from exc
        first.setdefault(item.offset, path_ordinal)
        records[name].append(row)
    return {"duplicateClasses": duplicate_classes, "duplicateResources": duplicate_resources, "services": services,
            "records": records, "serviceOrder": service_order, "zipLayout": archive.layout}


def scan(path, role, pin, size, expected_layout, extra_paths):
    before = file_identity(path)
    same(before[2], size, "archive identity", "bytes", role=role)
    with path.open("rb") as stream:
        same(jar_sha256(stream), pin, "archive identity", "sha256", role=role)
        try:
            result = collect(stream, role, extra_paths, expected_layout)
        except Difference:
            raise
        except (ValueError, zipfile.BadZipFile) as exc:
            raise Difference("archive validation", "structure", "verified G01 ZIP32 layout", str(exc), role=role) from exc
    same(file_identity(path), before, "archive identity", "unchangedFile", role=role)
    result["archive"] = {"source": "originals/" + path.name, "sha256": pin, "bytes": size,
                         "zipLayout": result["zipLayout"]}
    return result


def match_scans(clean, traced):
    for field in ("services", "duplicateClasses", "duplicateResources"):
        same_paths(traced[field], clean[field], "pair " + field, role="instrumented")
    paths = clean["services"] | clean["duplicateClasses"] | clean["duplicateResources"]
    for path in sorted(paths):
        a, b = clean["records"][path], traced["records"][path]
        same(len(b), len(a), "pair occurrence", "count", path=path, role="instrumented")
        for x, y in zip(a, b):
            for field in ("aliasOfOccurrenceOrdinal", "sha256", "uncompressedBytes", "crc32", "declarations"):
                same(y.get(field), x.get(field), "pair occurrence", field, path=path, role="instrumented",
                     occurrenceOrdinal=x["occurrenceOrdinal"])
    same_order([r["path"] for r in traced["serviceOrder"]], [r["path"] for r in clean["serviceOrder"]],
               "pair service order", "centralServicePath", role="instrumented")


def pinned_receipt(path, pin, source):
    try:
        return json_pin(path, pin)
    except ValueError as exc:
        raise Difference("receipt validation", "pinnedJSON", "complete JSON matching its independent pin",
                         str(exc), source=source) from exc


def receipts(args, report):
    dirs = {step: getattr(args, step).resolve(strict=True) for step in ("s5", "g01", "g02", "g03")}
    pins = {step: require_pin(getattr(args, "expect_" + step + "_sha256")) for step in dirs}
    data = {step: pinned_receipt(dirs[step] / "verification.json", pin, step + "/verification.json")
            for step, pin in pins.items()}
    s5, g1, g2, g3 = (data[step] for step in dirs)
    report["evidence"] = {step + "VerificationSHA256": pin for step, pin in pins.items()}
    for name, value in data.items():
        same(value["runtimeVerified"], False, "receipt scope", "runtimeVerified", source=name)
    for stage, g in (("G01", g1), ("G02", g2), ("G03", g3)):
        same((g["task"], g["result"]), (stage, "PASS"), "receipt scope", "task/result", source=stage)
    same(g1["originalReportSHA256"], pins["s5"], "receipt chain", "S5 verification SHA-256")
    same(g2["g01ReportSHA256"], pins["g01"], "receipt chain", "G01 verification SHA-256")
    same(g1["archiveState"], "REVIEW_REQUIRED", "receipt scope", "G01 archiveState")
    same(g3["realJarsRead"], False, "receipt scope", "G03 realJarsRead")
    independent = {}
    for stage in ("inspection", "comparison"):
        r = g1["receipts"][stage]
        same((r["report"], r["exitCode"]), (stage + ".json", 2), "G01 receipt", "report and raw exit", source=stage)
        independent[stage] = pinned_receipt(dirs["g01"] / r["report"], r["reportSHA256"], "g01/" + r["report"])
        same((independent[stage]["status"], independent[stage]["runtimeVerified"],
              independent[stage]["traceRevision"]), ("REVIEW_REQUIRED", False, TARGET),
             "G01 receipt", "status/runtime/revision", source=stage)
        report["evidence"]["g01" + stage.capitalize() + "SHA256"] = r["reportSHA256"]
    single, pair = independent["inspection"], independent["comparison"]
    for field in ("duplicateDifferences", "serviceDifferences", "missingExpectedChanges", "unexpectedChanges"):
        same(pair[field], [], "G01 comparison", field)
    same(any(pair["providerChanges"].values()), False, "G01 comparison", "providerChanges")

    same((g2["reviewFile"], g2["staticExitCode"]), ("review-final.json", 0), "G02 receipt", "report and raw exit")
    inner = pinned_receipt(dirs["g02"] / "review-final.json", g2["reviewSHA256"], "g02/review-final.json")
    same((inner["status"], inner["runtimeVerified"]), ("STATIC_LINE_MATCH", False), "G02 receipt", "status/runtime")
    same(inner["g01"]["comparisonSHA256"], report["evidence"]["g01ComparisonSHA256"],
         "G02 receipt", "comparison SHA-256")
    same_order(sorted(c["path"] for c in inner["classes"]), pair["innerClassesForReview"], "G02 receipt", "inner class paths")
    report["evidence"]["g02ReviewSHA256"] = g2["reviewSHA256"]

    same((g3["coverage"]["file"], g3["coverage"]["exitCode"]), ("coverage.json", 0), "G03 receipt", "coverage and raw exit")
    coverage = pinned_receipt(dirs["g03"] / "coverage.json", g3["coverage"]["sha256"], "g03/coverage.json")
    fixture = pinned_receipt(dirs["g03"] / "live-final/check.stdout", g3["fixtureResultSHA256"], "g03/live-final/check.stdout")
    same((fixture["status"], fixture["runtimeVerified"]), ("FIXTURE_RESOURCE_MATCH", False), "G03 receipt", "fixture status/runtime")
    same([len(fixture["roles"][r]["queries"]) for r in ROLES], [6, 6], "G03 receipt", "fixture queries")
    for field in ("classDefinitionVerified", "serviceLoaderEnumerated", "providerInstantiated", "nodeBehaviorVerified"):
        same(fixture[field], False, "G03 receipt", field)
    same((coverage["status"], coverage["runtimeVerified"]), ("REAL_LOOKUP_NOT_RUN", False), "G03 receipt", "coverage status/runtime")
    same(coverage["runtimeObservationCounts"], dict(classResource=0, duplicateResource=0, serviceDescriptor=0),
         "G03 receipt", "real observation counts")
    same(coverage["g01VerificationSHA256"], pins["g01"], "G03 receipt", "G01 verification SHA-256")
    same(coverage["g02VerificationSHA256"], pins["g02"], "G03 receipt", "G02 verification SHA-256")
    same(coverage["staticComparisonSHA256"], report["evidence"]["g01ComparisonSHA256"], "G03 receipt", "comparison SHA-256")
    same(coverage["staticInspectionSHA256"], report["evidence"]["g01InspectionSHA256"], "G03 receipt", "inspection SHA-256")
    same(coverage["counts"], g2["remainingRuntime"], "G03 receipt", "reported denominators")
    report["evidence"].update(g03CoverageSHA256=g3["coverage"]["sha256"], g03FixtureSHA256=g3["fixtureResultSHA256"])

    for r in ROLES:
        original = s5["roles"][r]
        pin = require_pin(original["jarSHA256"])
        for label, value in (
            ("G01 summary", g1["layouts"][r]["jarSHA256"]), ("G01 comparison", pair[r + "SHA256"]),
            ("G02 review", inner["jars"][r]["sha256"]), ("G03 coverage", coverage["expectedJARSHA256"][r]),
        ):
            same(value, pin, "independent archive pins", "sha256", role=r, source=label)
        same(g1["layouts"][r]["archiveBytes"], original["bytes"], "independent archive pins", "bytes", role=r)
    same(single["jarSHA256"], s5["roles"]["instrumented"]["jarSHA256"], "G01 inspection", "sha256")
    same(len({s5["roles"][r]["jarSHA256"] for r in ROLES}), 2, "archive identity", "distinctRolePins")
    return dirs["g01"], s5["roles"], single, pair, inner, coverage


def reconcile(scans, single, pair, inner, coverage):
    match_scans(*[scans[r] for r in ROLES])
    clean = scans["control"]
    for r in ROLES:
        scan_data = scans[r]
        same_paths(scan_data["duplicateClasses"], single["duplicateClasses"], "G01 duplicate classes", role=r)
        same_paths(scan_data["duplicateResources"], single["duplicateResources"], "G01 duplicate resources", role=r)
        for path, pins in sorted(single["duplicateClasses"].items()):
            same_order([o["sha256"] for o in scan_data["records"][path]], pins,
                       "G01 inspected class occurrence", "sha256", role=r, path=path)
        for reviewed in inner["classes"]:
            path = reviewed["path"]
            a = scan_data["records"][path]
            b = reviewed["roles"][r]
            same(len(a), b["occurrences"], "G02 inner class", "count", role=r, path=path)
            same(a[0]["sha256"], b["sha256"], "G02 inner class", "sha256", role=r, path=path)
            same(a[0]["localHeaderReferenceOffset"], b["localOffset"], "G02 inner class", "localOffset", role=r, path=path)
            same_order([o["sha256"] for o in a], pair["occurrences"][path][r],
                       "G01 inner class comparison", "sha256", role=r, path=path)

    classes = {p for p in clean["duplicateClasses"] if len({o["sha256"] for o in clean["records"][p]}) > 1}
    resources, services = clean["duplicateResources"], clean["services"]
    same(len(classes), single["differentClassPaths"], "G01 inspection", "differentClassPaths")
    same(len(resources), pair["duplicateResourcePaths"], "G01 comparison", "duplicateResourcePaths")
    same(len(services), pair["servicePaths"], "G01 comparison", "servicePaths")
    counts = dict(differentClassPaths=len(classes), duplicateResourcePaths=len(resources), servicePaths=len(services))
    same(counts, coverage["counts"], "G03 coverage", "derivedCounts")

    prior_services = coverage["serviceInventory"]
    same_paths(services & resources, prior_services["knownPaths"], "G03 named service overlap")
    same(len(services & resources), prior_services["overlapWithDuplicateResources"], "G03 coverage", "overlapCount")
    newly_named = services - set(prior_services["knownPaths"])
    same(len(newly_named), prior_services["unnamedPaths"], "G03 coverage", "newlyNamedServiceCount")
    earlier = {e["path"]: e for e in coverage["targets"]}
    same(len(earlier), len(coverage["targets"]), "G03 coverage", "uniquePathCount")
    same_paths(classes | resources | (services & resources), earlier, "G03 named path inventory")
    for path in sorted(classes):
        same_order([o["sha256"] for o in clean["records"][path]], earlier[path]["orderedStaticOccurrenceSHA256"],
                   "G03 class coverage", "sha256", path=path)

    targets = []
    for path in sorted(classes | resources | services):
        groups = [name for name, keys in (
            ("class-resource", classes), ("duplicate-resource", resources), ("service-descriptor", services),
        ) if path in keys]
        if path in earlier:
            same_order(groups, earlier[path]["groups"], "G03 named coverage", "groups", path=path)
        targets.append({"path": path, "groups": groups, "roles": {
            r: {"sourceRole": r, "occurrenceCount": len(scans[r]["records"][path]), "occurrences": scans[r]["records"][path]}
            for r in ROLES}})
    summary = {}
    archives = {}
    for r in ROLES:
        vals = [t["roles"][r] for t in targets]
        summary[r] = {
            "targetOccurrences": sum(v["occurrenceCount"] for v in vals),
            "aliasedTargetOccurrences": sum(o["aliasOfOccurrenceOrdinal"] is not None for v in vals for o in v["occurrences"]),
            "classResourceOccurrences": sum(len(scans[r]["records"][p]) for p in classes),
            "duplicateResourceOccurrences": sum(len(scans[r]["records"][p]) for p in resources),
            "serviceDescriptorOccurrences": len(scans[r]["serviceOrder"]),
            "providerDeclarations": sum(len(o["declarations"]) for p in services for o in scans[r]["records"][p]),
        }
        archives[r] = scans[r]["archive"]
    return dict(archives=archives, counts=counts, namedTargetPaths=len(targets), targets=targets, summary=summary,
                serviceInventory=dict(names=sorted(services), overlapWithDuplicateResources=sorted(services & resources),
                                      newlyNamedSinceG03=sorted(newly_named),
                                      orderedOccurrences={r: scans[r]["serviceOrder"] for r in ROLES}))


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__)
    for name in ("s5", "g01", "g02", "g03"):
        p.add_argument("--" + name, type=Path, required=True, help="local evidence directory")
        p.add_argument("--expect-" + name + "-sha256", required=True, help="pinned verification.json digest")
    args = p.parse_args(argv)
    out = dict(schema="s5-original-zip-occurrence-inventory-v1", runtimeVerified=False,
               staticInventoryComplete=False, runtimePlanReady=False, G05SignedOff=False,
               occurrenceBasis="one-based central records (including directories) and per-path references; not JVM URLs")
    try:
        g1, original, single, pair, inner, coverage = receipts(args, out)
        paths = {r: g1 / "originals" / (r + ".jar") for r in ROLES}
        before = {r: file_identity(paths[r]) for r in ROLES}
        scans = {r: scan(paths[r], r, original[r]["jarSHA256"], original[r]["bytes"],
                         pair["zipLayout"][r], set(pair["innerClassesForReview"])) for r in ROLES}
        result = reconcile(scans, single, pair, inner, coverage)
        for r in ROLES:
            same(file_identity(paths[r]), before[r], "archive identity", "unchangedFile", role=r)
        out.update(result, status="REVIEW_REQUIRED", staticInventoryComplete=True)
        code = 2
    except Difference as exc:
        out.update(status="FAIL", error=str(exc), firstDifference=exc.detail)
        code = 1
    except (FileNotFoundError, PermissionError) as exc:
        out.update(status="BLOCKED", error=str(exc))
        code = 3
    except (OSError, ValueError, TypeError, KeyError, IndexError, AttributeError, zipfile.BadZipFile) as exc:
        out.update(status="FAIL", error=str(exc), firstDifference={"field": "inputOrArchiveValidation", "actual": str(exc)})
        code = 1
    sys.stdout.write(json.dumps(out, indent=2, sort_keys=True) + "\n")
    return code


if __name__ == "__main__":
    sys.exit(main())
