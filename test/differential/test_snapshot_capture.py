"""Offline controls for the metadata-only mainnet snapshot inventory."""
from copy import deepcopy
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import capture_snapshot_manifest as snapshots


INDEX = """
<a href="../">../</a>
<a href="backup20261207/">older</a>
<a href="backup20261214/">new</a>
<a href="backup20261211/">recent</a>
<a href="backup20260230/">not a date</a>
<a href="http://example.test/backup20261222/">other origin</a>
<a href="backup20261223/../">not a directory name</a>
"""
FILES = ("LiteFullNode_output-directory.tgz", "FullNode_output-directory.tgz")


def mirror(host, method, path):
    if path == "/":
        return {"status": 200, "body": INDEX}
    if not path.startswith(("/backup20261214/", "/backup20261211/")):
        raise AssertionError(path)
    if path.endswith("/"):
        body = "".join(f'<a href="{name}{suffix}">file</a>' for name in FILES for suffix in ("", ".md5sum"))
        return {"status": 200, "body": body}
    if method == "HEAD" and path.split("/")[-1] in FILES:
        return {"status": 200, "Content-Length": "73537402437", "Content-Type": "application/octet-stream",
                "Last-Modified": "Mon, 14 Dec 2026 08:45:08 GMT", "Accept-Ranges": "bytes"}
    if method == "GET" and path.endswith(".tgz.md5sum"):
        return {"status": 200, "body": "AB" * 16 + "  " + path.split("/")[-1].removesuffix(".md5sum") + "\n"}
    raise AssertionError((host, method, path))


def capture():
    return {"checkedAt": "2026-12-18T07:00:00+00:00", "responses": {}}


class SnapshotCaptureTest(unittest.TestCase):
    def test_only_documented_leveldb_flavours_and_no_state_claim(self):
        data = capture()
        manifest = snapshots.inventory(data, transport=mirror)
        self.assertEqual(manifest["status"], "CANDIDATES")
        self.assertEqual([i["kind"] for i in manifest["candidates"]], ["lite"] * 3 + ["full"] * 4)
        for item in manifest["candidates"]:
            self.assertEqual(item["backupDate"], "2026-12-14")
            self.assertEqual(item["expectedMD5"], "ab" * 16)
            self.assertEqual(item["compressedBytes"], 73537402437)
            self.assertEqual(item["lastModified"], "2026-12-14T08:45:08+00:00")
            self.assertIsNone(item["stateTip"])
            self.assertFalse(item["archiveVerified"])
            self.assertIn("HEAD " + item["url"], data["responses"])
            self.assertNotIn("GET " + item["url"], data["responses"])
        self.assertEqual(len(data["responses"]), 22)
        self.assertEqual(snapshots.inventory(data), manifest)

    def test_misbound_checksum_falls_back_for_affected_variant_only(self):
        def interrupted(host, method, path):
            row = mirror(host, method, path)
            if host == "34.143.247.77" and path == "/backup20261214/" + FILES[0] + ".md5sum":
                row["body"] = "a" * 32 + "  " + FILES[1]
            return row

        manifest = snapshots.inventory(capture(), transport=interrupted)
        self.assertEqual(manifest["status"], "PARTIAL")
        self.assertEqual(len(manifest["errors"]), 1)
        earlier = [x for x in manifest["candidates"] if x["backupDate"] != "2026-12-14"]
        self.assertEqual([(x["mirror"], x["kind"]) for x in earlier], [("34.143.247.77", "lite")])

    def test_history_mirror_absolute_checksum_must_match_date_and_kind(self):
        host = "34.48.6.163"
        expected = "/data/databackup/backup20261214/FullNode_output-directory.tgz"

        def request(origin, method, path):
            if path.endswith(".md5sum"):
                return {"body": "ab" * 16 + "  " + filename + "\n"}
            return mirror(origin, method, path)

        listing = {FILES[1], FILES[1] + ".md5sum"}
        filename = expected
        item = snapshots.candidate(request, host, "2026-12-14", "full", listing)
        self.assertEqual(item["url"], "http://34.48.6.163/backup20261214/" + FILES[1])
        for origin, filename in [(host, expected.replace("1214", "1211")), (host, expected + "\nsecond"),
                                 (host, "/tmp/" + FILES[1]), (host, expected.replace("Full", "LiteFull")),
                                 ("34.143.247.77", expected)]:
            with self.subTest(name=filename, origin=origin), self.assertRaises(snapshots.ProbeError):
                snapshots.candidate(request, origin, "2026-12-14", "full", listing)

    def test_invalid_metadata_and_missing_sources_never_pass(self):
        for problem in ({"Content-Length": "0"}, {"Content-Length": "68G"},
                        {"Last-Modified": "?"}, {"Content-Type": "text/html"},
                        {"status": 503}, {"error": "timeout"}):
            def broken(host, method, path):
                row = mirror(host, method, path)
                if method == "HEAD":
                    row.update(problem)
                return row

            with self.subTest(problem=problem):
                result = snapshots.inventory(capture(), transport=broken)
                self.assertEqual((result["status"], result["candidates"]), ("BLOCKED", []))
                self.assertTrue(result["errors"])
        result = snapshots.inventory(capture(), transport=lambda *_: {"status": 200, "body": "<html>login</html>"})
        self.assertEqual(result["status"], "BLOCKED")

    def test_probe_never_reads_archive_or_redirect_body(self):
        host = "34.143.247.77"
        path = "/backup20261214/" + FILES[0]
        with patch.object(snapshots.http.client, "HTTPConnection") as dial:
            for args in [(host, "GET", path), ("example.test", "GET", "/"),
                         (host, "GET", "/../"), (host, "GET", path + ".md5sum?next=x")]:
                with self.assertRaises(ValueError):
                    snapshots.fetch(*args)
            dial.assert_not_called()
            response = dial.return_value.getresponse.return_value.__enter__.return_value
            response.status = 200
            response.getheader.side_effect = {"Content-Length": "73537402437"}.get
            snapshots.fetch(host, "HEAD", path)
            self.assertEqual(dial.return_value.request.call_args.args[:2], ("HEAD", path))
            response.status = 302
            self.assertEqual(snapshots.fetch(host, "GET", "/"), {"status": 302})
            self.assertEqual(dial.call_count, 2)
            response.read.assert_not_called()
            response.status = 200
            response.read.return_value = b"a" * 513
            self.assertIn("error", snapshots.fetch(host, "GET", path + ".md5sum"))
            response.read.assert_called_once_with(513)

    def test_offline_rebuild_is_bound_to_exact_observations(self):
        with tempfile.TemporaryDirectory() as root:
            out, manifest = snapshots.record(Path(root) / "run", mirror)
            with patch.object(snapshots.http.client, "HTTPConnection", side_effect=AssertionError("network")):
                self.assertEqual(snapshots.replay(out), manifest)
                with self.assertRaises(FileExistsError):
                    snapshots.record(out, mirror)
                original = json.loads((out / "capture.json").read_bytes())
                for action in ("missing", "extra", "changed"):
                    data = deepcopy(original)
                    responses = data["responses"]
                    key = "GET http://34.143.247.77/"
                    if action == "missing":
                        del responses[key]
                    elif action == "extra":
                        responses["GET http://example.test/"] = {}
                    else:
                        responses[key]["body"] += "\n"
                    (out / "capture.json").write_bytes(snapshots.encode(data))
                    with self.subTest(action=action), self.assertRaises(ValueError):
                        snapshots.replay(out)
                (out / "capture.json").write_bytes(snapshots.encode(original))
                manifest["candidates"][0]["stateTip"] = 86495207
                (out / "manifest.json").write_bytes(snapshots.encode(manifest))
                with self.assertRaisesRegex(ValueError, "offline rebuild"):
                    snapshots.replay(out)
