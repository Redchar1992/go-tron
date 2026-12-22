#!/usr/bin/env python3
"""Compare two independently pinned v37 Java 8 archives. No extraction or JVM."""
import argparse
from collections import Counter, defaultdict
import json
from pathlib import Path
import sys

from inspect_jar import MAIN, MANIFEST, TRACE
from jar_zip import JarArchive, jar_sha256
from preflight_build import trace_hook
from prepare import TARGET


WRITERS = {"org/tron/core/db/BlockTrace.class", "org/tron/core/db/BlockTrace$Change.class"}
CALLERS = TRACE - WRITERS
PROPS = "git.properties"
SERVICES = "META-INF/services/"
# These are not silently accepted. Even line table differences need review.
INNER = {"org/tron/core/db/" + name + ".class" for name in (
    "Manager$1", "Manager$ValidateSignTask", "TransactionTrace$TimeResultType",
)}


def read_jar(path, expected, traced):
    entries = defaultdict(list)
    providers = defaultdict(list)
    protected = {}
    with path.open("rb") as f:
        if jar_sha256(f) != expected:
            raise ValueError(f"SHA-256 mismatch: {path.name}")
        archive = JarArchive(f)
        for item in archive.members:
            name = item.name
            if name.upper() == MANIFEST and name != MANIFEST:
                raise ValueError("ambiguous manifest")
            if name.startswith("META-INF/versions/") and name.split("/", 3)[-1] in TRACE | {MAIN}:
                raise ValueError("versioned protected class: " + name)
            critical = name in TRACE or name in (MAIN, MANIFEST, PROPS)
            service = name.startswith(SERVICES) and not name.endswith("/")
            if critical and name in protected:
                raise ValueError("duplicate protected entry: " + name)
            keep = (4 << 20) if critical else (1 << 20) if service else None
            sha, data = archive.payload(item, retain_up_to=keep)
            if name.endswith("/"):
                continue
            if critical:
                protected[name] = data
            elif service:
                for line in data.decode("utf-8").splitlines():
                    provider = line.partition("#")[0].strip()
                    if provider:
                        providers[name].append(provider)
            entries[name].append(sha)
    expected_names = (TRACE if traced else CALLERS) | {MAIN, MANIFEST, PROPS}
    if protected.keys() != expected_names:
        raise ValueError("missing or unexpected protected entries: " +
                         ", ".join(sorted(expected_names ^ protected.keys())))
    if protected[MANIFEST] != (b"Manifest-Version: 1.0\r\n"
                               b"Main-Class: org.tron.program.FullNode\r\n\r\n"):
        raise ValueError("unexpected FullNode manifest")
    lines = protected[PROPS].splitlines()
    for key, value in (("git.commit.id", TARGET), ("git.dirty", str(traced).lower())):
        prefix = (key + "=").encode()
        if [line for line in lines if line.startswith(prefix)] != [prefix + value.encode()]:
            raise ValueError("wrong archive revision or role: " + key)
    for name in expected_names - {MANIFEST, PROPS}:
        if protected[name][:8] != b"\xca\xfe\xba\xbe\x00\x00\x00\x34":
            raise ValueError("expected Java 8 class (major 52): " + name)
    if traced:
        manager = protected["org/tron/core/db/Manager.class"]
        if TARGET.encode() not in manager or trace_hook().encode() not in manager:
            raise ValueError("missing current trace pins in Manager")
    return entries, providers, archive.layout


def differences(before, after):
    """Keep every occurrence. A permutation is not a content replacement."""
    result = {"added": [], "removed": [], "countChanged": [],
              "contentChanged": [], "orderChanged": []}
    for name in sorted(before.keys() | after.keys()):
        left, right = before.get(name, []), after.get(name, [])
        if left == right:
            continue
        if not left:
            result["added"].append(name)
        elif not right:
            result["removed"].append(name)
        else:
            if len(left) != len(right):
                result["countChanged"].append(name)
            if Counter(left) == Counter(right):
                result["orderChanged"].append(name)
            elif len(left) == len(right) or set(left) != set(right):
                result["contentChanged"].append(name)
    return result


def compare_entries(before, after):
    changes = differences(before, after)
    changed = set().union(*changes.values())
    duplicates = {k for jar in (before, after) for k, v in jar.items() if len(v) > 1}
    services = {k for jar in (before, after) for k in jar if k.startswith(SERVICES)}
    # Only the two new writer classes, six changed callers and generated
    # metadata are expected. No whole-package or nested-class wildcard.
    required = WRITERS | CALLERS | {PROPS}
    missing = WRITERS - set(changes["added"])
    missing |= (CALLERS | {PROPS}) - set(changes["contentChanged"])
    review = INNER & set(changes["contentChanged"])
    unexpected = (changed - required - review) | (duplicates & changed)
    failed = bool(missing or unexpected)
    return {
        "status": "FAIL" if failed else "REVIEW_REQUIRED" if duplicates or review else "STATIC_MATCH",
        "changes": changes,
        "missingExpectedChanges": sorted(missing),
        "unexpectedChanges": sorted(unexpected),
        "innerClassesForReview": sorted(review),
        "duplicateClassPaths": sum(k.endswith(".class") for k in duplicates),
        "duplicateResourcePaths": sum(not k.endswith(".class") for k in duplicates),
        "duplicateDifferences": sorted(duplicates & changed),
        "servicePaths": len(services),
        "serviceDifferences": sorted(services & changed),
        "occurrences": {k: {"control": before.get(k, []), "instrumented": after.get(k, [])}
                        for k in sorted(changed)},
    }


def main():
    p = argparse.ArgumentParser(description=__doc__)
    for role in ("control", "instrumented"):
        p.add_argument("--" + role, type=Path, required=True)
        p.add_argument("--expect-" + role + "-sha256", required=True)
    args = p.parse_args()
    try:
        clean, original, control_layout = read_jar(args.control, args.expect_control_sha256, False)
        patched, updated, traced_layout = read_jar(args.instrumented, args.expect_instrumented_sha256, True)
        report = compare_entries(clean, patched)
        layouts = {"control": control_layout, "instrumented": traced_layout}
        if report["status"] == "STATIC_MATCH" and any(d["reusedLocalOffsets"] for d in layouts.values()):
            report["status"] = "REVIEW_REQUIRED"
        report.update(providerChanges=differences(original, updated),
                      zipLayout=layouts,
                      controlSHA256=args.expect_control_sha256,
                      instrumentedSHA256=args.expect_instrumented_sha256)
    except (OSError, ValueError, RuntimeError) as exc:
        report = {"status": "FAIL", "error": str(exc)}
    report.update(traceRevision=TARGET, runtimeVerified=False)
    print(json.dumps(report, indent=2, sort_keys=True))
    return {"STATIC_MATCH": 0, "FAIL": 1, "REVIEW_REQUIRED": 2}[report["status"]]


if __name__ == "__main__":
    sys.exit(main())
