"""Offline target controls. Synthetic headers are data, never executable inputs."""
from contextlib import ExitStack
import hashlib
import json
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import patch
import warnings
import zipfile

import compare_jars as jars
import preflight_build as build
from test_jar_zip import alias


class PreflightTests(unittest.TestCase):
    def setUp(self):
        stack = ExitStack()
        self.addCleanup(stack.close)
        base = Path(stack.enter_context(TemporaryDirectory())).resolve()
        home, work = base / "jdk", base / "work"
        work.mkdir(mode=0o700)
        (home / "bin").mkdir(parents=True)
        (home / "release").write_text('JAVA_VERSION="1.8.0_442"\nOS_NAME="Linux"\nOS_ARCH="amd64"\n')
        elf = b"\x7fELF\x02\x01" + bytes(12) + b"\x3e\x00"
        for name in ("java", "javac", "javap", "jar"):
            path = home / "bin" / name
            path.write_bytes(elf)
            path.chmod(0o700)
        dist = base / "gradle.zip"
        dist.write_bytes(b"test distribution")
        self.args = SimpleNamespace(source=base / "source", overlay=base / "overlay",
                                    work=work, jdk_home=home, gradle_zip=dist,
                                    expect_java_sha256=hashlib.sha256(elf).hexdigest())
        # Only model the host and approved inputs, not the decision under test.
        stack.enter_context(patch.object(build, "GRADLE", build.file_hash(dist)))
        stack.enter_context(patch.object(build, "check_source", return_value={"tree": build.TREE}))
        self.host = stack.enter_context(patch.object(build, "host_info", return_value={
            "os": "Linux", "arch": "x86_64", "uid": 1000,
        }))
        stack.enter_context(patch.object(build.os, "sched_getaffinity", create=True, return_value={0, 1}))
        self.memory = stack.enter_context(patch.object(build, "memory_available", return_value=6 * build.GIB))
        self.disk = stack.enter_context(patch.object(build.shutil, "disk_usage",
                                                     return_value=SimpleNamespace(free=10 * build.GIB)))

    def test_wrong_host_and_incomplete_tools_cannot_start_a_build(self):
        for key, value in (("os", "Darwin"), ("arch", "arm64"), ("uid", 0)):
            with patch.dict(self.host.return_value, {key: value}):
                result = build.preflight(self.args)
            self.assertEqual(result["status"], "BLOCKED")
            self.assertFalse(result["buildStarted"])
        (self.args.jdk_home / "bin/javap").unlink()
        self.assertTrue(any("javap" in v for v in build.preflight(self.args)["blocked"]))

    def test_missing_budget_or_mismatched_digest(self):
        self.memory.return_value = build.GIB
        self.disk.return_value.free = build.GIB
        result = build.preflight(self.args)
        self.assertEqual(result["status"], "BLOCKED")
        self.assertTrue(any("availableMemory" in s for s in result["blocked"]))
        self.assertTrue(any("freeDisk" in s for s in result["blocked"]))
        self.args.gradle_zip.write_bytes(b"wrong")
        self.args.expect_java_sha256 = "0" * 64
        result = build.preflight(self.args)
        self.assertEqual(result["status"], "FAIL")
        self.assertEqual(len(result["errors"]), 2)

    def test_private_empty_work_only(self):
        work = self.args.work
        for unsafe in (work, work / "source", work.parent):
            with self.assertRaisesRegex(ValueError, "overlap"):
                build.check_work(work, [unsafe])
        (work / "evidence").write_bytes(b"preserve")
        self.assertEqual(build.preflight(self.args)["status"], "BLOCKED")
        self.assertEqual((work / "evidence").read_bytes(), b"preserve")

    def test_modeled_target_is_not_a_build(self):
        self.assertEqual(build.preflight(self.args)["status"], "READY_TO_BUILD")
        self.assertEqual(list(self.args.work.iterdir()), [])
        self.args.expect_java_sha256 = None
        self.assertEqual(build.preflight(self.args)["status"], "BLOCKED")


class MemoryTests(unittest.TestCase):
    def test_host_free_memory_does_not_hide_cgroup_limit(self):
        with TemporaryDirectory() as tmp:
            base = Path(tmp).resolve()
            (base / "meminfo").write_text("MemAvailable: 16777216 kB\n")
            (base / "self").mkdir()
            (base / "self/cgroup").write_text("0::/parent/worker\n")
            parent = base / "parent"
            (parent / "worker").mkdir(parents=True)
            (parent / "worker/memory.max").write_text("max")
            (parent / "memory.max").write_text(str(6 * build.GIB))
            (parent / "memory.current").write_text(str(5 * build.GIB))
            self.assertEqual(build.memory_available(base, base), build.GIB)
            (base / "self/cgroup").write_text("3:memory:/\n")
            (base / "memory").mkdir()
            (base / "memory/memory.limit_in_bytes").write_text(str(4 * build.GIB))
            (base / "memory/memory.usage_in_bytes").write_text(str(3 * build.GIB))
            self.assertEqual(build.memory_available(base, base), build.GIB)


class PairTests(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)

    def archive(self, traced, extra=(), major=52):
        path = self.root / ("patched.jar" if traced else "clean.jar")
        header = b"\xca\xfe\xba\xbe\0\0\0" + bytes([major])
        with zipfile.ZipFile(path, "w") as z, warnings.catch_warnings():
            warnings.filterwarnings("ignore", "Duplicate name:", UserWarning)

            def write(name, data):
                z.writestr(zipfile.ZipInfo(name), data)

            write(jars.MANIFEST, b"Manifest-Version: 1.0\r\nMain-Class: org.tron.program.FullNode\r\n\r\n")
            write(jars.PROPS, f"git.commit.id={build.TARGET}\ngit.dirty={str(traced).lower()}\n")
            write(jars.MAIN, header + b"launcher")
            for name in sorted(jars.TRACE if traced else jars.CALLERS):
                body = b"traced" if traced else b"clean"
                if traced and name.endswith("/Manager.class"):
                    body += build.TARGET.encode() + b"6cd185d0ce04051fc7d312578261b831e3e4ffc4fc49ffd8f34132e9960eef49"
                write(name, header + body)
            for name, value in extra:
                write(name, value)
        return path

    def check(self, control, instrumented, code):
        cmd = [sys.executable, "-B", str(Path(jars.__file__)),
               "--control", str(control), "--expect-control-sha256", build.file_hash(control),
               "--instrumented", str(instrumented), "--expect-instrumented-sha256", build.file_hash(instrumented)]
        proc = subprocess.run(cmd, stdout=subprocess.PIPE, text=True, timeout=10)
        self.assertEqual(proc.returncode, code, proc.stdout[:500])
        result = json.loads(proc.stdout)
        self.assertFalse(result["runtimeVerified"])
        return result

    def test_pins_roles_major_and_protected_entries(self):
        clean, traced = self.archive(False), self.archive(True)
        self.assertEqual(self.check(clean, traced, 0)["status"], "STATIC_MATCH")
        with self.assertRaisesRegex(ValueError, "SHA-256"):
            jars.read_jar(clean, "0" * 64, False)
        self.check(traced, clean, 1)
        self.assertIn("major 52", self.check(clean, self.archive(True, major=61), 1)["error"])
        duplicate = self.archive(True, [(jars.MAIN, b"shadow")])
        self.assertIn("duplicate", self.check(clean, duplicate, 1)["error"])

    def test_same_duplicates_remain_reviewable(self):
        files = [("x.class", b"a"), ("x.class", b"b")]
        report = self.check(self.archive(False, files), self.archive(True, files), 2)
        self.assertEqual(report["duplicateDifferences"], [])
        self.assertEqual(report["duplicateClassPaths"], 1)

    def test_aliased_service_occurrences_remain_ordered_and_reviewable(self):
        service = "META-INF/services/example.Transport"
        a, b = (service, b"first"), (service, b"second")
        clean = self.archive(False, [a, b, a])
        clean.write_bytes(alias(clean.read_bytes(), service))
        traced = self.archive(True, [a, b, a])
        traced.write_bytes(alias(traced.read_bytes(), service))
        self.assertEqual(jars.read_jar(traced, build.file_hash(traced), True)[1][service],
                         ["first", "second", "first"])
        report = self.check(clean, traced, 2)
        self.assertEqual(report["status"], "REVIEW_REQUIRED")
        self.assertEqual(report["zipLayout"]["instrumented"]["excessReferences"], 1)
        self.assertEqual(report["duplicateDifferences"], [])
        reordered = self.archive(True, [b, a, b])
        reordered.write_bytes(alias(reordered.read_bytes(), service))
        failure = self.check(clean, reordered, 1)
        self.assertEqual(failure["serviceDifferences"], [service])
        self.assertIn(service, failure["providerChanges"]["contentChanged"])

    def test_exact_alias_of_main_still_fails_and_crc_still_checked(self):
        clean = self.archive(False)
        header = b"\xca\xfe\xba\xbe\0\0\0\x34"
        traced = self.archive(True, [(jars.MAIN, header + b"launcher")])
        traced.write_bytes(alias(traced.read_bytes(), jars.MAIN))
        self.assertIn("duplicate protected", self.check(clean, traced, 1)["error"])
        traced = self.archive(True, [("plain.txt", b"checked")])
        raw = traced.read_bytes()
        traced.write_bytes(raw.replace(b"checked", b"changed", 1))
        self.assertIn("CRC", self.check(clean, traced, 1)["error"])

    def test_unchanged_last_service_file_cannot_mask_an_earlier_change(self):
        service = "META-INF/services/example.Transport"
        files = [(service, b"first"), (service, b"second"), (service, b"last")]
        clean = self.archive(False, files)
        swapped = self.archive(True, [files[1], files[0], files[2]])
        result = self.check(clean, swapped, 1)
        self.assertEqual(result["changes"]["orderChanged"], [service])
        self.assertEqual(result["duplicateDifferences"], [service])
        replaced = self.archive(True, [(service, b"other"), *files[1:]])
        result = self.check(clean, replaced, 1)
        self.assertEqual(result["serviceDifferences"], [service])
        self.assertIn(service, result["providerChanges"]["contentChanged"])

    def test_occurrences_and_service_providers_are_ordered(self):
        service = "META-INF/services/example.Plugin"
        old = [("x.class", b"a"), ("x.class", b"b"), ("gone", b"1"),
               (service, b"first\nsecond\n"), ("same", b"x"), ("same", b"x")]
        new = [("x.class", b"b"), ("x.class", b"a"), ("new", b"2"),
               (service, b"second\nfirst\n"), ("same", b"x")]
        report = self.check(self.archive(False, old), self.archive(True, new), 1)
        self.assertEqual(report["unexpectedChanges"], [service, "gone", "new", "same", "x.class"])
        self.assertEqual(report["changes"]["orderChanged"], ["x.class"])
        self.assertEqual(report["changes"]["countChanged"], ["same"])
        self.assertEqual(report["changes"]["removed"], ["gone"])
        self.assertIn("new", report["changes"]["added"])
        self.assertIn(service, report["changes"]["contentChanged"])
        self.assertEqual(report["providerChanges"]["orderChanged"], [service])
