"""Inert G07 transcript tests. No JVM, actual archive, or target host is used."""
import base64
from copy import deepcopy
import json
from pathlib import Path
import tempfile
import unittest

import s5_resource_observations as tool


CLASS_PATH = "g07/A.class"
SERVICE_PATH = "META-INF/services/test.g07.Interface"
SOURCES = {r: f"file:/synthetic/s5/{r}/FullNode.jar" for r in tool.ROLES}


def member(path, body, alias_url=None, role="control"):
    jar = SOURCES[role]
    return {"entry": path, "jarFileURL": jar, "url": f"jar:{jar}!/{alias_url or path}",
            "bytes": len(body), "sha256": tool.sha(body)}


def candidate(body, ordinal):
    return {"occurrenceOrdinal": ordinal, "sha256": tool.sha(body), "uncompressedBytes": len(body)}


def inventory():
    targets = []
    for path, groups, bodies in (
        (CLASS_PATH, ["class-resource"], [b"not bytecode A", b"not bytecode A", b"not bytecode B"]),
        (SERVICE_PATH, ["service-descriptor"], [b"test.g07.Provider\n"]),
    ):
        targets.append({"path": path, "groups": groups,
                        "roles": {r: {"occurrences": [candidate(b, i) for i, b in enumerate(bodies, 1)]}
                                  for r in tool.ROLES}})
    return {"targets": targets}


def observations(role="control"):
    rows = []
    for path, body in ((CLASS_PATH, b"not bytecode A"), (SERVICE_PATH, b"test.g07.Provider\n")):
        item = member(path, body, role=role)
        rows.append({"path": path, "selected": item, "enumerated": [item.copy()], "count": 1})
    return {"queries": rows, "footer": {"complete": True, "queryCount": len(rows)}}


class ObservationTests(unittest.TestCase):
    def record(self, doc, role):
        rows = []
        tool.record_queries(doc, inventory(), role, rows, SOURCES[role])
        return rows

    def assert_difference(self, field, function, *args, path=CLASS_PATH):
        with self.assertRaises(tool.Difference) as cm:
            function(*args)
        self.assertEqual(cm.exception.detail["field"], field)
        self.assertEqual(cm.exception.detail.get("path"), path)

    def test_match_does_not_guess_physical_winner_or_count(self):
        a = self.record(observations(), "control")
        b = self.record(observations("instrumented"), "instrumented")
        self.assertNotEqual(a[0]["selected"]["jarFileURL"], b[0]["selected"]["jarFileURL"])
        self.assertIsNone(tool.compare(a, b))
        self.assertEqual(a[0]["staticOccurrenceCount"], 3)
        self.assertEqual(a[0]["count"], 1)
        self.assertEqual(a[0]["selected"]["possibleStaticOrdinals"], [1, 2])

    def test_digest_and_size_must_match_the_role_candidate(self):
        for field, value in [("sha256", tool.sha(b"unknown contents")), ("bytes", 1)]:
            with self.subTest(field=field):
                observed = observations()
                observed["queries"][0]["selected"][field] = value
                self.assert_difference("static content candidate", self.record, observed, "control")

    def test_missing_same_path_on_both_sides_is_not_equal(self):
        for role in tool.ROLES:
            observed = observations(role)
            observed["queries"].pop()
            self.assert_difference("missing query", self.record, observed, role, path=SERVICE_PATH)

    def test_both_non_hits_are_not_equal(self):
        for role in tool.ROLES:
            observed = observations(role)
            observed["queries"][0]["selected"] = None
            self.assert_difference("resource", self.record, observed, role)

    def test_enumeration_order_changes_with_same_first_and_same_count(self):
        control, instrumented = [observations(r) for r in tool.ROLES]
        for role, doc in zip(tool.ROLES, (control, instrumented)):
            row = doc["queries"][0]
            item = row["selected"]
            uri_alias = member(CLASS_PATH, b"not bytecode A", "g07/%41.class", role)
            row.update(count=3, enumerated=[item.copy(), item.copy(), uri_alias])
        values = instrumented["queries"][0]["enumerated"]
        values[1], values[2] = values[2], values[1]
        self.assert_difference("ordered enumeration", tool.compare,
                               self.record(control, "control"), self.record(instrumented, "instrumented"))

    def test_duplicate_enumeration_omission(self):
        control = observations()
        row = control["queries"][0]
        row["enumerated"].append(row["enumerated"][0].copy())
        row["count"] = 2
        self.assert_difference("enumerated count", tool.compare, self.record(control, "control"),
                               self.record(observations("instrumented"), "instrumented"))
        row["enumerated"].pop()
        self.assert_difference("enumeration count", self.record, control, "control")

    def test_two_valid_static_choices_can_still_disagree(self):
        instrumented = observations("instrumented")
        changed = member(CLASS_PATH, b"not bytecode B", role="instrumented")
        instrumented["queries"][0].update(selected=changed, enumerated=[changed.copy()])
        self.assert_difference("selected", tool.compare, self.record(observations(), "control"),
                               self.record(instrumented, "instrumented"))

    def test_equal_url_with_conflicting_reads_is_ambiguous(self):
        observed = observations()
        row = observed["queries"][0]
        row["enumerated"].append(member(CLASS_PATH, b"not bytecode B"))
        row["count"] = 2
        self.assert_difference("ambiguous URL bytes", self.record, observed, "control")

    def test_non_role_source_and_wrong_member(self):
        for key, value, reason in (
            ("jarFileURL", "file:/other/not-the-pinned-input.jar", "source URL"),
            ("url", "jar:" + SOURCES["control"] + "!/g07/unrelated.class", "exact in-role resource URL"),
        ):
            with self.subTest(key=key):
                observed = observations()
                observed["queries"][0]["selected"][key] = value
                self.assert_difference(reason, self.record, observed, "control")

    def test_identical_bytes_from_the_peer_never_count_as_in_role(self):
        for role, peer in (("control", "instrumented"), ("instrumented", "control")):
            observed = observations(role)
            row = observed["queries"][0]
            other = member(CLASS_PATH, b"not bytecode A", role=peer)
            row.update(count=2, enumerated=[row["selected"], other])
            self.assert_difference("source URL", self.record, observed, role)
            other["jarFileURL"] = SOURCES[role]
            self.assert_difference("exact in-role resource URL", self.record, observed, role)

    def test_stdout_must_end_with_explicit_typed_completion(self):
        for completion in (None, {"complete": 1, "queryCount": 2}, {"complete": True, "queryCount": 1}):
            with self.subTest(completion=completion):
                observed = observations()
                observed["footer"] = completion
                self.assert_difference("completion footer", self.record, observed, "control", path=None)

    def test_query_order_is_not_reconstructed_from_a_set(self):
        observed = observations()
        observed["queries"].reverse()
        self.assert_difference("query order", self.record, observed, "control")


def write_json(path, doc):
    raw = (json.dumps(doc, sort_keys=True) + "\n").encode("ascii")
    with path.open("xb") as out:
        out.write(raw)
    return tool.sha(raw)


def pin(label):
    return tool.sha(label.encode("ascii"))


class ReceiptTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        # Purely modeled receipts, no authoritative production pin or data.
        body = b"synthetic metadata; never passed to Java"
        metadata = {tool.METADATA[0]: [], tool.METADATA[1]: [{
            "centralOrdinal": 2, "actualName": tool.METADATA[1], "sha256": tool.sha(body), "bytes": len(body),
            "rawBase64": base64.b64encode(body).decode("ascii"), "localHeaderReferenceOffset": 1,
            "requiresRoutingReview": True,
        }]}
        self.plan = {
            "archives": {r: {"sha256": pin(r), "metadata": metadata} for r in tool.ROLES},
            "lookupURLs": SOURCES.copy(),
            "jdk": {"treeSHA256": pin("inert-jdk-tree"), "release": "modeled"},
        }
        self.plan_pin = pin("input plan label")
        self.review = {"schema": tool.REVIEW, "scope": "resource-only", "platform": "Linux/x86_64",
                       "runRoot": "/synthetic/g07",
                       "planSHA256": self.plan_pin, "view": deepcopy(tool.VIEW), "entryId": "inert-in-test",
                       "routingReview": {"visibility": tool.VIEW["routing"],
                                         "metadataSHA256": {r: tool.metadata_pin(a)
                                                            for r, a in self.plan["archives"].items()}}}
        for key in ("policySHA256", "runnerSHA256", "osRuntimeSHA256", "probeSourceSHA256", "probeClassesSHA256"):
            self.review[key] = pin(key)
        self.review_pin = write_json(self.root / "review.json", self.review)

    def stage(self, name, role="control", *, guard_change=None, launch_change=None, output_change=None):
        root = self.root / name
        root.mkdir()
        arc = self.plan["archives"][role]
        pid, start, end = (71, 10, 20) if role == "control" else (72, 21, 30)
        peer = "control" if role == "instrumented" else "instrumented"
        view = {**deepcopy(tool.VIEW), "launchClasspath": ["/synthetic/g07/probe/classes"],
                "workingDirectory": "/synthetic/g07/" + role, "lookupClasspath": [SOURCES[role]]}
        binds = {"role": role, "planSHA256": self.plan_pin, "entryReviewSHA256": self.review_pin,
                 "inventorySHA256": tool.INVENTORY_PIN, "archiveSHA256": arc["sha256"],
                 "view": view, "jdkTreeSHA256": self.plan["jdk"]["treeSHA256"],
                 "policySHA256": self.review["policySHA256"], "probeClassesSHA256": self.review["probeClassesSHA256"]}
        fake_log = b"modeled guard evidence; never an execution receipt\n"
        (root / "guard.log").write_bytes(fake_log)
        guard = {**deepcopy(binds), "stage": "before-lookup", "entryId": self.review["entryId"],
                 "pid": pid, "peerJarFileURL": SOURCES[peer],
                 "jdk": deepcopy(self.plan["jdk"]),
                 "runnerSHA256": self.review["runnerSHA256"], "osRuntimeSHA256": self.review["osRuntimeSHA256"],
                 "metadataSHA256": tool.metadata_pin(arc), "checks": dict.fromkeys(tool.CHECKS, True),
                 "checksLogSHA256": tool.sha(fake_log)}
        if guard_change:
            guard_change(guard)
        guard_pin = write_json(root / "guard.json", guard)
        output = {**deepcopy(binds), "schema": tool.OUTPUT, **observations(role)}
        if output_change:
            output_change(output)
        output_pin = write_json(root / "probe.json", output)
        (root / "probe.err").write_bytes(b"")
        (root / "probe.code").write_bytes(b"0\n")
        launch = {**binds, "schema": tool.LAUNCH, "beforeLookupSHA256": guard_pin,
                  "pid": pid, "startNs": start, "exitNs": end,
                  "afterArchiveSHA256": arc["sha256"], "exitCode": 0,
                  "stderrSHA256": tool.sha(b""), "stdoutSHA256": output_pin}
        if launch_change:
            launch_change(launch)
        return root, write_json(root / "launch.json", launch)

    def read(self, path_and_pin, role="control", previous=None):
        path, launch_pin = path_and_pin
        return tool.check_run(path, role, launch_pin, self.plan, self.plan_pin, self.review, self.review_pin, previous)

    def test_closed_receipt_pair_and_wrong_digest_recovery_in_fresh_output(self):
        wrong = self.stage("wrong")
        with self.assertRaisesRegex(ValueError, "JSON SHA-256 mismatch: launch.json"):
            self.read((wrong[0], pin("obsolete launch pin")))
        correct = self.stage("recovered")
        other = self.stage("peer", "instrumented")
        tool.check_review(self.review, self.plan, self.plan_pin)
        verified = []
        run = None
        for pair, role in zip((correct, other), tool.ROLES):
            doc, run = self.read(pair, role, run)
            self.assertEqual(run["exitCode"], 0)
            rows = []
            tool.record_queries(doc, inventory(), role, rows, SOURCES[role])
            verified.append(rows)
        tool.compare(*verified)
        self.assertEqual((wrong[0] / "launch.json").read_bytes(), (correct[0] / "launch.json").read_bytes())

    def test_peer_stat_is_not_a_read_and_cannot_replace_the_denial(self):
        for visible in (True, False):
            def stat_only(guard):
                guard["peerMetadataVisible"] = visible
                guard["checks"].pop("peerJarInvisible", None)
                guard["checks"]["peerJarReadDenied"] = True

            _, run = self.read(self.stage("stat-" + str(visible), guard_change=stat_only))
            self.assertIs(run["peerMetadataVisible"], visible)

        for name, value in (("readable", False), ("non-boolean", 1), ("missing", None)):
            def no_denial(guard):
                guard["peerMetadataVisible"] = False
                if value is None:
                    guard["checks"].pop("peerJarReadDenied")
                else:
                    guard["checks"]["peerJarReadDenied"] = value

            with self.subTest(name=name), self.assertRaises(tool.Difference):
                self.read(self.stage(name, guard_change=no_denial))

    def test_separate_processes_and_directories_in_control_first_order(self):
        _, first = self.read(self.stage("control"))
        for name, change, field in (
            ("overlap", lambda p: p.update(startNs=19), "serial processes"),
            ("reversed", lambda p: p.update(startNs=1, exitNs=9), "serial processes"),
            ("same-pid", lambda p: p.update(pid=71), "serial processes"),
            ("empty-interval", lambda p: p.update(startNs=30), "process interval"),
            ("shared-cwd", lambda p: p["view"].update(workingDirectory="/synthetic/g07/control"), "view"),
            ("both-jars", lambda p: p["view"]["lookupClasspath"].append(SOURCES["control"]), "view"),
            ("wrong-jar", lambda p: p["view"].update(lookupClasspath=[SOURCES["control"]]), "view"),
        ):
            with self.subTest(name=name), self.assertRaisesRegex(tool.Difference, field + " differs"):
                self.read(self.stage(name, "instrumented", launch_change=change), "instrumented", first)

    def test_old_receipt_or_ambiguous_paths_do_not_authorize_a_new_launch(self):
        for change in ({"schema": "s5-v37-resource-entry-review-v1"}, {"runRoot": "/tmp/../g07"}):
            with self.assertRaises(tool.Difference):
                tool.check_review({**self.review, **change}, self.plan, self.plan_pin)
        same_dir = {"roles": {r: {"jar": "/synthetic/s5/" + r + ".jar"} for r in tool.ROLES}}
        with self.assertRaisesRegex(tool.Difference, "archive paths differs"):
            tool.lookup_urls(same_dir)
        with self.assertRaisesRegex(tool.Difference, "schema differs"):
            self.read(self.stage("v1", launch_change=lambda p: p.update(schema="s5-v37-resource-launch-v1")))

    def test_deny_and_before_lookup_checks_cannot_be_replaced_by_exit_zero(self):
        for name, mutate, reason in (
            ("late", lambda p: p.update(stage="after-lookup"), "stage"),
            ("wrong-pid", lambda p: p.update(pid=72), "pid"),
            ("wrong-peer", lambda p: p.update(peerJarFileURL=SOURCES["control"]), "peerJarFileURL"),
            ("network", lambda p: p["checks"].update(networkDenied=False), "checks"),
            ("write", lambda p: p["checks"].update(writesDenied=False), "checks"),
            ("routing", lambda p: p["checks"].update(metadataRoutingConfined=False), "checks"),
            ("off-path", lambda p: p["checks"].update(offPathReadsDenied=False), "checks"),
            ("leaked-cp", lambda p: p["view"]["launchClasspath"].append(SOURCES["control"]), "view"),
        ):
            with self.subTest(name=name):
                with self.assertRaisesRegex(tool.Difference, reason + " differs"):
                    self.read(self.stage(name, guard_change=mutate))

    def test_jdk_launch_and_metadata_routing_are_bound(self):
        altered = deepcopy(self.review)
        altered["routingReview"]["metadataSHA256"]["control"] = pin("stripped index")
        with self.assertRaisesRegex(tool.Difference, "metadata and routing differs"):
            tool.check_review(altered, self.plan, self.plan_pin)
        run = self.stage("other-jdk", guard_change=lambda p: p["jdk"].update(release="other"))
        with self.assertRaisesRegex(tool.Difference, "jdk differs"):
            self.read(run)

    def test_after_digest_drift_is_rejected(self):
        run = self.stage("drift", launch_change=lambda r: r.update(afterArchiveSHA256=pin("changed")))
        with self.assertRaisesRegex(tool.Difference, "unchanged archive differs"):
            self.read(run)

    def test_empty_or_unbound_stdout_or_missing_receipt(self):
        cases = [
            ("wrong-content", lambda d: d.update(role="instrumented"), "role differs"),
            ("extra-scope", lambda d: d.update(nodeBehaviorVerified=True), "fields differs"),
        ]
        for name, change, reason in cases:
            with self.subTest(name=name):
                with self.assertRaisesRegex(tool.Difference, reason):
                    self.read(self.stage(name, output_change=change))
        root, run_pin = self.stage("missing")
        (root / "guard.log").unlink()
        with self.assertRaises(FileNotFoundError):
            self.read((root, run_pin))


if __name__ == "__main__":
    unittest.main()
