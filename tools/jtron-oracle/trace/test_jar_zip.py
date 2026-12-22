"""Small offline fixtures for ZIP layout, not executable inputs."""
import hashlib
import io
import struct
import unittest
from unittest.mock import patch
import warnings
import zipfile

import jar_zip
from jar_zip import JarArchive


def fixture(entries, compression=zipfile.ZIP_STORED):
    target = io.BytesIO()
    with zipfile.ZipFile(target, "w", compression) as archive, warnings.catch_warnings():
        warnings.filterwarnings("ignore", "Duplicate name:", UserWarning)
        for name, body in entries:
            archive.writestr(zipfile.ZipInfo(name), body, compress_type=compression)
    return target.getvalue()


def directory(raw):
    with zipfile.ZipFile(io.BytesIO(raw)) as archive:
        pos = archive.start_dir
        for item in archive.infolist():
            yield item.filename, item.header_offset, pos
            pos += 46 + sum(struct.unpack_from("<HHH", raw, pos + 28))


def alias(raw, name):
    """Model the Gradle text-probe layout: last occurrence shares the first offset."""
    matches = [(off, record) for path, off, record in directory(raw) if path == name]
    buf = bytearray(raw)
    struct.pack_into("<I", buf, matches[-1][1] + 42, matches[0][0])
    return buf


class ZipLayoutTests(unittest.TestCase):
    def test_gradle_shape_keeps_each_occurrence_in_order(self):
        items = [("plain.txt", b"one"), ("other.txt", b"x"), ("plain.txt", b"two"), ("plain.txt", b"one")]
        raw = fixture(items, zipfile.ZIP_DEFLATED)
        a = JarArchive(io.BytesIO(alias(raw, "plain.txt")))
        self.assertEqual(a.layout["reusedLocalOffsets"], 1)
        self.assertEqual(a.layout["excessReferences"], 1)
        self.assertEqual(a.layout["unreferencedLocalRecords"], 1)
        self.assertEqual(a.layout["centralRecords"], 4)
        self.assertEqual(a.layout["physicalRecords"], 4)
        self.assertEqual([(m.name, a.payload(m, retain_up_to=16)[1]) for m in a.members], items)

    def test_normal_reordered_central_directory_is_not_an_alias(self):
        raw = fixture([("a.txt", b"a"), ("b.txt", b"b")])
        (_, _, first), (_, _, second) = directory(raw)
        end = len(raw) - 22
        reordered = raw[:first] + raw[second:end] + raw[first:second] + raw[end:]
        a = JarArchive(io.BytesIO(reordered))
        self.assertEqual(a.layout["reusedLocalOffsets"], 0)
        self.assertEqual([m.name for m in a.members], ["b.txt", "a.txt"])
        self.assertEqual([a.payload(m, retain_up_to=16)[1] for m in a.members], [b"b", b"a"])

    def test_partial_overlap_and_out_of_range_references_fail(self):
        raw = fixture([("a.txt", b"a"), ("b.txt", b"b")])
        (_, start, central), *_ = directory(raw)
        for offset, error in ((start + 1, "record boundary"), (central, "out of bounds")):
            with self.subTest(offset=offset):
                buf = bytearray(raw)
                struct.pack_into("<I", buf, central + 42, offset)
                with self.assertRaisesRegex(ValueError, error):
                    JarArchive(io.BytesIO(buf))

    def test_local_payload_cannot_extend_into_directory(self):
        raw = bytearray(fixture([("a.txt", b"a")]))
        _, off, cen = next(directory(raw))
        for at in (off + 18, cen + 20):
            struct.pack_into("<II", raw, at, 2, 2)
        with self.assertRaisesRegex(ValueError, "beyond data region"):
            JarArchive(io.BytesIO(raw))

    def test_alias_metadata_must_agree_in_full(self):
        raw = fixture([("a.txt", b"a"), ("a.txt", b"a")])
        (_, _, _), (_, _, last) = directory(raw)
        for field in (12, 16, 38):  # time, CRC, supported file-mode bits
            with self.subTest(field=field):
                buf = alias(raw, "a.txt")
                buf[last + field] ^= 1
                with self.assertRaisesRegex(ValueError, "conflicting ZIP metadata"):
                    JarArchive(io.BytesIO(buf))
        buf = alias(raw, "a.txt")
        buf[last + 46] = ord("b")
        with self.assertRaisesRegex(ValueError, "conflicting ZIP metadata"):
            JarArchive(io.BytesIO(buf))

    def test_alias_cannot_hide_different_physical_bytes(self):
        raw = fixture([("a.txt", b"a"), ("a.txt", b"a")])
        (_, _, _), (_, local, _) = directory(raw)
        buf = alias(raw, "a.txt")
        buf[local + 30 + len("a.txt")] = ord("b")
        with self.assertRaisesRegex(ValueError, "physical/central record sequence"):
            JarArchive(io.BytesIO(buf))

    def test_alias_without_matching_physical_occurrence_fails(self):
        raw = fixture([("a.txt", b"a")])
        _, _, start = next(directory(raw))
        end = len(raw) - 22
        closing = bytearray(raw[end:])
        struct.pack_into("<HHI", closing, 8, 2, 2, (end - start) * 2)
        with self.assertRaisesRegex(ValueError, "physical and central record counts"):
            JarArchive(io.BytesIO(raw[:end] + raw[start:end] + closing))

    def test_non_alias_local_mismatch_or_unsupported_field_fails(self):
        raw = fixture([("a.txt", b"a")])
        _, local, _ = next(directory(raw))
        crc = bytearray(raw)
        crc[local + 14] ^= 1
        with self.assertRaisesRegex(ValueError, "local and central metadata differ"):
            JarArchive(io.BytesIO(crc))
        flags = bytearray(raw)
        flags[local + 6] |= 8   # Data descriptors are not part of the Gradle format checked here.
        with self.assertRaisesRegex(ValueError, "unsupported ZIP local header"):
            JarArchive(io.BytesIO(flags))

    def test_crc_validated_even_when_local_and_central_agree(self):
        raw = bytearray(fixture([("a.txt", b"a")]))
        _, local, _ = next(directory(raw))
        raw[local + 30 + len("a.txt")] = ord("b")
        a = JarArchive(io.BytesIO(raw))
        with self.assertRaisesRegex(ValueError, "size or CRC mismatch"):
            a.payload(a.members[0])

    def test_deflate_size_is_exact_and_output_remains_chunked(self):
        body = b"small regular text member\n"
        raw = fixture([("a.txt", body)], zipfile.ZIP_DEFLATED)
        with patch.object(jar_zip, "CHUNK", 7):
            a = JarArchive(io.BytesIO(raw))
            self.assertEqual(a.payload(a.members[0]), (hashlib.sha256(body).hexdigest(), None))
        _, loc, cen = next(directory(raw))
        for size in (len(body) - 1, len(body) + 1):
            with self.subTest(size=size):
                buf = bytearray(raw)
                struct.pack_into("<I", buf, loc + 22, size)
                struct.pack_into("<I", buf, cen + 24, size)
                a = JarArchive(io.BytesIO(buf))
                with self.assertRaisesRegex(ValueError, "size mismatch|size or CRC mismatch"):
                    a.payload(a.members[0])

    def test_deflate_stream_cannot_be_truncated_or_have_trailing_data(self):
        raw = fixture([("a.txt", b"small text")], zipfile.ZIP_DEFLATED)
        _, local, directory_start = next(directory(raw))
        (old_packed,) = struct.unpack_from("<I", raw, local + 18)
        for tweak, error in ((-1, "incomplete"), (1, "trailing")):
            with self.subTest(tweak=tweak):
                prefix = raw[:directory_start - 1] if tweak < 0 else raw[:directory_start] + b"\0"
                buf = bytearray(prefix + raw[directory_start:])
                struct.pack_into("<I", buf, local + 18, old_packed + tweak)
                struct.pack_into("<I", buf, len(prefix) + 20, old_packed + tweak)
                struct.pack_into("<I", buf, len(buf) - 22 + 16, len(prefix))
                a = JarArchive(io.BytesIO(buf))
                with self.assertRaisesRegex(ValueError, error):
                    a.payload(a.members[0])

    def test_aggregate_and_retained_size_limits_apply_to_occurrences(self):
        raw = alias(fixture([("a.txt", b"abcd"), ("a.txt", b"abcd")]), "a.txt")
        with patch.object(jar_zip, "MAX_EXPANDED", 7):
            with self.assertRaisesRegex(ValueError, "aggregate size"):
                JarArchive(io.BytesIO(raw))
        a = JarArchive(io.BytesIO(raw))
        with self.assertRaisesRegex(ValueError, "oversized protected or service"):
            a.payload(a.members[0], retain_up_to=3)
