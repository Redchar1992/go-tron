#!/usr/bin/env python3
"""Review only the three pinned v37 inner classes. Do not load classes or extract a JAR."""
import argparse
from dataclasses import dataclass
import difflib
import hashlib
import json
from pathlib import Path
import re
import stat
import subprocess
import zipfile
import zlib

from jar_zip import jar_sha256
from prepare import TARGET


MEMBERS = tuple("org/tron/core/db/" + name + ".class" for name in (
    "Manager$1", "Manager$ValidateSignTask", "TransactionTrace$TimeResultType",
))
ROLES = ("control", "instrumented")
MAX_CLASS = 16 << 10
MAX_TEXT = 512 << 10
TOOL_TIMEOUT = 12
TOOL_OPTIONS = (
    "-J-Xmx128m", "-J-XX:ActiveProcessorCount=1", "-J-XX:-UsePerfData",
    "-J-Duser.language=en", "-J-Duser.country=US", "-J-Duser.timezone=UTC",
    "-J-Dfile.encoding=UTF-8",
)


def require(ok, message):
    if not ok:
        raise ValueError(message)


def sha(data):
    return hashlib.sha256(data).hexdigest()


class Cursor:
    def __init__(self, data, lo=0, hi=None):
        self.data, self.pos = data, lo
        self.end = len(data) if hi is None else hi

    def span(self, size):
        lo = self.pos
        self.pos += size
        require(self.pos <= self.end, "truncated class structure")
        return lo

    def n(self, size):
        lo = self.span(size)
        return int.from_bytes(self.data[lo:self.pos], "big")

    def sub(self, size):
        lo = self.span(size)
        return Cursor(self.data, lo, self.pos)

    def done(self):
        require(self.pos == self.end, "unexpected bytes in class structure")


@dataclass(frozen=True)
class Line:
    offset: int
    startPc: int
    number: int


@dataclass(frozen=True)
class Table:
    methodOrdinal: int
    method: str
    descriptor: str
    lines: tuple


@dataclass(frozen=True)
class ClassInfo:
    internal_name: str
    this_class: int
    code_count: int
    tables: tuple


def class_info(data, expected_name):
    """Locate only u2 line_number slots within method Code/LineNumberTable.

    Everything else, including opaque attribute bodies, is retained for the
    byte-level comparison. This is not a JVM verifier or a class rewriter.
    """
    require(0 < len(data) <= MAX_CLASS, "missing or oversized class")
    r = Cursor(data)
    require(r.n(4) == 0xcafebabe and r.n(2) == 0 and r.n(2) == 52,
            "expected a Java 8 ClassFile (52.0)")
    count = r.n(2)
    require(count > 1 and count <= len(data), "invalid constant-pool size")
    cp = [None] * count
    widths = {3: 4, 4: 4, 5: 8, 6: 8, 7: 2, 8: 2, 9: 4, 10: 4, 11: 4,
              12: 4, 15: 3, 16: 2, 18: 4}
    i = 1
    while i < count:
        tag = r.n(1)
        if tag == 1:
            size = r.n(2)
        else:
            require(tag in widths, "unsupported Java 8 constant-pool tag")
            size = widths[tag]
        lo = r.span(size)
        cp[i] = (tag, data[lo:r.pos])
        i += 2 if tag in (5, 6) else 1
    require(i == count, "invalid double-slot constant")

    def constant(index, tag):
        require(0 < index < count and cp[index] is not None and cp[index][0] == tag,
                "invalid class constant-pool reference")
        return cp[index][1]

    def attributes(cursor):
        for _ in range(cursor.n(2)):
            name = constant(cursor.n(2), 1)
            yield name, cursor.sub(cursor.n(4))

    r.span(2)  # access_flags (compared as bytes)
    this_class = r.n(2)
    name_bytes = constant(int.from_bytes(constant(this_class, 7), "big"), 1)
    require(name_bytes == expected_name.encode("ascii"), "class internal name does not match JAR path")
    super_class = r.n(2)
    if super_class:
        constant(super_class, 7)
    for _ in range(r.n(2)):
        constant(r.n(2), 7)
    for _ in range(r.n(2)):
        r.span(2)
        constant(r.n(2), 1)
        constant(r.n(2), 1)
        for _ in attributes(r):
            pass
    tables, code_count = [], 0
    for method_idx in range(r.n(2)):
        r.span(2)
        method = constant(r.n(2), 1).decode("ascii")
        descriptor = constant(r.n(2), 1).decode("ascii")
        seen_code = False
        for attr, code in attributes(r):
            if attr != b"Code":
                continue
            require(not seen_code, "duplicate method Code attribute")
            seen_code = True
            code_count += 1
            code.span(4)  # max_stack, max_locals
            length = code.n(4)
            require(0 < length < 65536, "invalid bytecode size")
            code.span(length)
            for _ in range(code.n(2)):
                start, end, handler, catch = (code.n(2) for _ in range(4))
                require(start < end <= length and handler < length, "invalid exception-table bounds")
                if catch:
                    constant(catch, 7)
            seen_table = False
            for nested, table in attributes(code):
                if nested != b"LineNumberTable":
                    continue
                require(not seen_table, "ambiguous multiple LineNumberTable attributes")
                seen_table = True
                entries = []
                for _ in range(table.n(2)):
                    pc = table.n(2)
                    require(pc < length, "line-table start_pc outside bytecode")
                    offset = table.pos
                    entries.append(Line(offset, pc, table.n(2)))
                table.done()
                tables.append(Table(method_idx, method, descriptor, tuple(entries)))
            code.done()
    for _ in attributes(r):
        pass
    r.done()
    return ClassInfo(expected_name, this_class, code_count, tuple(tables))


def raw_byte_diff(left, right):
    if len(left) != len(right):
        first = next((i for i, pair in enumerate(zip(left, right)) if pair[0] != pair[1]),
                     min(len(left), len(right)))
        return [{"offset": first, "controlHex": left[first:].hex(), "instrumentedHex": right[first:].hex()}]
    result, i = [], 0
    while i < len(left):
        if left[i] == right[i]:
            i += 1
            continue
        start = i
        while i < len(left) and left[i] != right[i]:
            i += 1
        result.append({"offset": start, "controlHex": left[start:i].hex(), "instrumentedHex": right[start:i].hex()})
    return result


def line_only(left, right, linfo, rinfo):
    """Prove that replacing only paired line_number fields yields the exact right bytes."""
    def identity(table):
        return (table.methodOrdinal, table.method, table.descriptor,
                tuple((line.offset, line.startPc) for line in table.lines))
    if len(left) != len(right) or [identity(t) for t in linfo.tables] != [identity(t) for t in rinfo.tables]:
        return False, []
    edited, changes = bytearray(left), []
    for a, b in zip(linfo.tables, rinfo.tables):
        for before, after in zip(a.lines, b.lines):
            if before.number != after.number:
                off = before.offset
                edited[off:off + 2] = right[off:off + 2]
                changes.append(dict(offset=off, methodOrdinal=a.methodOrdinal, method=a.method,
                                    descriptor=a.descriptor, startPc=before.startPc,
                                    control=before.number, instrumented=after.number))
    return (True, changes) if edited == right else (False, [])


def output_view(raw, uri, pin, size, info, mask):
    """Strip only the verified tool envelope and mask independently proved line slots."""
    lines = raw.split("\n")
    require(len(lines) >= 10 and not lines[-1] and "\r" not in raw, "empty or incomplete javap output")
    require(lines[0] == "Classfile " + uri, "javap output resolves a different class URL")
    date = re.fullmatch(r"  Last modified [^;]+; size ([0-9]+) bytes", lines[1])
    require(date and int(date[1]) == size and lines[2] == "  SHA-256 checksum " + pin,
            "javap output class SHA-256 or size mismatch")
    this = re.compile(r"  this_class: #" + str(info.this_class) + r" +// " + re.escape(info.internal_name))
    require(sum(this.fullmatch(s) is not None for s in lines) == 1, "javap output internal name mismatch")
    require("  major version: 52" in lines and "  minor version: 0" in lines
            and "Constant pool:" in lines and "}" in lines and lines.count("    Code:") == info.code_count
            and not re.search(r"(?m)^\s*Error:", raw), "incomplete or invalid javap class body")
    # Consume the displayed tables in class-file method/attribute order and
    # check every PC and value before changing a single character in a row.
    group, row = 0, 3
    while row < len(lines):
        if lines[row] == "      LineNumberTable:":
            require(group < len(info.tables), "unexpected javap line table")
            for number in info.tables[group].lines:
                row += 1
                require(row < len(lines) and lines[row] == f"        line {number.number}: {number.startPc}",
                        "javap line table does not match ClassFile")
                if number.offset in mask:
                    lines[row] = f"        line <source-line>: {number.startPc}"
            group += 1
        else:
            require(not re.fullmatch(r"\s+line [0-9]+: [0-9]+", lines[row]),
                    "javap emitted a line row outside the verified table")
        row += 1
    require(group == len(info.tables), "javap omitted a line table")
    return "\n".join([f"Classfile {info.internal_name}.class", f"  size {size} bytes", *lines[3:]])


def diff(a, b):
    return "".join(difflib.unified_diff(a.splitlines(keepends=True), b.splitlines(keepends=True),
                                       "control", "instrumented"))


def read_json(path, pin):
    def unique(items):
        result = {}
        for k, v in items:
            require(k not in result, "ambiguous duplicate JSON field: " + k)
            result[k] = v
        return result

    with path.open("rb") as src:
        data = src.read((1 << 20) + 1)
    require(0 < len(data) <= 1 << 20 and sha(data) == pin, f"report SHA-256 mismatch or size invalid: {path.name}")
    value = json.loads(data, object_pairs_hook=unique)
    require(isinstance(value, dict), f"expected a JSON object: {path.name}")
    return value


def g01_inputs(root, pin, report):
    summary = read_json(root / "verification.json", pin)
    require(summary["task"] == "G01" and summary["result"] == "PASS"
            and summary["archiveState"] == "REVIEW_REQUIRED" and summary["runtimeVerified"] is False,
            "not a completed G01 static-review receipt")
    report["g01"] = {"verificationSHA256": pin, "archiveState": summary["archiveState"]}
    receipts = {}
    for step in ("inspection", "comparison"):
        prior = summary["receipts"][step]
        require(prior["report"] == step + ".json" and prior["exitCode"] == 2, f"invalid G01 {step} gate")
        current = read_json(root / (step + ".json"), prior["reportSHA256"])
        require(current["status"] == "REVIEW_REQUIRED" and current["runtimeVerified"] is False,
                f"invalid G01 {step} result")
        report["g01"][step + "SHA256"] = prior["reportSHA256"]
        receipts[step] = current
    pair, single = receipts["comparison"], receipts["inspection"]
    require(sorted(pair["innerClassesForReview"]) == sorted(MEMBERS)
            and set(MEMBERS) <= set(pair["changes"]["contentChanged"])
            and pair["traceRevision"] == single["traceRevision"] == TARGET,
            "G01 class review scope or source revision differs")
    for field in ("unexpectedChanges", "missingExpectedChanges", "duplicateDifferences", "serviceDifferences"):
        require(pair[field] == [], "unresolved G01 mismatch: " + field)
    pins = {role: summary["layouts"][role]["jarSHA256"] for role in ROLES}
    require(all(pins[r] == pair[r + "SHA256"] for r in ROLES)
            and single["jarSHA256"] == pins["instrumented"] and len(set(pins.values())) == 2,
            "G01 JAR pins conflict")
    for name in MEMBERS:
        occurrences = pair["occurrences"][name]
        require(all(isinstance(occurrences[r], list) and len(occurrences[r]) == 1
                    and re.fullmatch(r"[0-9a-f]{64}", occurrences[r][0]) for r in ROLES)
                and occurrences["control"] != occurrences["instrumented"],
                "invalid G01 occurrence pins: " + name)
    report["pendingRuntime"] = {
        "differentClassPaths": single["differentClassPaths"],
        "duplicateResourcePaths": pair["duplicateResourcePaths"],
        "servicePaths": pair["servicePaths"],
    }
    return summary["layouts"], pair["occurrences"]


def from_jar(path, layout, occurrence_pins, role, receipt):
    require(not path.is_symlink() and not path.parent.is_symlink(), "unexpected JAR or directory symlink")
    st = path.stat()
    require(stat.S_ISREG(st.st_mode) and st.st_size == layout["archiveBytes"], "JAR file type or size differs: " + role)
    result = {}
    with path.open("rb") as stream:
        pin = jar_sha256(stream)
        require(pin == layout["jarSHA256"], "JAR SHA-256 mismatch: " + role)
        receipt[role] = {"sha256": pin, "bytes": st.st_size}
        with zipfile.ZipFile(stream) as archive:
            found = {name: [] for name in MEMBERS}
            for item in archive.infolist():
                if item.filename in found:
                    found[item.filename].append(item)
                elif item.orig_filename in found or (
                    item.filename.startswith("META-INF/versions/") and item.filename.split("/", 3)[-1] in found
                ):
                    raise ValueError("ambiguous JAR member: " + item.orig_filename)
            for name, items in found.items():
                require(len(items) == 1, f"{role}: expected one occurrence of {name}, found {len(items)}")
                item = items[0]
                require(item.orig_filename == name and 0 < item.file_size <= MAX_CLASS,
                        "unexpected JAR member path or size: " + name)
                with archive.open(item) as source:
                    data = source.read(MAX_CLASS + 1)
                digest = sha(data)
                require(len(data) == item.file_size and [digest] == occurrence_pins[name][role],
                        f"{role}: member size or SHA-256 differs from G01: {name}")
                info = class_info(data, name.removesuffix(".class"))
                result[name] = (data, info, dict(internalName=info.internal_name, sha256=digest,
                                                bytes=len(data), occurrences=1, localOffset=item.header_offset,
                                                classVersion="52.0"))
    return result


def file_identity(path):
    st = path.lstat()
    return st.st_dev, st.st_ino, st.st_size, st.st_mtime_ns, st.st_ctime_ns


def run_tool(exe, argv, receipt):
    """Use the trusted local javap executable and capture raw output even on failure."""
    receipt["options"] = list(argv)
    try:
        proc = subprocess.run([str(exe), *TOOL_OPTIONS, *argv], timeout=TOOL_TIMEOUT,
                              input=b"", stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              env={"PATH": "/usr/bin:/bin", "LC_ALL": "C", "LANG": "C", "TZ": "UTC"})
    except subprocess.TimeoutExpired as exc:
        receipt.update(exitCode=None, timedOut=True,
                       stdout=(exc.stdout or b"")[:MAX_TEXT].decode("utf-8", errors="replace"),
                       stderr=(exc.stderr or b"")[:MAX_TEXT].decode("utf-8", errors="replace"))
        raise ValueError("javap timed out") from exc
    receipt.update(exitCode=proc.returncode, stdoutSHA256=sha(proc.stdout), stderrSHA256=sha(proc.stderr),
                   stdout=proc.stdout[:MAX_TEXT].decode("utf-8", errors="replace"),
                   stderr=proc.stderr[:MAX_TEXT].decode("utf-8", errors="replace"))
    require(proc.returncode == 0, f"javap failed with exit {proc.returncode}")
    require(0 < len(proc.stdout) <= MAX_TEXT and not proc.stderr and proc.stdout.strip(),
            "empty, oversized or diagnostic javap output")
    return proc.stdout.decode("utf-8")


def review(args, report):
    root = args.g01.resolve(strict=True)
    layouts, pins = g01_inputs(root, args.expect_g01_sha256, report)
    paths = {r: root / "originals" / (r + ".jar") for r in ROLES}
    before = {r: file_identity(paths[r]) for r in ROLES}
    report["jars"] = {}
    members = {r: from_jar(paths[r], layouts[r], pins, r, report["jars"]) for r in ROLES}
    exe = args.javap.resolve(strict=True)
    require(exe.name == "javap" and exe.is_file() and exe.stat().st_size <= 4 << 20, "expected a local javap executable")
    tool_pin = sha(exe.read_bytes())
    require(tool_pin == args.expect_javap_sha256, "javap executable SHA-256 mismatch")
    report["javap"] = {"executableSHA256": tool_pin, "vmOptions": TOOL_OPTIONS, "versionCheck": {}}
    version = run_tool(exe, ["-version"], report["javap"]["versionCheck"]).strip()
    require(version == args.expect_javap_version, "javap version mismatch")
    report["javap"]["version"] = version

    for name in MEMBERS:
        left, linfo, lreceipt = members["control"][name]
        right, rinfo, rreceipt = members["instrumented"][name]
        explained, changes = line_only(left, right, linfo, rinfo)
        mask = {row["offset"] for row in changes}
        row = {"path": name, "status": "INCOMPLETE", "roles": {"control": lreceipt, "instrumented": rreceipt},
               "rawByteDiff": raw_byte_diff(left, right), "lineNumberChanges": changes,
               "byteDifferenceFullyExplained": explained}
        report["classes"].append(row)
        views, raw = {}, {}
        for role in ROLES:
            uri = "jar:" + paths[role].as_uri() + "!/" + name
            data, info, side = members[role][name]
            normalized_class = bytearray(data)
            for offset in mask:
                normalized_class[offset:offset + 2] = b"\0\0"
            side["normalizedClassSHA256"] = sha(normalized_class)
            side["disassembly"] = {}
            raw[role] = run_tool(exe, ["-v", "-p", "-c", "-s", uri], side["disassembly"])
            views[role] = output_view(raw[role], uri, side["sha256"], len(data), info, mask)
            side["normalizedDisassemblySHA256"] = sha(views[role].encode("utf-8"))
        row["rawDisassemblyDiff"] = diff(raw["control"], raw["instrumented"])
        row["normalizedDisassemblyDiff"] = diff(views["control"], views["instrumented"])
        row["status"] = "LINE_NUMBERS_ONLY" if explained and not row["normalizedDisassemblyDiff"] else "REVIEW_REQUIRED"
    require(all(file_identity(paths[r]) == before[r] for r in ROLES), "JAR changed during static review")
    report["inputJarsUnchanged"] = True
    return 0 if all(row["status"] == "LINE_NUMBERS_ONLY" for row in report["classes"]) else 2


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--g01", type=Path, required=True, help="local G01 receipt directory with originals/")
    parser.add_argument("--expect-g01-sha256", required=True, help="independently pinned G01 verification.json SHA-256")
    parser.add_argument("--javap", type=Path, required=True)
    parser.add_argument("--expect-javap-version", required=True)
    parser.add_argument("--expect-javap-sha256", required=True)
    args = parser.parse_args(argv)
    report = {
        "review": "v37 three generated inner classes, S5 static only",
        "runtimeVerified": False,
        "classes": [],
        "normalization": {
            "toolEnvelope": "verified Classfile URL, Last modified date and SHA-256 checksum; keep member path and byte size",
            "classBytes": "match the entire class after replacing only u2 line_number values under method Code/LineNumberTable",
            "text": "mask just the proved source-line values in validated table rows; never mask start_pc or any other body text",
        },
    }
    try:
        rc = review(args, report)
        report["status"] = "STATIC_LINE_MATCH" if rc == 0 else "REVIEW_REQUIRED"
    except (FileNotFoundError, PermissionError) as exc:
        rc = 3
        report.update(status="BLOCKED", error=str(exc))
    except (OSError, ValueError, TypeError, KeyError, IndexError, RuntimeError,
            EOFError, zipfile.BadZipFile, zlib.error) as exc:
        rc = 1
        report.update(status="FAIL", error=str(exc))
    print(json.dumps(report, indent=2, sort_keys=True))
    return rc


if __name__ == "__main__":
    raise SystemExit(main())
