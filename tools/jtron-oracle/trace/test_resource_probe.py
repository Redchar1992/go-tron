"""G03 adversarial controls using only inert local fixture bytes and transcripts."""
from contextlib import redirect_stdout
import base64
import io
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
import warnings
import zipfile

import resource_probe as probe


def oracle(manifest, role):
    spec = manifest["roles"][role]
    rows = [("RESULT", probe.FORMAT, role, spec["planSHA256"], probe.PARENT,
             *(manifest["jdk"][k] for k in probe.JDK_KEYS), manifest["probeSHA256"], "runtimeVerified=false")]
    rows.extend(("A", a["id"], a["sha256"]) for a in spec["classpath"])
    for kind, path in probe.QUERIES:
        entries = [options[0] for options in probe.expected_sources(kind, path)]
        rows.append(("Q", kind, path))
        rows.append(("S", *(entries[0] if entries else ("-",))))
        rows.extend(("E", *entry) for entry in entries)
        rows.append(("N", str(len(entries))))
    rows.append(("DONE", str(len(probe.QUERIES))))
    return rows


class TranscriptTests(unittest.TestCase):
    def setUp(self):
        self.doc = {
            "jdk": dict(version="17.0.19", releaseSHA256="1" * 64, javaSHA256="2" * 64,
                        imageSHA256="3" * 64), "probeSHA256": "4" * 64,
            "roles": {r: {"planSHA256": str(i + 5) * 64, "classpath": [
                {"id": name, "sha256": str(j + 7) * 64} for j, name in enumerate(probe.RECIPES)
            ]} for i, r in enumerate(probe.ROLES)},
        }
        self.rows = oracle(self.doc, "control")

    def at(self, tag, entry, origin=None):
        return next(i for i, row in enumerate(self.rows)
                    if row[0] == tag and len(row) == 7 and row[3] == entry
                    and (origin is None or row[2] == origin))

    def reject(self, rows, reason):
        with self.assertRaisesRegex(ValueError, reason):
            probe.parse_result(probe.encode_rows(rows), self.doc, "control")

    def test_selected_and_occurrence_order_separate_from_declarations(self):
        q = probe.parse_result(probe.encode_rows(self.rows), self.doc, "control")
        self.assertEqual([p["count"] for p in q], [3, 2, 1, 1, 3, 0])
        self.assertEqual([p["physicalFixtureOccurrences"] for p in q], [3, 2, 2, 2, 3, 0])
        self.assertEqual([s["sourceId"] for s in q[0]["enumerated"]], ["alpha", "beta", "gamma"])
        self.assertEqual(q[0]["selected"]["sourceId"], "alpha")
        self.assertNotEqual(q[0]["enumerated"][0]["sha256"], q[0]["enumerated"][1]["sha256"])
        self.assertEqual(q[0]["enumerated"][0]["sha256"], q[0]["enumerated"][2]["sha256"])
        self.assertEqual(q[1]["kind"], "class-resource")
        self.assertEqual([d["provider"] for s in q[4]["enumerated"] for d in s["providerDeclarations"]], [
            "g03.fixture.First", "g03.fixture.Shared", "g03.fixture.Shared",
            "g03.fixture.Second", "g03.fixture.Shared", "g03.fixture.Last",
        ])
        self.assertIsNone(q[-1]["selected"])

    def test_selected_same_bytes_but_different_origin_cannot_match(self):
        rows = self.rows.copy()
        i = self.at("S", probe.CHOICE)
        j = self.at("E", probe.CHOICE, "gamma")
        rows[i] = ("S", *rows[j][1:])
        self.reject(rows, "getResource selection")

    def test_same_name_different_bytes_cannot_match(self):
        rows = self.rows.copy()
        i = self.at("E", probe.CHOICE, "beta")
        # Keep the pinned classpath and origin but substitute another member's hash.
        rows[i] = (*rows[i][:5], probe.sha(b"substitute\n"), "-")
        self.reject(rows, "occurrence.*digest")

    def test_order_count_and_single_omission_all_fail(self):
        alpha = self.at("E", probe.CHOICE, "alpha")
        beta = self.at("E", probe.CHOICE, "beta")
        gamma = self.at("E", probe.CHOICE, "gamma")
        rows = self.rows.copy()
        rows[alpha], rows[gamma] = rows[gamma], rows[alpha]
        self.reject(rows, "order")
        self.reject(self.rows[:beta] + self.rows[beta + 1:], "occurrence")
        self.reject(self.rows[:gamma + 1] + [self.rows[gamma]] + self.rows[gamma + 1:], "occurrence count")
        rows = self.rows.copy()
        rows[gamma + 1] = ("N", "2")
        self.reject(rows, "occurrence count")

    def test_missing_query_or_footer_and_trailing_output_fail(self):
        self.reject(self.rows[:-1], "missing complete")
        self.reject(self.rows[:-4] + self.rows[-1:], "omitted")
        self.reject(self.rows + [("E", "surplus")], "after JVM footer")
        self.reject([], "empty or incomplete")

    def test_unknown_origin_and_leaked_classpath_row_fail(self):
        rows = self.rows.copy()
        i = self.at("E", probe.CHOICE, "beta")
        rows[i] = ("E", "9", "unknown", *rows[i][3:])
        self.reject(rows, "origin")
        self.reject(self.rows[:4] + [("A", "leaked", "0" * 64)] + self.rows[4:], "unexpected.*resource query")

    def test_role_plan_jdk_probe_parent_and_artifact_pins_fail(self):
        for field, replacement in ((2, "instrumented"), (3, "0" * 64), (4, "system"),
                                   (5, "1.8.0_514"), (6, "0" * 64), (7, "0" * 64),
                                   (8, "0" * 64), (9, "0" * 64), (10, "runtimeVerified=true")):
            with self.subTest(field=field):
                h = list(self.rows[0])
                h[field] = replacement
                self.reject([tuple(h)] + self.rows[1:], "binding mismatch")
        self.reject([self.rows[0], ("A", "alpha", "0" * 64)] + self.rows[2:], "classpath.*digest")

    def test_service_declaration_omission_reordering_and_raw_sha_fail(self):
        index = self.at("E", probe.SERVICE, "beta")
        for raw in (b"g03.fixture.Shared\ng03.fixture.Second\n",
                    b"g03.fixture.Second\ng03.fixture.Shared\ng03.fixture.Shared\n"):
            rows = self.rows.copy()
            rows[index] = (*rows[index][:4], str(len(raw)), probe.sha(raw),
                           base64.b64encode(raw).decode("ascii"))
            self.reject(rows, "occurrence.*digest")
        rows = self.rows.copy()
        rows[index] = (*rows[index][:5], "0" * 64, rows[index][6])
        self.reject(rows, "occurrence.*digest")

    def test_same_jar_selection_and_first_url_must_agree(self):
        j = self.at("E", probe.VARIANT)
        rows = self.rows.copy()
        rows[j] = ("E", *probe.expected_sources("resource", probe.VARIANT)[0][1])
        self.reject(rows, "selection differs from first")


class DiskTests(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()

    def check_main(self, args):
        out = io.StringIO()
        with redirect_stdout(out):
            rc = probe.main(args)
        receipt = json.loads(out.getvalue())
        self.assertIs(receipt["runtimeVerified"], False)
        return rc, receipt

    def write_zip(self, entries):
        path = self.root / "small.jar"
        with zipfile.ZipFile(path, "w") as z, warnings.catch_warnings():
            warnings.filterwarnings("ignore", "Duplicate name:", UserWarning)
            for resource, content in entries:
                z.writestr(zipfile.ZipInfo(resource), content)
        return path, probe.sha(path.read_bytes())

    def test_physical_duplicate_count_and_order_not_inferred_from_url_count(self):
        expected = [(probe.REPEAT, b"A"), (probe.REPEAT, b"B")]
        good, pin = self.write_zip(expected)
        probe.check_jar(good, pin, expected)
        shorter, pin = self.write_zip(expected[:-1])
        with self.assertRaisesRegex(ValueError, "physical occurrence count"):
            probe.check_jar(shorter, pin, expected)
        reordered, pin = self.write_zip(expected[::-1])
        with self.assertRaisesRegex(ValueError, "physical entry bytes or order"):
            probe.check_jar(reordered, pin, expected)

    def test_artifact_digest_mismatch(self):
        expected = [(probe.CHOICE, b"A")]
        path, _ = self.write_zip(expected)
        with self.assertRaisesRegex(ValueError, "jar SHA-256"):
            probe.check_jar(path, "0" * 64, expected)

    def stage(self):
        work = self.root / "work"
        classes = work / "probe-classes"
        classes.mkdir(parents=True)
        (classes / "ResourceProbe.class").write_bytes(bytes.fromhex("cafebabe00000034") + b"NOT EXECUTED")
        fake_jdk = self.root / "jdk"
        (fake_jdk / "bin").mkdir(parents=True)
        (fake_jdk / "lib").mkdir()
        (fake_jdk / "release").write_bytes(b'JAVA_VERSION="17.0.19"\n')
        (fake_jdk / "bin/java").write_bytes(b"inert launcher test bytes")
        (fake_jdk / "lib/modules").write_bytes(b"inert image test bytes")
        data = probe.stage(work, fake_jdk)
        manifest = json.loads((work / "manifest.json").read_bytes())
        for role in probe.ROLES:
            for suffix, content in {"code": b"0\n", "err": b"", "tsv": probe.encode_rows(oracle(manifest, role))}.items():
                (work / role / ("probe." + suffix)).write_bytes(content)
        return work, data["manifestSHA256"]

    def test_cli_fixture_only_and_failed_or_missing_transcript(self):
        work, pin = self.stage()
        args = ["check", "--work", str(work), "--expect-manifest-sha256", pin]
        rc, doc = self.check_main(args)
        self.assertEqual((rc, doc["status"]), (0, "FIXTURE_RESOURCE_MATCH"))
        for claim in ("classDefinitionVerified", "serviceLoaderEnumerated", "providerInstantiated", "nodeBehaviorVerified"):
            self.assertIs(doc[claim], False)
        (work / "control/probe.code").write_bytes(b"124\n")
        rc, doc = self.check_main(args)
        self.assertEqual((rc, doc["status"], doc["roles"]["control"]["exitCode"]), (1, "FAIL", 124))
        (work / "control/probe.err").unlink()
        rc, doc = self.check_main(args)
        self.assertEqual((rc, doc["status"]), (3, "BLOCKED"))

    def test_manifest_and_plan_digests_must_match(self):
        work, pin = self.stage()
        args = ["check", "--work", str(work), "--expect-manifest-sha256"]
        rc, doc = self.check_main([*args, "0" * 64])
        self.assertEqual((rc, doc["status"]), (1, "FAIL"))
        self.assertIn("JSON SHA-256", doc["error"])
        p = work / "instrumented/plan.tsv"
        p.write_bytes(p.read_bytes() + b"\n")
        rc, doc = self.check_main([*args, pin])
        self.assertEqual((rc, doc["status"]), (1, "FAIL"))
        self.assertIn("fixture plan digest", doc["error"])

    def test_cross_role_different_same_jar_winner_cannot_match(self):
        work, pin = self.stage()
        manifest = json.loads((work / "manifest.json").read_bytes())
        original = oracle(manifest, "instrumented")
        alternative = probe.expected_sources("resource", probe.VARIANT)[0][1]
        rows = [(row[0], *alternative) if row[0] in ("S", "E") and len(row) == 7 and row[3] == probe.VARIANT
                else row for row in original]
        (work / "instrumented/probe.tsv").write_bytes(probe.encode_rows(rows))
        rc, doc = self.check_main(["check", "--work", str(work), "--expect-manifest-sha256", pin])
        self.assertEqual((rc, doc["status"]), (1, "FAIL"))
        self.assertIn("role resource observations differ", doc["error"])
        a, b = (next(q for q in doc["roles"][role]["queries"] if q["path"] == probe.VARIANT)
                for role in probe.ROLES)
        self.assertEqual(a["count"], b["count"])
        self.assertNotEqual(a["selected"]["sha256"], b["selected"]["sha256"])

    def test_static_plan_covers_known_overlap_and_reports_unknown_names(self):
        g1, g2 = (self.root / "G01", self.root / "G02")
        g1.mkdir()
        g2.mkdir()
        def save(path, payload):
            raw = probe.json_bytes(payload)
            path.write_bytes(raw)
            return probe.sha(raw)
        old = dict(status="REVIEW_REQUIRED", runtimeVerified=False)
        svc = "META-INF/services/example.Test"
        extra_svc = "META-INF/services/example.Other"
        one, two = "1" * 64, "2" * 64
        single_pin = save(g1 / "inspection.json", dict(old, jarSHA256=two,
                          differentClassPaths=1, duplicateClasses={"example/A.class": [one, two]},
                          duplicateResources=["example.txt", svc]))
        pair_pin = save(g1 / "comparison.json", dict(old, duplicateDifferences=[], serviceDifferences=[],
                        providerChanges={"added": []}, controlSHA256=one, instrumentedSHA256=two,
                        duplicateResourcePaths=2, servicePaths=3, occurrences={extra_svc: {}}))
        pin1 = save(g1 / "verification.json", dict(task="G01", archiveState="REVIEW_REQUIRED", runtimeVerified=False,
                    receipts={"comparison": {"reportSHA256": pair_pin, "exitCode": 2},
                              "inspection": {"reportSHA256": single_pin, "exitCode": 2}},
                    layouts={r: {"jarSHA256": p} for r, p in (("control", one), ("instrumented", two))}))
        pin2 = save(g2 / "verification.json", dict(task="G02", status="STATIC_LINE_MATCH",
                    runtimeVerified=False, g01ReportSHA256=pin1,
                    remainingRuntime=dict(differentClassPaths=1, duplicateResourcePaths=2, servicePaths=3)))
        result = probe.coverage(g1, pin1, g2, pin2)
        self.assertFalse(result["runtimeVerified"])
        self.assertEqual(result["namedTargetPaths"], 4)
        self.assertEqual(result["serviceInventory"]["unnamedPaths"], 1)
        self.assertEqual(result["serviceInventory"]["overlapWithDuplicateResources"], 1)
        self.assertEqual(next(t["groups"] for t in result["targets"] if t["path"] == svc),
                         ["duplicate-resource", "service-descriptor"])


if __name__ == "__main__":
    unittest.main()
