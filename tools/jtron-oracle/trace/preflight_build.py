#!/usr/bin/env python3
"""Read-only, offline prerequisite checks for the Linux v37 build, not capture."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys

from inspect_jar import digest
from prepare import TARGET


TREE = "33c0c7da6ce7ed93d6a67659c23bc7b6e024b9d8"
PATCH = "df2aeccb05c6fd77d47b97495563d4233171b435f2c0b22486207c80539deb22"
GRADLE = "bed1da33cca0f557ab13691c77f38bb67388119e4794d113e051039b80af9bb1"
GIB = 1 << 30
# Local policy for two sequential, single-worker builds. Not a node budget.
MINIMUM = {"cpus": 2, "availableMemory": 4 * GIB, "freeDisk": 8 * GIB}


def file_hash(path):
    if not path.is_file():
        raise FileNotFoundError(path)
    with path.open("rb") as f:
        return digest(f)


def trace_hook():
    here = Path(__file__).resolve().parent
    return hashlib.sha256((here / "prepare.py").read_bytes() + b"\0" +
                          (here / "BlockTrace.java").read_bytes()).hexdigest()


def check_source(source, overlay):
    # Do not inherit repository overrides, credentials or lazy fetching.
    env = dict(PATH=os.environ["PATH"], GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
               GIT_NO_REPLACE_OBJECTS="1", GIT_NO_LAZY_FETCH="1", GIT_TERMINAL_PROMPT="0")

    def git(*args):
        return subprocess.run(["git", "--no-optional-locks", "-c", "core.fsmonitor=false",
                               "-C", source, *args], check=True, env=env, timeout=30,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE).stdout.strip()

    if not source.exists():
        raise FileNotFoundError(source)
    if not (source / ".git").is_dir():
        raise ValueError("need a standalone reference checkout")
    if git("rev-parse", "HEAD", "HEAD^{tree}").decode().splitlines() != [TARGET, TREE]:
        raise ValueError("wrong v37 commit or source tree")
    if git("status", "--porcelain", "-uall", "--ignored=matching"):
        raise ValueError("reference must be clean, including ignored build outputs")
    patch = overlay / "trace.patch"
    if file_hash(patch) != PATCH:
        raise ValueError("unreviewed trace.patch")
    hook = trace_hook()
    pins = {"traceRevision": TARGET, "traceHookSHA256": hook}
    if ((overlay / "pins.json").read_bytes() != (json.dumps(pins, indent=2) + "\n").encode()
            or hook.encode() not in patch.read_bytes()):
        raise ValueError("trace pins do not match the reviewed patch and local writer")
    for flags in ([], ["--cached"]):
        git("apply", "--check", "--whitespace=error", *flags, patch)
    return {**pins, "tree": TREE, "patchSHA256": PATCH}


def jdk_info(home):
    # Read metadata and ELF headers. Never execute an operator-supplied binary.
    release = (home / "release").read_text()
    props = dict(re.findall(r'^(\w+)="([^"]*)"$', release, re.MULTILINE))
    hashes = {}
    elf64 = True
    for name in ("java", "javac", "javap", "jar"):
        path = home / "bin" / name
        if not os.access(path, os.X_OK) or not path.resolve().is_relative_to(home):
            raise ValueError(f"missing or external JDK executable: {name}")
        hashes[name] = file_hash(path)
        with path.open("rb") as f:
            header = f.read(20)
        elf64 &= header[:6] == b"\x7fELF\x02\x01" and header[18:20] == b"\x3e\x00"
    return {"version": props.get("JAVA_VERSION"), "os": props.get("OS_NAME"),
            "arch": props.get("OS_ARCH"), "elfX86_64": elf64, "sha256": hashes}


def memory_available(proc=Path("/proc"), base=Path("/sys/fs/cgroup")):
    # Use the tightest visible memory budget, including parent groups.
    match = re.search(r"^MemAvailable:\s+(\d+) kB$", (proc / "meminfo").read_text(), re.M)
    if not match:
        raise ValueError("unknown MemAvailable")
    free = int(match[1]) * 1024
    for line in (proc / "self/cgroup").read_text().splitlines():
        number, controllers, group = line.split(":", 2)
        if number == "0" and not controllers:
            mount, maximum, usage = base, "memory.max", "memory.current"
        elif "memory" in controllers.split(","):
            mount = base / "memory"
            maximum, usage = "memory.limit_in_bytes", "memory.usage_in_bytes"
        else:
            continue
        path = (mount / group.lstrip("/")).resolve()
        if not path.is_relative_to(mount) or not path.is_dir():
            raise ValueError("cannot resolve cgroup budget")
        while path.is_relative_to(mount):
            limit = path / maximum
            if limit.exists():
                value = limit.read_text().strip()
                if value != "max":
                    free = min(free, int(value) - int((path / usage).read_text()))
            path = path.parent
    return max(0, free)


def check_work(work, inputs):
    if not work.is_absolute() or work.resolve() != work:
        raise ValueError("work must be an absolute, physical directory")
    if any(work.is_relative_to(p) or p.is_relative_to(work) for p in inputs):
        raise ValueError("work must not overlap any input")
    st = work.stat()
    if (not work.is_dir() or st.st_uid != os.geteuid() or st.st_mode & 0o777 != 0o700
            or not os.access(work, os.W_OK | os.X_OK) or any(work.iterdir())):
        raise ValueError("need a new empty, owned, writable mode-0700 directory")
    return shutil.disk_usage(work).free


def host_info():
    return {"os": platform.system(), "arch": platform.machine(), "uid": os.geteuid()}


def preflight(args):
    host = host_info()
    report = {"host": host, "minimum": MINIMUM, "buildStarted": False}
    blocked, errors = [], []
    if (host["os"], host["arch"]) != ("Linux", "x86_64") or host["uid"] == 0:
        blocked.append("need a non-root Linux x86_64 build host")
    inputs = [p.resolve() for p in (args.source, args.overlay, args.jdk_home, args.gradle_zip)]
    source, overlay, home, dist = inputs
    try:
        resources = report["resources"] = {
            "freeDisk": check_work(args.work, inputs),
            "cpus": len(os.sched_getaffinity(0)) if hasattr(os, "sched_getaffinity") else os.cpu_count(),
            "availableMemory": memory_available() if host["os"] == "Linux" else None,
        }
        for key, limit in MINIMUM.items():
            if (resources[key] or 0) < limit:
                blocked.append("insufficient or unknown " + key)
    except (OSError, ValueError) as exc:
        blocked.append(f"workspace or budget: {exc}")
    try:
        jdk = report["jdk"] = jdk_info(home)
        if not args.expect_java_sha256:
            blocked.append("need independently reviewed java SHA-256")
        elif jdk["sha256"]["java"] != args.expect_java_sha256:
            errors.append("java SHA-256 mismatch")
        if (not re.fullmatch(r"1\.8\.0(?:_\d+)?", jdk["version"] or "")
                or jdk["os"] != "Linux" or jdk["arch"] not in ("amd64", "x86_64")
                or not jdk["elfX86_64"]):
            blocked.append("need Linux x86_64 JDK 8")
    except (OSError, ValueError) as exc:
        blocked.append(f"JDK: {exc}")
    try:
        report["gradleZipSHA256"] = file_hash(dist)
        if report["gradleZipSHA256"] != GRADLE:
            errors.append("expected the reviewed Gradle 7.6.4 binary ZIP")
    except OSError as exc:
        blocked.append(f"Gradle: {exc}")
    try:
        report["source"] = check_source(source, overlay)
    except OSError as exc:
        blocked.append(f"source inputs: {exc}")
    except (ValueError, subprocess.SubprocessError) as exc:
        errors.append(f"source verification: {exc}")
    status = "FAIL" if errors else "BLOCKED" if blocked else "READY_TO_BUILD"
    return dict(report, status=status, errors=errors, blocked=blocked)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    for flag in ("source", "overlay", "jdk-home", "gradle-zip", "work"):
        p.add_argument("--" + flag, type=Path, required=True)
    p.add_argument("--expect-java-sha256", help="independently pinned JDK bin/java digest")
    report = preflight(p.parse_args())
    print(json.dumps(report, indent=2, sort_keys=True))
    return {"READY_TO_BUILD": 0, "FAIL": 1, "BLOCKED": 2}[report["status"]]


if __name__ == "__main__":
    sys.exit(main())
