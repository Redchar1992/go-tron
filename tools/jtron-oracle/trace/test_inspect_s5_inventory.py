"""Regression controls with regular, tiny ZIP fixtures. No JAR or class is executed."""
from contextlib import redirect_stdout
import io
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import inspect_s5_inventory as inv
from resource_probe import sha
from test_jar_zip import alias, fixture


CLASS = "fixture/Variant.class"
RESOURCE = "example.txt"
FIRST = "META-INF/services/fixture.First"
SECOND = "META-INF/services/fixture.Second"


def inspect(rows, role="control"):
    return inv.collect(io.BytesIO(fixture(rows)), role)


class OccurrenceTests(unittest.TestCase):
    def test_exact_alias_and_distinct_bytes_keep_separate_ordinals(self):
        normal = fixture([(CLASS, b"A"), (RESOURCE, b"R"), (CLASS, b"B"), (CLASS, b"A")])
        result = inv.collect(io.BytesIO(alias(normal, CLASS)), "control")
        rows = result["records"][CLASS]
        self.assertEqual([r["centralOrdinal"] for r in rows], [1, 3, 4])
        self.assertEqual([r["occurrenceOrdinal"] for r in rows], [1, 2, 3])
        self.assertEqual([r["sha256"] for r in rows], [sha(b"A"), sha(b"B"), sha(b"A")])
        self.assertEqual([r["aliasOfOccurrenceOrdinal"] for r in rows], [None, None, 1])
        self.assertEqual(rows[0]["localHeaderReferenceOffset"], rows[2]["localHeaderReferenceOffset"])
        self.assertNotEqual(rows[0]["localHeaderReferenceOffset"], rows[1]["localHeaderReferenceOffset"])
        self.assertEqual(result["zipLayout"]["reusedLocalOffsets"], 1)

    def test_exact_alias_is_not_conflated_with_distinct_local_records(self):
        raw = fixture([(CLASS, b"A"), (CLASS, b"B"), (CLASS, b"A")])
        left = inv.collect(io.BytesIO(raw), "control")
        right = inv.collect(io.BytesIO(alias(raw, CLASS)), "instrumented")
        with self.assertRaises(inv.Difference) as ctx:
            inv.match_scans(left, right)
        self.assertEqual((ctx.exception.detail["field"], ctx.exception.detail["occurrenceOrdinal"]),
                         ("aliasOfOccurrenceOrdinal", 3))

    def test_reordered_different_class_variant_fails_at_first_ordinal(self):
        a = inspect([(CLASS, b"one"), (CLASS, b"two"), (CLASS, b"one")])
        b = inspect([(CLASS, b"two"), (CLASS, b"one"), (CLASS, b"one")], "instrumented")
        with self.assertRaises(inv.Difference) as ctx:
            inv.match_scans(a, b)
        d = ctx.exception.detail
        self.assertEqual((d["field"], d["path"], d["role"], d["occurrenceOrdinal"]),
                         ("sha256", CLASS, "instrumented", 1))
        self.assertEqual((d["expected"], d["actual"]), (sha(b"one"), sha(b"two")))

    def test_provider_declarations_keep_order_repeat_raw_hash_and_line(self):
        raw = b"# heading\r\n  fixture.P # note\r\n\r\nfixture.Q\nfixture.P\r"
        files = inspect([(FIRST, raw), (FIRST, b"fixture.P\n")])
        rows = files["records"][FIRST]
        self.assertEqual(len(rows), 2)
        self.assertEqual(rows[0]["sha256"], sha(raw))
        self.assertEqual(rows[0]["declarations"], [
            {"line": 2, "provider": "fixture.P"}, {"line": 4, "provider": "fixture.Q"},
            {"line": 5, "provider": "fixture.P"},
        ])
        self.assertEqual(rows[1]["declarations"], [{"line": 1, "provider": "fixture.P"}])

    def test_service_path_removed_fails_even_when_other_descriptors_match(self):
        a = inspect([(FIRST, b"fixture.P"), (SECOND, b"fixture.Q")])
        b = inspect([(FIRST, b"fixture.P")], "instrumented")
        with self.assertRaises(inv.Difference) as ctx:
            inv.match_scans(a, b)
        self.assertEqual(ctx.exception.detail["path"], SECOND)
        self.assertEqual(ctx.exception.detail["field"], "pathPresent")

    def test_lost_service_occurrence_fails_even_when_path_is_still_duplicate(self):
        a = inspect([(FIRST, b"fixture.P"), (FIRST, b"fixture.Q"), (FIRST, b"fixture.P")])
        b = inspect([(FIRST, b"fixture.P"), (FIRST, b"fixture.P")], "instrumented")
        with self.assertRaises(inv.Difference) as ctx:
            inv.match_scans(a, b)
        self.assertEqual(ctx.exception.detail, dict(phase="pair occurrence", field="count", expected=3,
                                                    actual=2, path=FIRST, role="instrumented"))

    def test_reordered_service_paths_and_provider_lines_fail(self):
        a = inspect([(FIRST, b"fixture.P\nfixture.Q"), (SECOND, b"fixture.R")])
        b = inspect([(SECOND, b"fixture.R"), (FIRST, b"fixture.P\nfixture.Q")], "instrumented")
        with self.assertRaises(inv.Difference) as ctx:
            inv.match_scans(a, b)
        self.assertEqual((ctx.exception.detail["field"], ctx.exception.detail["sequenceOrdinal"]),
                         ("centralServicePath", 1))
        c = inspect([(FIRST, b"fixture.Q\nfixture.P"), (SECOND, b"fixture.R")], "instrumented")
        with self.assertRaises(inv.Difference) as ctx:
            inv.match_scans(a, c)
        self.assertEqual((ctx.exception.detail["path"], ctx.exception.detail["field"]), (FIRST, "sha256"))

    def test_descriptor_encoding_and_syntax_fail_at_origin(self):
        for name, data in (
            (FIRST, b"\xff"), (FIRST, b"fixture.P\vfixture.Q"), (FIRST, b"fixture.P-not-an-id"),
            ("META-INF/services/fixture/Bad", b"fixture.P"),
        ):
            with self.subTest(name=name, data=data), self.assertRaises(inv.Difference) as ctx:
                inspect([(RESOURCE, b"x"), (name, data)], "instrumented")
            d = ctx.exception.detail
            self.assertEqual((d["field"], d["role"], d["path"], d["occurrenceOrdinal"]),
                             ("payloadOrDescriptor", "instrumented", name, 1))

    def test_reconcile_derives_union_prior_overlap_and_new_names(self):
        rows = [(CLASS, b"A"), (FIRST, b"fixture.P"), (RESOURCE, b"R"),
                (CLASS, b"B"), (SECOND, b"fixture.Q"), (FIRST, b"fixture.P"), (RESOURCE, b"R")]
        scans = {role: inspect(rows, role) for role in inv.ROLES}
        for r in inv.ROLES:
            scans[r]["archive"] = dict(sha256=sha(fixture(rows)))
        single = dict(duplicateClasses={CLASS: [sha(b"A"), sha(b"B")]},
                      duplicateResources=[RESOURCE, FIRST], differentClassPaths=1)
        pair = dict(duplicateResourcePaths=2, servicePaths=2)
        prior = dict(counts=dict(differentClassPaths=1, duplicateResourcePaths=2, servicePaths=2),
                     serviceInventory=dict(knownPaths=[FIRST], overlapWithDuplicateResources=1, unnamedPaths=1),
                     targets=[
                         dict(path=CLASS, groups=["class-resource"], orderedStaticOccurrenceSHA256=[sha(b"A"), sha(b"B")]),
                         dict(path=RESOURCE, groups=["duplicate-resource"]),
                         dict(path=FIRST, groups=["duplicate-resource", "service-descriptor"]),
                     ])
        report = inv.reconcile(scans, single, pair, {"classes": []}, prior)
        self.assertEqual(report["namedTargetPaths"], 4)
        self.assertEqual(report["serviceInventory"]["overlapWithDuplicateResources"], [FIRST])
        self.assertEqual(report["serviceInventory"]["newlyNamedSinceG03"], [SECOND])
        self.assertEqual(report["summary"]["control"]["serviceDescriptorOccurrences"], 3)
        self.assertEqual(report["summary"]["control"]["targetOccurrences"], 7)


class FailClosedTests(unittest.TestCase):
    def test_stale_previous_archive_digest_fails_before_payload_read(self):
        data = fixture([(FIRST, b"fixture.Q")])
        older = fixture([(FIRST, b"fixture.P")])
        self.assertEqual(len(data), len(older))
        with TemporaryDirectory() as directory:
            path = Path(directory).resolve() / "control.jar"
            path.write_bytes(data)
            path.chmod(0o400)
            with patch.object(inv, "collect") as collect, self.assertRaises(inv.Difference) as ctx:
                inv.scan(path, "control", sha(older), len(data), {}, ())
            collect.assert_not_called()
            self.assertEqual(ctx.exception.detail["field"], "sha256")

    def test_failed_report_has_first_difference_but_not_a_manifest(self):
        args = [arg for step in ("s5", "g01", "g02", "g03")
                for arg in ("--" + step, ".", "--expect-" + step + "-sha256", "0" * 64)]
        diff = inv.Difference("pair occurrence", "sha256", "old", "new", role="instrumented",
                              path=FIRST, occurrenceOrdinal=1)
        out = io.StringIO()
        with patch.object(inv, "receipts", side_effect=diff), redirect_stdout(out):
            rc = inv.main(args)
        doc = json.loads(out.getvalue())
        self.assertEqual(rc, 1)
        self.assertEqual(doc["status"], "FAIL")
        self.assertEqual(doc["firstDifference"], diff.detail)
        self.assertFalse(doc["staticInventoryComplete"])
        self.assertFalse(doc["runtimeVerified"])
        self.assertFalse(doc["runtimePlanReady"])
        self.assertNotIn("targets", doc)


if __name__ == "__main__":
    unittest.main()
