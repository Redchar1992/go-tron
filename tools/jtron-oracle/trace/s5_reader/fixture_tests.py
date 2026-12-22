"""Opt-in macOS rehearsal. Compiles only this reader and its memory-only test.

No S5 receipts are generated or staged here. This is not the G07 runner.
"""
import argparse
from copy import deepcopy
import hashlib
import io
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import warnings
import zipfile

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
import s5_resource_observations as v2


ROLES = ("control", "instrumented")
VALUE = "g12/fixture/zulu.txt"
CLASS = "g12/fixture/Label.class"
REPEAT = "g12/fixture/repeat.txt"
EMPTY = "g12/fixture/empty.txt"
MISSING = "g12/fixture/absent.txt"
ORDER = (VALUE, CLASS, REPEAT, EMPTY)  # not archive order, nor sorted
MEMBERS = (
    (CLASS, b"plain text, not a class\n"),
    (VALUE, b"candidate one\n"),
    (REPEAT, b"same candidate\n"),
    (VALUE, b"candidate two\n"),
    (EMPTY, b""),
    (REPEAT, b"same candidate\n"),
)
TIMEOUT = "/opt/homebrew/bin/timeout"
SMALL_VM = (
    "-Xms12m", "-Xmx128m", "-XX:ActiveProcessorCount=1", "-XX:+UseSerialGC",
    "-XX:-UsePerfData", "-Xshare:off",
)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def put(path, data):
    with path.open("xb") as f:
        f.write(data)


def archive(rows):
    out = io.BytesIO()
    with warnings.catch_warnings(), zipfile.ZipFile(out, "w") as z:
        warnings.filterwarnings("ignore", message="Duplicate name:.*", category=UserWarning)
        for name, payload in rows:
            z.writestr(zipfile.ZipInfo(name), payload)
    return out.getvalue()


def manifest(classes):
    out = b""
    for path in sorted(classes.iterdir()):
        blob = path.read_bytes()
        assert blob[:8] == bytes.fromhex("cafebabe00000034"), path.name
        out += f"{sha(blob)}  {path.name}\n".encode("ascii")
    assert (classes / "S5ResourceReader.class").is_file()
    return out


def inventory(paths, fixtures):
    targets = [{"path": name, "groups": ["fixture"], "roles": {}} for name in paths]
    for role, raw in fixtures.items():
        with zipfile.ZipFile(io.BytesIO(raw)) as z:
            for row in targets:
                matches = [i for i in z.infolist() if i.filename == row["path"]]
                row["roles"][role] = {"occurrences": [
                    {"occurrenceOrdinal": idx, "sha256": sha(z.read(info)), "uncompressedBytes": info.file_size}
                    for idx, info in enumerate(matches, 1)
                ]}
    return {"targets": targets}


def request(root, role, raw, classes_pin, order, inv_sha, source=None):
    # Synthetic projection only. In particular no approved entry, policy, guard or JDK tree.
    p = root / role
    return ("\n".join((
        "G07-RESOURCE-READ-V2", "mode=fixture", f"role={role}", f"planSHA256={sha(b'G12 local fixture only')}",
        f"inventorySHA256={inv_sha}", "entryReviewSHA256=-", f"archiveSHA256={sha(raw)}",
        f"archiveBytes={len(raw)}", "jdkTreeSHA256=-", "policySHA256=-", f"probeClassesSHA256={classes_pin}",
        "beforeLookupSHA256=-", f"workingDirectory={p}", f"launchClasspath={root / 'probe/classes'}",
        f"lookupFileURL={source or 'file:' + str(p / 'fixture.jar')}", f"queryCount={len(order)}", *order,
    )) + "\n").encode("ascii")


def profile(jdk, read_dirs, write_dir=None):
    # A disposable process sandbox for the local fixture, not the Linux runner/guard.
    bundle = jdk.parent.parent if jdk.parts[-2:] == ("Contents", "Home") else jdk
    subpaths = [bundle, *read_dirs, Path("/System/Library"), Path("/usr/lib"), Path("/usr/share/zoneinfo"),
                Path("/private/var/db/timezone"), Path("/System/Volumes/Preboot/Cryptexes/OS")]
    # Darwin's exec bootstrap opens the root directory vnode. A literal is
    # intentional: it must not allow any descendant contents.
    literals = ["/", "/dev/null", "/dev/random", "/dev/urandom", "/private/etc/localtime"]
    data = " ".join([*(f"(subpath {json.dumps(str(p))})" for p in subpaths),
                     *(f"(literal {json.dumps(p)})" for p in literals)])
    writes = "(deny file-write*)" if write_dir is None else \
        f"(deny file-write* (require-not (subpath {json.dumps(str(write_dir))})))"
    return f"(version 1)(allow default)(deny network*)(deny file-read-data (require-not (require-any {data}))){writes}"


class Rehearsal:
    def __init__(self, jdk, out, sandbox):
        self.jdk, self.out, self.sandbox = jdk, out, sandbox
        self.environment = {"PATH": "/usr/bin:/bin", "LC_ALL": "C", "HOME": str(sandbox), "TMPDIR": str(sandbox)}
        self.results = {}

    def run(self, name, cmd, cwd, packet=b"", read_dirs=(), writable=False, seconds=12,
            code=0, reason=None):
        argv = [TIMEOUT, "-k", "2", str(seconds), "/usr/bin/sandbox-exec", "-p",
                profile(self.jdk, read_dirs, self.sandbox if writable else None), *map(str, cmd)]
        p = subprocess.run(argv, cwd=cwd, input=packet, capture_output=True, env=self.environment, timeout=seconds+4)
        for suffix, data in (("stdout", p.stdout), ("stderr", p.stderr), ("code", f"{p.returncode}\n".encode())):
            put(self.out / f"{name}.{suffix}", data)
        assert p.returncode == code, (name, p.returncode, p.stdout[:2048].decode(errors="replace"),
                                      p.stderr[:2048].decode(errors="replace"))
        if reason is not None:
            assert not p.stdout and reason.encode() in p.stderr, (name, p.stdout, p.stderr)
        elif name != "java-version":
            assert not p.stderr, (name, p.stderr)
        self.results[name] = {"exit": p.returncode, "stdoutBytes": len(p.stdout),
                              "stderr": p.stderr.decode(errors="replace").strip(), "timeoutSeconds": seconds,
                              "argv": argv}
        print(f"{name}: exit={p.returncode}, stdout={len(p.stdout)} bytes"
              + (f", {p.stderr.decode().strip()}" if reason else ""), flush=True)
        return p.stdout

    def java(self, name, main, cp, cwd, **kwargs):
        return self.run(name, [self.jdk / "bin/java", *SMALL_VM, "-cp", cp, *main], cwd, **kwargs)

    def stage(self, label, raw):
        root = self.sandbox / label
        (root / "probe").mkdir(parents=True)
        shutil.copytree(self.sandbox / "compiled", root / "probe/classes")
        for role, bytes_ in raw.items():
            directory = root / role
            directory.mkdir()
            put(directory / "fixture.jar", bytes_)
        return root

    def fixture(self, label, root, role, header, *, argv_role=None, expected=None, cwd=None,
                cp=None, args=None, code=0, reason=None):
        cwd = cwd or root / role
        classes = root / "probe/classes"
        opts = args or ("fixture", argv_role or role, expected or sha(header))
        return self.java(label, ["S5ResourceReader", *opts], cp or classes, cwd,
                         packet=header + b"\n", read_dirs=(cwd, classes), code=code, reason=reason)

    def verify(self):
        source = self.sandbox / "src"
        classes, test_classes = self.sandbox / "compiled", self.sandbox / "test-classes"
        for directory in (source, classes, test_classes):
            directory.mkdir()
        for name in ("S5ResourceReader.java", "ReaderTests.java"):
            shutil.copyfile(HERE / name, source / name)
        self.run("java-version", [self.jdk / "bin/java", *SMALL_VM, "-version"], self.sandbox,
                 read_dirs=(self.sandbox,))
        compiler = [self.jdk / "bin/javac", *("-J" + arg for arg in SMALL_VM),
                    "--release", "8", "-proc:none", "-encoding", "US-ASCII"]
        self.run("javac-reader", [*compiler, "-d", classes, source / "S5ResourceReader.java"], self.sandbox,
                 read_dirs=(self.sandbox,), writable=True, seconds=20)
        reader_manifest = manifest(classes)
        class_pin = sha(reader_manifest)
        put(self.out / "reader-classfiles.sha256", reader_manifest)
        shutil.copytree(classes, self.out / "classes")
        self.run("javac-memory-tests", [*compiler, "-cp", classes, "-d", test_classes, source / "ReaderTests.java"],
                 self.sandbox, read_dirs=(self.sandbox,), writable=True, seconds=20)
        mem = self.java("memory-tests", ["ReaderTests"], str(classes) + ":" + str(test_classes), test_classes,
                        read_dirs=(classes, test_classes))
        mem_rows = [s.removeprefix(b"ORDERED ") for s in mem.splitlines() if s.startswith(b"ORDERED ")]
        assert len(mem_rows) == 1 and b"OPENS peer=0 wrongMember=0 fragment=0 mismatchedConnectionStreams=0" in mem
        row = json.loads(mem_rows[0])
        expected_alias = row["selected"]["url"].replace("/value.txt", "/%76alue.txt")
        assert [v["url"] for v in row["enumerated"]] == [row["selected"]["url"], expected_alias, row["selected"]["url"]]
        assert [v["sha256"] for v in row["enumerated"]] == [sha(b"abc")] * 3

        raw = archive(MEMBERS)
        original = dict.fromkeys(ROLES, raw)
        inv = inventory(ORDER, original)
        inv_sha = sha(json.dumps(inv, sort_keys=True).encode("ascii"))
        role_dir = self.stage("pair", original)
        parsed, checked = {}, {}

        def header(root, role, body=raw, order=ORDER, source_url=None):
            return request(root, role, body, class_pin, order, inv_sha, source_url)

        def read_role(blob, role, root):
            doc = json.loads(blob)
            assert set(doc) == {"schema", "role", "planSHA256", "entryReviewSHA256", "archiveSHA256",
                                "inventorySHA256", "view", "jdkTreeSHA256", "policySHA256", "probeClassesSHA256",
                                "queries", "footer"}
            assert doc["schema"] == "g12-fixture-resource-observation-v1" and doc["schema"] != v2.OUTPUT
            assert doc["entryReviewSHA256"] is doc["policySHA256"] is doc["jdkTreeSHA256"] is None
            origin = f"file:{root / role / 'fixture.jar'}"
            assert (doc["role"], doc["archiveSHA256"], doc["inventorySHA256"], doc["probeClassesSHA256"],
                    doc["view"]["workingDirectory"], doc["view"]["launchClasspath"],
                    doc["view"]["lookupClasspath"], doc["view"]["parent"]) == (
                role, sha(raw), inv_sha, class_pin, str(root / role), [str(root / "probe/classes")],
                [origin], v2.VIEW["parent"],
            )
            rec = []
            v2.record_queries(doc, inv, role, rec, origin)
            return doc, rec

        for role in ROLES:
            blob = self.fixture("fixture-" + role, role_dir, role, header(role_dir, role))
            parsed[role], checked[role] = read_role(blob, role, role_dir)
            assert all(item["count"] == 1 for item in checked[role])
            assert [item["staticOccurrenceCount"] for item in checked[role]] == [2, 1, 2, 1]
            assert checked[role][2]["selected"]["possibleStaticOrdinals"] == [1, 2]
        v2.compare(*[checked[r] for r in ROLES])

        for role in ROLES:
            self.fixture("missing-" + role, role_dir, role, header(role_dir, role, order=(*ORDER, MISSING)),
                         code=1, reason="query " + MISSING + " getResource: missing resource")

        same = header(role_dir, "control")
        self.fixture("wrong-path-order", role_dir, "control", header(role_dir, "control", order=ORDER[::-1]),
                     expected=sha(same), code=1, reason="request SHA-256 mismatch")
        self.fixture("wrong-role", role_dir, "control", same, argv_role="instrumented", code=1,
                     reason="request mode or role mismatch")
        self.fixture("wrong-cwd", role_dir, "control", same, cwd=role_dir / "instrumented", code=1,
                     reason="working directory does not match the role")
        self.fixture("extra-classpath", role_dir, "control", same,
                     cp=str(role_dir / "probe/classes") + ":" + str(role_dir / "control"), code=1,
                     reason="launch classpath or reader code source does not match")
        self.fixture("wrong-classes-pin", role_dir, "control", same.replace(class_pin.encode(), b"1" * 64),
                     code=1, reason="probe classes SHA-256 mismatch")
        self.fixture("same-bytes-peer-source", role_dir, "control",
                     header(role_dir, "control", source_url=f"file:{role_dir / 'instrumented/fixture.jar'}"),
                     code=1, reason="lookup not the role's fixture.jar")
        self.fixture("no-before-lookup-pin", role_dir, "control", same, args=("reviewed", "control", sha(same)),
                     code=1, reason="missing independent before-lookup guard pin")
        self.fixture("no-guard-bytes", role_dir, "control", same, args=("reviewed", "control", sha(same), "0" * 64),
                     code=1, reason="missing or mismatched independently pinned guard bytes")

        big = "g12/fixture/oversize.txt"
        big_raw = archive((*MEMBERS, (big, b"x" * 1025)))
        big_root = self.stage("big", {"control": big_raw})
        self.fixture("resource-limit", big_root, "control", header(big_root, "control", body=big_raw, order=(big,)),
                     code=1, reason="query " + big + " getResource: resource byte limit")
        mutated = raw.replace(b"candidate one\n", b"candidate new\n", 1)
        assert len(mutated) == len(raw) and sha(mutated) != sha(raw)
        change_root = self.stage("changed", {"control": mutated})
        self.fixture("changed-archive", change_root, "control", header(change_root, "control"),
                     code=1, reason="before lookup: archive SHA-256 or size mismatch")
        truncated = raw[:-12]
        cut_root = self.stage("truncated", {"control": truncated})
        self.fixture("truncated-archive", cut_root, "control", header(cut_root, "control", body=truncated),
                     code=1, reason="ZipException")
        recovery = self.stage("recovery", {"control": raw})
        _, recovered = read_role(self.fixture("restored-fresh", recovery, "control", header(recovery, "control")),
                                 "control", recovery)
        v2.compare(checked["control"], recovered)
        print("independent v2 record_queries: 4/4 each role; fresh recovery equal", flush=True)

        comparisons = []

        def expect_difference(field, fn, *args, slot=None):
            try:
                fn(*args)
            except v2.Difference as e:
                assert e.detail["field"] == field, e.detail
                assert slot is None or e.detail.get("slot") == slot, e.detail
                comparisons.append(e.detail)
            else:
                raise AssertionError(f"accepted invalid observation: {field}")

        origin = f"file:{role_dir / 'control/fixture.jar'}"
        swapped = deepcopy(parsed["control"])
        swapped["queries"].reverse()
        expect_difference("query order", v2.record_queries, swapped, inv, "control", [], origin)
        no_footer = deepcopy(parsed["control"])
        no_footer.pop("footer")
        expect_difference("completion footer", v2.record_queries, no_footer, inv, "control", [], origin)
        broken = (self.out / "fixture-control.stdout").read_bytes()[:-20]
        try:
            json.loads(broken)
        except json.JSONDecodeError:
            comparisons.append({"field": "truncated JSON", "result": "rejected"})
        else:
            raise AssertionError("accepted truncated stdout")
        synthetic_path = row["path"]
        old = {"queries": [row], "footer": {"queryCount": 1, "complete": True}}
        order_inv = {"targets": [{"path": synthetic_path, "groups": ["memory"],
                                  "roles": {"control": {"occurrences": [{"occurrenceOrdinal": 1,
                                      "sha256": sha(b"abc"), "uncompressedBytes": 3}]}}}]}
        old_values, new_values = [], []
        v2.record_queries(old, order_inv, "control", old_values, row["selected"]["jarFileURL"])
        changed_order = deepcopy(old)
        line = changed_order["queries"][0]["enumerated"]
        line[1], line[2] = line[2], line[1]
        v2.record_queries(changed_order, order_inv, "control", new_values, row["selected"]["jarFileURL"])
        expect_difference("ordered enumeration", v2.compare, old_values, new_values, slot=2)
        return {"scope": "synthetic local fixtures only", "runtimeVerified": False, "readerClassesSHA256": class_pin,
                "queryOrder": list(ORDER), "observationQueriesValidated": {r: len(checked[r]) for r in ROLES},
                "originalArchiveQueries": dict.fromkeys(ROLES, 0), "independentRejections": comparisons,
                "normalSelections": {r: [{"path": x["path"], "staticOccurrences": x["staticOccurrenceCount"],
                                          "selectedStaticCandidates": x["selected"]["possibleStaticOrdinals"],
                                          "bytes": x["selected"]["bytes"], "sha256": x["selected"]["sha256"],
                                          "enumeratedURLs": x["count"]} for x in checked[r]] for r in ROLES},
                "freshRecoveryMatched": True, "commands": self.results}


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--jdk", type=Path, required=True, help="existing local JDK with javac --release 8")
    p.add_argument("--out", type=Path, required=True, help="new evidence directory, under the project .cache")
    a = p.parse_args()
    repo = HERE.parents[3]
    out = a.out.absolute()
    cache = repo / ".cache"
    if sys.platform != "darwin" or out.parent != cache.resolve() or out.exists():
        p.error("requires macOS and a new evidence directory directly under this repository's .cache")
    out.mkdir(mode=0o700)
    with tempfile.TemporaryDirectory(prefix="scratch.", dir=out) as temp:
        # Only this owned test tree is cleaned. Evidence and class manifests stay in --out.
        rehearsal = Rehearsal(a.jdk.resolve(strict=True), out, Path(temp))
        result = rehearsal.verify()
    put(out / "fixture-verification.json", (json.dumps(result, indent=2, sort_keys=True) + "\n").encode("ascii"))


if __name__ == "__main__":
    main()
