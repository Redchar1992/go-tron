"""Offline byte fixtures. The CLI tests stub the static tool; no JVM or class is run."""
from contextlib import redirect_stdout
import io
import json
from pathlib import Path
import struct
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
import warnings
import zipfile

import review_inner_classes as review


def u2(*words):
    return struct.pack(">" + "H" * len(words), *words)


def u4(word):
    return struct.pack(">I", word)


def utf(s):
    b = s.encode("ascii")
    return b"\x01" + u2(len(b)) + b


def attr(name, data):
    return u2(name) + u4(len(data)) + data


def class_bytes(path, *, line=17, pc=0, code=b"\x04\xac", literal=6, opaque=b"A",
                handlers=(), flags=9, table_count=1):
    pool = [
        utf(path.removesuffix(".class")), b"\x07" + u2(1),
        utf("java/lang/Object"), b"\x07" + u2(3), utf("m"), utf("()I"),
        utf("Code"), utf("LineNumberTable"), utf("FixtureOpaque"), b"\x03" + u4(literal),
    ]
    table = attr(8, u2(1, pc, line))
    body = (u2(1, 0) + u4(len(code)) + code + u2(len(handlers))
            + b"".join(u2(*entry) for entry in handlers)
            + u2(table_count) + table * table_count)
    return (b"\xca\xfe\xba\xbe" + u2(0, 52, len(pool) + 1) + b"".join(pool)
            + u2(0x21, 2, 4, 0, 0, 1) + u2(flags, 5, 6, 1) + attr(7, body)
            + u2(1) + attr(9, opaque))


class BinaryReviewTests(unittest.TestCase):
    name = review.MEMBERS[0]

    def check(self, a, b):
        return review.line_only(a, b, *[review.class_info(x, self.name[:-6]) for x in (a, b)])

    def test_exactly_line_number_not_start_pc_or_count(self):
        a, b = class_bytes(self.name), class_bytes(self.name, line=273)
        ok, changes = self.check(a, b)
        self.assertTrue(ok)
        self.assertEqual(len(changes), 1)
        self.assertEqual((changes[0]["control"], changes[0]["instrumented"], changes[0]["startPc"]), (17, 273, 0))
        off = changes[0]["offset"]
        self.assertEqual(a[:off] + b[off:off + 2] + a[off + 2:], b)
        self.assertEqual(self.check(a, class_bytes(self.name, pc=1, line=273)), (False, []))

    def test_instruction_branch_constant_and_flags_are_material(self):
        a = class_bytes(self.name)
        variants = (
            class_bytes(self.name, line=273, code=b"\x05\xac"),
            class_bytes(self.name, code=b"\x03\x99\x00\x05\x04\xac\x05\xac"),
            class_bytes(self.name, line=273, literal=7),
            class_bytes(self.name, line=273, flags=0x000a),
        )
        for b in variants:
            with self.subTest(size=len(b)):
                self.assertEqual(self.check(a, b), (False, []))
                self.assertTrue(review.raw_byte_diff(a, b))

    def test_opaque_attributes_and_exception_tables_are_material(self):
        a = class_bytes(self.name)
        b = class_bytes(self.name, line=273, opaque=b"B")
        self.assertEqual(self.check(a, b), (False, []))
        code = b"\x04\xac\x57\x05\xac"
        a = class_bytes(self.name, code=code, handlers=((0, 1, 2, 0),))
        b = class_bytes(self.name, code=code, handlers=((0, 2, 2, 0),))
        self.assertEqual(self.check(a, b), (False, []))

    def test_class_name_and_malformed_line_tables_fail_closed(self):
        for image, reason in (
            (class_bytes("Other.class"), "internal name"),
            (class_bytes(self.name, pc=2), "start_pc"),
            (class_bytes(self.name, table_count=2), "multiple LineNumberTable"),
            (class_bytes(self.name)[:-1], "truncated"),
        ):
            with self.subTest(reason=reason), self.assertRaisesRegex(ValueError, reason):
                review.class_info(image, self.name[:-6])


class ReceiptTests(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.exe = self.root / "javap"
        self.exe.write_bytes(b"tool pin fixture, never executed")
        self.originals = self.root / "originals"
        self.originals.mkdir()
        self.payloads = {
            role: {name: class_bytes(name, line=17 + i + (0 if role == "control" else 256))
                   for i, name in enumerate(review.MEMBERS)}
            for role in review.ROLES
        }

    def save(self, name, data):
        raw = json.dumps(data).encode()
        (self.root / (name + ".json")).write_bytes(raw)
        return review.sha(raw)

    def stage(self, *, omit=None, duplicate=None, occurrence_pin_wrong=False):
        layouts = {}
        for role, members in self.payloads.items():
            p = self.originals / (role + ".jar")
            with zipfile.ZipFile(p, "w") as z, warnings.catch_warnings():
                warnings.filterwarnings("ignore", "Duplicate name:", UserWarning)
                for name, data in members.items():
                    if (role, name) != omit:
                        z.writestr(name, data)
                    if (role, name) == duplicate:
                        z.writestr(name, data)
            layouts[role] = dict(archiveBytes=p.stat().st_size, jarSHA256=review.sha(p.read_bytes()))

        occurrences = {
            path: {r: [review.sha(self.payloads[r][path])] for r in review.ROLES}
            for path in review.MEMBERS
        }
        if occurrence_pin_wrong:
            occurrences[review.MEMBERS[0]]["control"] = ["0" * 64]
        both = dict(status="REVIEW_REQUIRED", runtimeVerified=False, traceRevision=review.TARGET)
        single = dict(both, jarSHA256=layouts["instrumented"]["jarSHA256"], differentClassPaths=4)
        pair = dict(both, controlSHA256=layouts["control"]["jarSHA256"],
                    instrumentedSHA256=layouts["instrumented"]["jarSHA256"],
                    innerClassesForReview=list(review.MEMBERS), changes={"contentChanged": list(review.MEMBERS)},
                    missingExpectedChanges=[], unexpectedChanges=[], duplicateDifferences=[], serviceDifferences=[],
                    occurrences=occurrences, duplicateResourcePaths=1, servicePaths=1)
        receipts = {step: dict(report=step + ".json", reportSHA256=self.save(step, data), exitCode=2)
                    for step, data in (("inspection", single), ("comparison", pair))}
        self.g01_pin = self.save("verification", dict(task="G01", result="PASS", archiveState="REVIEW_REQUIRED",
                                                       runtimeVerified=False, receipts=receipts, layouts=layouts))

    def fake_tool(self, argv, **kwargs):
        self.assertEqual(kwargs["input"], b"")
        if argv[-1] == "-version":
            return subprocess.CompletedProcess(argv, 0, b"17.0.19\n", b"")
        uri = argv[-1]
        self.assertIn("jar:file://", uri)
        self.assertEqual(argv[-5:-1], ["-v", "-p", "-c", "-s"])
        host, name = uri.split("!/", 1)
        role = Path(host).stem
        data = self.payloads[role][name]
        # Independent expected presentation for the tiny fixture.
        line = 17 + review.MEMBERS.index(name) + (0 if role == "control" else 256)
        txt = (f"Classfile {uri}\n  Last modified Jan 1, 1980; size {len(data)} bytes\n"
               f"  SHA-256 checksum {review.sha(data)}\n  minor version: 0\n  major version: 52\n"
               f"  this_class: #2    // {name[:-6]}\nConstant pool:\n{{\n  public static int m();\n"
               f"    Code:\n      LineNumberTable:\n        line {line}: 0\n}}\n")
        return subprocess.CompletedProcess(argv, 0, txt.encode(), b"")

    def execute(self, *, pin=None, tool=None, javap_pin=None):
        args = ["--g01", str(self.root), "--expect-g01-sha256", pin or self.g01_pin,
                "--javap", str(self.exe), "--expect-javap-version", "17.0.19",
                "--expect-javap-sha256", javap_pin or review.sha(self.exe.read_bytes())]
        out = io.StringIO()
        with patch.object(review.subprocess, "run", side_effect=tool or self.fake_tool) as calls, redirect_stdout(out):
            rc = review.main(args)
        report = json.loads(out.getvalue())
        self.assertIs(report["runtimeVerified"], False)
        return rc, report, calls.call_count

    def test_complete_line_only_review_retains_raw_diffs(self):
        self.stage()
        rc, report, calls = self.execute()
        self.assertEqual((rc, report["status"], calls), (0, "STATIC_LINE_MATCH", 7))
        self.assertEqual(len(report["classes"]), 3)
        for row in report["classes"]:
            self.assertEqual(row["status"], "LINE_NUMBERS_ONLY")
            self.assertTrue(row["rawByteDiff"])
            self.assertTrue(row["rawDisassemblyDiff"])
            self.assertEqual(row["normalizedDisassemblyDiff"], "")
            self.assertEqual(len(row["lineNumberChanges"]), 1)
            self.assertIn("LineNumberTable:", row["roles"]["control"]["disassembly"]["stdout"])

    def test_unknown_attribute_difference_reviews_even_if_tool_omits_it(self):
        name = review.MEMBERS[0]
        self.payloads["instrumented"][name] = class_bytes(name, line=273, opaque=b"B")
        self.stage()
        rc, report, calls = self.execute()
        row = report["classes"][0]
        self.assertEqual((rc, report["status"], calls), (2, "REVIEW_REQUIRED", 7))
        self.assertFalse(row["byteDifferenceFullyExplained"])
        self.assertEqual(row["lineNumberChanges"], [])
        self.assertTrue(any(span["controlHex"] == "41" and span["instrumentedHex"] == "42"
                            for span in row["rawByteDiff"]))
        self.assertIn("line 273: 0", row["normalizedDisassemblyDiff"])

    def test_occurrence_not_unique_fails_before_tool(self):
        selected = ("instrumented", review.MEMBERS[0])
        for shape in (dict(omit=selected), dict(duplicate=selected)):
            with self.subTest(shape=shape):
                self.stage(**shape)
                rc, report, calls = self.execute()
                self.assertEqual((rc, report["status"], calls), (1, "FAIL", 0))
                self.assertIn("expected one occurrence", report["error"])

    def test_wrong_parent_report_and_occurrence_sha256(self):
        self.stage()
        rc, report, calls = self.execute(pin="0" * 64)
        self.assertEqual((rc, report["status"], calls), (1, "FAIL", 0))
        self.assertIn("verification.json", report["error"])
        p = self.root / "comparison.json"
        p.write_bytes(p.read_bytes() + b"\n")
        rc, report, calls = self.execute()
        self.assertEqual((rc, report["status"], calls), (1, "FAIL", 0))
        self.assertIn("comparison.json", report["error"])
        self.stage(occurrence_pin_wrong=True)
        rc, report, calls = self.execute()
        self.assertEqual((rc, report["status"], calls), (1, "FAIL", 0))
        self.assertIn("member size or SHA-256", report["error"])

    def test_wrong_jar_and_tool_pins_fail(self):
        self.stage()
        p = self.originals / "control.jar"
        raw = bytearray(p.read_bytes())
        raw[-1] ^= 1
        p.write_bytes(raw)
        rc, report, calls = self.execute()
        self.assertEqual((rc, report["status"], calls), (1, "FAIL", 0))
        self.assertIn("JAR SHA-256 mismatch", report["error"])
        self.stage()
        rc, report, calls = self.execute(javap_pin="0" * 64)
        self.assertEqual((rc, report["status"], calls), (1, "FAIL", 0))
        self.assertIn("javap executable SHA-256 mismatch", report["error"])

    def test_missing_original_blocks_instead_of_matching(self):
        self.stage()
        (self.originals / "control.jar").unlink()  # This test's own fixture only.
        rc, report, calls = self.execute()
        self.assertEqual((rc, report["status"], calls), (3, "BLOCKED", 0))

    def test_tool_failure_or_empty_output_returns_fail_with_raw_evidence(self):
        self.stage()
        for code, text, err in ((7, b"partial\n", b"fixture tool error\n"), (0, b"", b"")):
            def child(argv, **kwargs):
                return (self.fake_tool(argv, **kwargs) if argv[-1] == "-version"
                        else subprocess.CompletedProcess(argv, code, text, err))
            with self.subTest(code=code):
                rc, report, calls = self.execute(tool=child)
                self.assertEqual((rc, report["status"], calls), (1, "FAIL", 2))
                row = report["classes"][0]
                self.assertEqual(row["status"], "INCOMPLETE")
                failed = row["roles"]["control"]["disassembly"]
                self.assertEqual((failed["exitCode"], failed["stdout"], failed["stderr"]),
                                 (code, text.decode(), err.decode()))
                self.assertTrue(row["rawByteDiff"])

    def test_tool_output_wrong_member_or_unproved_line_fails(self):
        self.stage()
        for old, new in ((b"this_class: #2", b"this_class: #3"), (b"line 17: 0", b"line 17: 1")):
            def child(argv, **kwargs):
                p = self.fake_tool(argv, **kwargs)
                return subprocess.CompletedProcess(argv, 0, p.stdout.replace(old, new), b"")
            with self.subTest(replaced=old):
                rc, report, calls = self.execute(tool=child)
                self.assertEqual((rc, report["status"], calls), (1, "FAIL", 2))
                self.assertIn(new.decode(), report["classes"][0]["roles"]["control"]["disassembly"]["stdout"])


if __name__ == "__main__":
    unittest.main()
