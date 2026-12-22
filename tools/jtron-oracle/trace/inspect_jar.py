#!/usr/bin/env python3
"""Inspect a local v37 FullNode JAR without extracting it or starting Java code."""
import argparse
from collections import Counter, defaultdict
import hashlib
import json
from pathlib import Path
import subprocess
import sys

from jar_zip import JarArchive, jar_sha256
from prepare import TARGET


PINNED = ("chainbase", "actuator", "framework")
MODULES = PINNED + ("common", "consensus", "crypto", "platform", "protocol")
MAIN = "org/tron/program/FullNode.class"
MANIFEST = "META-INF/MANIFEST.MF"
TRACE = {
    "org/tron/core/" + name + ".class" for name in (
        "db/BlockTrace", "db/BlockTrace$Change", "db/Manager", "db/TransactionTrace",
        "db/BandwidthProcessor", "actuator/VMActuator", "vm/repository/RepositoryImpl",
        "vm/program/Storage",
    )
}


def digest(stream):
    """Hash an ordinary stream (also used for the preflight inputs)."""
    h = hashlib.sha256()
    for chunk in iter(lambda: stream.read(1 << 20), b""):
        h.update(chunk)
    return h.hexdigest()


def compiled(build, expected):
    """Bind the three instrumented modules to the independently checked compilation."""
    classes = defaultdict(list)
    critical = {}
    pinned = {}
    for module in MODULES:
        root = build / module / "build/classes/java/main"
        files = list(root.rglob("*.class"))
        if not files:
            raise ValueError("no compiled classes for " + module)
        for path in files:
            name = path.relative_to(root).as_posix()
            data = path.read_bytes()
            sha = hashlib.sha256(data).hexdigest()
            classes[name].append(sha)
            if module in PINNED:
                pinned[path.relative_to(build).as_posix()] = sha
                if name in TRACE or name == MAIN:
                    critical[name] = data
    # classes.sha256 is ordered by relative path, not by digest.
    manifest = "".join(f"{pinned[path]}  {path}\n" for path in sorted(pinned))
    if hashlib.sha256(manifest.encode()).hexdigest() != expected:
        raise ValueError("compiled classes differ from the reviewed classes.sha256")
    for name in TRACE | {MAIN}:
        if name not in critical or len(classes[name]) != 1:
            raise ValueError("missing or ambiguous compiled class: " + name)
    return classes, critical


def inspect(jar, classes, critical):
    # Never look up an entry by name: a ZIP can contain multiple different
    # definitions of a class, and name lookup would silently select just one.
    entries = defaultdict(list)
    metadata = {}
    archive = JarArchive(jar)
    for item in archive.members:
        name = item.name
        if name.upper() == MANIFEST and name != MANIFEST:
            raise ValueError("ambiguous manifest: " + name)
        if name.startswith("META-INF/versions/") and name.split("/", 3)[-1] in classes:
            raise ValueError("versioned project class: " + name)
        protected = name in critical or name in (MANIFEST, "git.properties")
        if protected and entries[name]:
            raise ValueError("duplicate protected entry: " + name)
        sha, data = archive.payload(item, retain_up_to=4 << 20 if protected else None)
        if name.endswith("/"):
            continue
        if name in critical:
            if data != critical[name]:
                raise ValueError("wrong class bytes: " + name)
        elif protected:
            metadata[name] = data
        entries[name].append(sha)
    # Require the upstream task's exact two-header manifest. No alternate
    # classpath, duplicate Main-Class, launcher agent or multi-release switch.
    if metadata.get(MANIFEST) != (b"Manifest-Version: 1.0\r\n"
                                  b"Main-Class: org.tron.program.FullNode\r\n\r\n"):
        raise ValueError("unexpected FullNode manifest")
    props = metadata.get("git.properties", b"").splitlines()
    for key, value in (("git.commit.id", TARGET), ("git.dirty", "true")):
        prefix = (key + "=").encode()
        if [p for p in props if p.startswith(prefix)] != [prefix + value.encode()]:
            raise ValueError("unexpected build metadata: " + key)
    for name, hashes in classes.items():
        if Counter(entries[name]) != Counter(hashes):
            raise ValueError("missing, extra or changed project class: " + name)
    duplicates = {k: v for k, v in entries.items() if len(v) > 1 and k.endswith(".class")}
    resources = sorted(k for k, v in entries.items() if len(v) > 1 and not k.endswith(".class"))
    review = duplicates or resources or archive.layout["reusedLocalOffsets"]
    return {
        "status": "REVIEW_REQUIRED" if review else "PACKAGED_LOCAL",
        "mainClass": "org.tron.program.FullNode",
        "traceRevision": TARGET,
        "matchedProjectClasses": sum(map(len, classes.values())),
        "projectClassPaths": len(classes),
        "traceClassSHA256": {name: entries[name][0] for name in sorted(TRACE)},
        "classEntries": sum(len(v) for k, v in entries.items() if k.endswith(".class")),
        "duplicateClassPaths": len(duplicates),
        "differentClassPaths": sum(len(set(v)) > 1 for v in duplicates.values()),
        "duplicateResources": resources,
        "duplicateClasses": duplicates,
        "zipLayout": archive.layout,
    }


def main():
    p = argparse.ArgumentParser(description=__doc__,
                                epilog="Exit 0: matched; 1: invalid; 2: duplicates need review.")
    p.add_argument("--build", type=Path, required=True)
    p.add_argument("--jar", type=Path, required=True)
    p.add_argument("--expect-jar-sha256", help="independently fixed JAR digest (required for S5)")
    p.add_argument("--expect-classes-sha256", required=True,
                   help="reviewed digest of classes.sha256 from before packaging")
    args = p.parse_args()
    try:
        classes, critical = compiled(args.build, args.expect_classes_sha256)
        with args.jar.open("rb") as jar:
            sha = jar_sha256(jar)
            if args.expect_jar_sha256 is not None and sha != args.expect_jar_sha256:
                raise ValueError("SHA-256 mismatch: " + args.jar.name)
            report = inspect(jar, classes, critical)
        # The launcher bytes above matched this exact build output.
        launcher = args.build / "framework/build/classes/java/main" / MAIN
        code = subprocess.check_output([
            "javap", "-J-Xmx128m", "-J-XX:ActiveProcessorCount=2", "-J-Duser.language=en",
            "-public", "-s", str(launcher),
        ], text=True, timeout=12)
        if ("public class org.tron.program.FullNode {" not in code
                or "public static void main(java.lang.String[]);\n    descriptor: ([Ljava/lang/String;)V" not in code):
            raise ValueError("missing FullNode.main(String[])")
        report.update(jarSHA256=sha, classManifestSHA256=args.expect_classes_sha256, runtimeVerified=False)
        print(json.dumps(report, indent=2, sort_keys=True))
        return 2 if report["status"] == "REVIEW_REQUIRED" else 0
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as exc:
        print(json.dumps({"status": "FAIL", "error": str(exc), "runtimeVerified": False}, sort_keys=True))
        return 1


if __name__ == "__main__":
    sys.exit(main())
