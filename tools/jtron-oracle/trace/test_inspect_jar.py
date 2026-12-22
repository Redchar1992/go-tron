"""Small in-memory archives: no node, downloads or Java installation required."""
import hashlib
import io
import unittest
import warnings
import zipfile

from inspect_jar import MAIN, MANIFEST, TARGET, TRACE, inspect
from test_jar_zip import alias, fixture


class JarTests(unittest.TestCase):
    def setUp(self):
        self.critical = {name: name.encode() for name in TRACE | {MAIN}}
        self.entries = {
            MANIFEST: b"Manifest-Version: 1.0\r\nMain-Class: org.tron.program.FullNode\r\n\r\n",
            "git.properties": f"git.commit.id={TARGET}\ngit.dirty=true\n".encode(),
            **self.critical,
        }
        self.classes = {k: [hashlib.sha256(v).hexdigest()] for k, v in self.critical.items()}

    def check(self, *extra):
        archive = io.BytesIO()
        with zipfile.ZipFile(archive, "w") as z, warnings.catch_warnings():
            warnings.filterwarnings("ignore", "Duplicate name:", UserWarning)
            for name, data in [*self.entries.items(), *extra]:
                z.writestr(name, data)
        return inspect(archive, self.classes, self.critical)

    def test_protected_entries_must_be_unique(self):
        self.assertEqual(self.check()["status"], "PACKAGED_LOCAL")
        for name in (MANIFEST, MAIN, "org/tron/core/db/BlockTrace$Change.class"):
            with self.subTest(name=name), self.assertRaisesRegex(ValueError, "duplicate"):
                self.check((name, self.entries[name]))

    def test_missing_or_stale_hook(self):
        name = "org/tron/core/vm/program/Storage.class"
        del self.entries[name]
        with self.assertRaisesRegex(ValueError, "missing"):
            self.check()
        with self.assertRaisesRegex(ValueError, "wrong class bytes"):
            self.check((name, b"unpatched"))

    def test_alternate_entry_points(self):
        with self.assertRaisesRegex(ValueError, "versioned"):
            self.check(("META-INF/versions/17/" + MAIN, b"other"))
        self.entries[MANIFEST] = self.entries[MANIFEST].replace(b"FullNode", b"Other")
        with self.assertRaisesRegex(ValueError, "manifest"):
            self.check()

    def test_duplicate_inventory_does_not_hide_different_bytes(self):
        name = "example/Shared.class"
        report = self.check((name, b"one"), (name, b"two"), (name, b"two"))
        self.assertEqual(report["status"], "REVIEW_REQUIRED")
        self.assertEqual(report["differentClassPaths"], 1)
        self.assertEqual(len(report["duplicateClasses"][name]), 3)
        # If two modules supply this path, matching only one is not enough.
        self.classes[name] = [hashlib.sha256(v).hexdigest() for v in (b"one", b"two")]
        with self.assertRaisesRegex(ValueError, "project class"):
            self.check((name, b"two"), (name, b"two"))
        self.assertEqual(self.check((name, b"two"), (name, b"one"))["status"], "REVIEW_REQUIRED")

    def test_aliases_preserve_multiplicity_but_never_for_protected_entries(self):
        name = "example/Shared.class"
        raw = fixture([*self.entries.items(), (name, b"one"), (name, b"two"), (name, b"one")])
        a = inspect(io.BytesIO(alias(raw, name)), self.classes, self.critical)
        self.assertEqual(a["status"], "REVIEW_REQUIRED")
        self.assertEqual(a["zipLayout"]["reusedLocalOffsets"], 1)
        self.assertEqual(a["duplicateClasses"][name], [hashlib.sha256(x).hexdigest()
                                                       for x in (b"one", b"two", b"one")])
        for protected in (MANIFEST, "git.properties", MAIN, "org/tron/core/db/Manager.class"):
            with self.subTest(name=protected):
                raw = fixture([*self.entries.items(), (protected, self.entries[protected])])
                with self.assertRaisesRegex(ValueError, "duplicate protected"):
                    inspect(io.BytesIO(alias(raw, protected)), self.classes, self.critical)
