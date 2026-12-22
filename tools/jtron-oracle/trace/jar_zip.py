"""Bounded ZIP32 reader for the pinned Gradle FullNode archives, not an extractor.

Keep directory order and multiplicity. A shared offset is admissible only
when its central records agree byte for byte and the physical walk proves
that each occurrence has an identical complete local record at its ordinal.
Neither zipfile's overlap guard nor the archive is modified.
"""
from collections import Counter
import hashlib
import json
import stat
import struct
from typing import NamedTuple
import zlib


END = struct.Struct("<4s4H2IH")
CENTRAL = struct.Struct("<4s6H3I5H2I")
LOCAL = struct.Struct("<4s5H3I2H")
MAX_RECORDS = 65534  # No ZIP64 or spanning volumes.
MAX_ARCHIVE = 512 << 20
MAX_DIRECTORY = 16 << 20
MAX_ENTRY = 64 << 20  # Includes the ~46 MiB Linux native-library member.
MAX_EXPANDED = 1 << 30
MAX_NAME = 4096
CHUNK = 256 << 10
UTF8 = 0x800
STORED, DEFLATED = 0, 8


class _Header(NamedTuple):
    version: int
    flags: int
    method: int
    time: int
    date: int
    crc: int
    packed: int
    size: int
    name: bytes


class _Member(NamedTuple):
    offset: int
    data: int
    header: _Header
    name: str

    @property
    def end(self):
        return self.data + self.header.packed


def _length(src):
    end = src.seek(0, 2)
    if not END.size <= end <= MAX_ARCHIVE:
        raise ValueError("unsupported ZIP archive size")
    return end


def _read(src, length):
    result = src.read(length)
    if len(result) != length:
        raise ValueError("truncated ZIP record")
    return result


def jar_sha256(src):
    remaining = _length(src)
    src.seek(0)
    sha = hashlib.sha256()
    while remaining:
        block = _read(src, min(remaining, CHUNK))
        sha.update(block)
        remaining -= len(block)
    return sha.hexdigest()


def _central(src):
    end = _length(src) - END.size
    src.seek(end)
    sig, disk, area, nr, total, size, start, comment = END.unpack(_read(src, END.size))
    if (sig != b"PK\x05\x06" or disk or area or comment or nr != total
            or total > MAX_RECORDS or not total * CENTRAL.size <= size <= MAX_DIRECTORY
            or start + size != end):
        raise ValueError("unsupported or inconsistent ZIP end record")

    src.seek(start)
    offsets, records = [], {}
    for _ in range(total):
        if src.tell() + CENTRAL.size > end:
            raise ValueError("ZIP central header out of bounds")
        raw = _read(src, CENTRAL.size)
        (sig, made, ver, flags, method, time, date, crc, packed, full, nl, xl,
         cl, disk, _, attrs, offset) = CENTRAL.unpack(raw)
        if sig != b"PK\x01\x02" or xl or cl or disk or not (0 < nl <= MAX_NAME):
            raise ValueError("unsupported ZIP central header")
        if src.tell() + nl > end or offset + LOCAL.size > start:
            raise ValueError("ZIP central entry out of bounds")
        name = _read(src, nl)
        prior = records.get(offset)
        if prior is not None and prior[0] != raw + name:
            raise ValueError("conflicting ZIP metadata at shared local offset")
        # The readers must agree on whether a path is a regular file or a
        # directory. Reject POSIX special files even though we do not extract.
        kind = stat.S_IFMT(attrs >> 16)
        directory = name.endswith(b"/")
        if (made >> 8 not in (0, 3) or kind not in (0, stat.S_IFDIR if directory else stat.S_IFREG)
                or (attrs & 0x10 and not directory)):
            raise ValueError("unsupported ZIP entry type")
        records[offset] = (raw + name, _Header(ver, flags, method, time, date, crc, packed, full, name))
        offsets.append(offset)
    if src.tell() != end:
        raise ValueError("ZIP central directory length mismatch")
    return start, offsets, records


def _physical(src, limit):
    records = {}
    offset = 0
    while offset < limit:
        if offset + LOCAL.size > limit or len(records) >= MAX_RECORDS:
            raise ValueError("ZIP local header out of bounds")
        src.seek(offset)
        sig, ver, flags, method, time, date, crc, packed, size, nl, xl = LOCAL.unpack(_read(src, LOCAL.size))
        if (sig != b"PK\x03\x04" or xl or flags & ~UTF8 or not 10 <= ver <= 20
                or method not in (STORED, DEFLATED) or not 0 < nl <= MAX_NAME):
            raise ValueError("unsupported ZIP local header")
        if packed > MAX_ENTRY or size > MAX_ENTRY or (method == STORED and packed != size):
            raise ValueError("invalid or oversized ZIP entry size")
        data = offset + LOCAL.size + nl
        if data + packed > limit:
            raise ValueError("ZIP local record extends beyond data region")
        raw_name = _read(src, nl)
        name = raw_name.decode("utf-8" if flags & UTF8 else "ascii")
        if (any(p in ("", ".", "..") for p in name.removesuffix("/").split("/"))
                or "\\" in name or ":" in name or any(ord(c) < 32 or ord(c) == 127 for c in name)):
            raise ValueError("ambiguous ZIP path")
        if name.endswith("/") and size:
            raise ValueError("ZIP directory has contents")
        records[offset] = _Member(offset, data, _Header(ver, flags, method, time, date, crc, packed, size, raw_name), name)
        offset = data + packed
    return records


def _same_record(src, left, right):
    if left.header != right.header:
        return False
    # Supported local headers have no extra fields. With an equal header
    # and raw name, equality of the compressed slices proves record equality.
    for step in range(0, left.header.packed, CHUNK):
        size = min(left.header.packed - step, CHUNK)
        src.seek(left.data + step)
        a = _read(src, size)
        src.seek(right.data + step)
        if a != _read(src, size):
            return False
    return True


class JarArchive:
    def __init__(self, src):
        self._src = src
        limit, offsets, central = _central(src)
        physical = _physical(src, limit)
        refs = Counter(offsets)
        for offset, (_, metadata) in central.items():
            if offset not in physical:
                raise ValueError("ZIP reference is not a local record boundary (overlap or invalid offset)")
            if physical[offset].header != metadata:
                raise ValueError("ZIP local and central metadata differ")
        self.members = tuple(physical[offset] for offset in offsets)
        if (sum(m.header.size for m in self.members) > MAX_EXPANDED
                or sum(m.header.packed for m in self.members) > MAX_ARCHIVE):
            raise ValueError("ZIP aggregate size exceeds review budget")
        if len(physical) != len(offsets):
            raise ValueError("ZIP physical and central record counts differ")
        aliases = [(offset, physical[offset].name, count) for offset, count in sorted(refs.items()) if count > 1]
        if aliases:
            for ref, local in zip(self.members, physical.values()):
                if ref.offset != local.offset and not _same_record(src, ref, local):
                    raise ValueError("ambiguous ZIP physical/central record sequence")
        self.layout = {
            "centralRecords": len(offsets),
            "physicalRecords": len(physical),
            "reusedLocalOffsets": len(aliases),
            "excessReferences": len(offsets) - len(refs),
            "unreferencedLocalRecords": len(physical) - len(refs),
            "aliasIndexSHA256": hashlib.sha256(
                json.dumps(aliases, separators=(",", ":")).encode("ascii")
            ).hexdigest(),
        }

    def payload(self, member, *, retain_up_to=None):
        """Hash checked member bytes; only retain bounded protected/service entries."""
        hdr = member.header
        if retain_up_to is not None and hdr.size > retain_up_to:
            raise ValueError("oversized protected or service entry: " + member.name)
        out = None if retain_up_to is None else bytearray()
        self._src.seek(member.data)
        remaining, produced, crc = hdr.packed, 0, 0
        sha = hashlib.sha256()
        inflater = zlib.decompressobj(-zlib.MAX_WBITS) if hdr.method == DEFLATED else None
        pending = b""
        while remaining or pending or (inflater and not inflater.eof):
            if remaining and not pending:
                pending = _read(self._src, min(remaining, CHUNK))
                remaining -= len(pending)
            if inflater:
                if inflater.eof:
                    raise ValueError("trailing bytes after ZIP deflate stream: " + member.name)
                try:
                    block = inflater.decompress(pending, min(CHUNK, hdr.size - produced + 1))
                except zlib.error as exc:
                    raise ValueError("invalid ZIP deflate stream: " + member.name) from exc
                tail = inflater.unconsumed_tail
                if inflater.unused_data or (inflater.eof and (tail or remaining)):
                    raise ValueError("trailing bytes after ZIP deflate stream: " + member.name)
                if not inflater.eof and not block and len(tail) == len(pending):
                    raise ValueError("incomplete ZIP deflate stream: " + member.name)
                pending = tail
            else:
                block, pending = pending, b""
            produced += len(block)
            if produced > hdr.size:
                raise ValueError("ZIP uncompressed size mismatch: " + member.name)
            crc = zlib.crc32(block, crc)
            sha.update(block)
            if out is not None:
                out.extend(block)
        if produced != hdr.size or crc != hdr.crc:
            raise ValueError("ZIP size or CRC mismatch: " + member.name)
        return sha.hexdigest(), None if out is None else bytes(out)
