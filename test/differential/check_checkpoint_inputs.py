"""Offline G0 input inventory. Native state is read only by gotron."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import stat
import subprocess
import tempfile

from checkpoint_bundle import MissingScanInput, bundle_paths, bundle_target, scan_review, verify_bundle
from checkpoint_target import FIXTURE, GENESIS, ROOT, SHA256, TIPS, check, decode, load_target, require

ENV = dict(os.environ, GOPROXY="off", GOMAXPROCS="2", GOMEMLIMIT="512MiB")
ERRORS = (OSError, EOFError, RuntimeError, ValueError, TypeError, KeyError, IndexError, AttributeError, subprocess.SubprocessError)


class GotronIdentityError(ValueError):
    def __init__(self, boundary, reason, expected=None, observed=None):
        super().__init__(f"gotron identity {boundary}: {reason}")
        self.detail = {"boundary": boundary}
        if expected is not None:
            self.detail["expectedSHA256"] = expected
        if observed is not None:
            self.detail["observedSHA256"] = observed


def gotron_sha256(binary, boundary, expected=None):
    """Read the regular build output without following a substituted leaf link."""
    def identity(st):
        return st.st_dev, st.st_ino, st.st_mode, st.st_size, st.st_mtime_ns, st.st_ctime_ns

    path = Path(binary)
    try:
        check(path.is_absolute(), "expected an absolute gotron path (no PATH lookup)")
        # NONBLOCK avoids waiting for a writer if the build output is replaced
        # with a FIFO. Only read a regular file, and reject changes during hashing.
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as stream:
            initial = os.fstat(stream.fileno())
            check(stat.S_ISREG(initial.st_mode), "expected a regular gotron file")
            sha = hashlib.sha256()
            for chunk in iter(lambda: stream.read(1 << 20), b""):
                sha.update(chunk)
            check(identity(initial) == identity(os.fstat(stream.fileno())) == identity(path.lstat()),
                  "gotron file changed while reading its SHA-256")
        return sha.hexdigest()
    except (OSError, ValueError) as exc:
        raise GotronIdentityError(boundary, str(exc), expected) from exc


def verify_gotron(binary, pin, boundary):
    if not isinstance(pin, str) or not SHA256.fullmatch(pin):
        raise GotronIdentityError(boundary, "missing or invalid build SHA-256")
    observed = gotron_sha256(binary, boundary, pin)
    if observed != pin:
        raise GotronIdentityError(boundary, "gotron binary changed since build", pin, observed)


def run_gotron(argv, pin, **kwargs):
    # These are boundary checks, not an atomic hash-and-exec guarantee.
    binary = argv[0]
    verify_gotron(binary, pin, "before")
    try:
        completed = subprocess.run(argv, **kwargs)
    except (OSError, subprocess.SubprocessError) as process_error:
        try:
            verify_gotron(binary, pin, "after")
        except GotronIdentityError as exc:
            exc.detail["processError"] = str(process_error)
            raise exc from process_error
        raise
    try:
        verify_gotron(binary, pin, "after")
    except GotronIdentityError as exc:
        exc.detail["processExitCode"] = completed.returncode
        # Replay streams are kept in OUT. For captured preflight/reopen
        # output, keep diagnostic evidence without treating it as a probe.
        if completed.stdout is not None:
            exc.detail["unverifiedStdoutSHA256"] = hashlib.sha256(completed.stdout).hexdigest()
        if completed.stderr:
            exc.detail["stderrPrefix"] = completed.stderr[:2048].decode(errors="replace")
        raise
    return completed


def paths(parent, child, out, strict):
    missing = [key for key, value in (("PARENT", parent), ("CHILD", child))
               if not value or not Path(value).exists()]
    if strict and not out:
        missing.append("OUT")
    if missing:
        raise FileNotFoundError("missing required input: " + ", ".join(missing))
    parent, child = Path(parent).resolve(strict=True), Path(child).resolve(strict=True)
    check(not parent.samefile(child) and parent not in child.parents and child not in parent.parents,
          "PARENT and CHILD must be separate sources")
    if not out:
        return parent, child, None
    dest = Path(out)
    check(not dest.is_symlink() and not dest.exists(), "OUT must be new")
    base = dest.parent.resolve(strict=True)
    check(base.is_dir(), "OUT parent is not a directory")
    # Check identities as well as resolved paths on case-insensitive filesystems.
    for source in (parent, child):
        check(not any(source.samefile(d) for d in (base, *base.parents)),
              "OUT must be outside both inputs")
    return parent, child, base / dest.name


def command(binary, parent, child, out, target=None):
    target = target or load_target()
    args = [binary, "--contract-replay", target.fixture, "--contract-target-sha256", target.pin,
            "--contract-checkpoint", parent,
            "--contract-post-checkpoint", child]
    if out is not None:
        args += ["--contract-export-readset", out]
    return args


def check_inventory(probe, target=None):
    target = target or load_target()
    data = target.manifest
    require(probe, network="mainnet", genesisID=GENESIS, targetSHA256=target.pin,
            receiptOracle=data["receiptOracle"], recentSHA256=data["recentSHA256"], evidenceGaps=target.gaps)
    if "fixtureSHA256" in probe:
        require(probe, fixtureSHA256=data["fixtureSHA256"])
    if target.recipe_pin:
        require(probe, recipeSHA256=target.recipe_pin)
    for role, tip in target.tips.items():
        source = probe[role]
        require(source, stateTip=tip)
        check(source["format"] in ("readset", "leveldb"), f"{role}: unknown format")
        check(SHA256.fullmatch(source["observedSHA256"]), f"{role}: no observed digest")
        if source["format"] == "readset":
            check(SHA256.fullmatch(source["readSetSHA256"]), f"{role}: missing read-set digest")
        for field in ("points", "witnesses"):
            check(type(source[field]) is int and source[field] > 0, f"{role}: invalid {field}")
    permissions = probe["transactionPermissions"]
    require(permissions, **data["transactionPermissions"])
    check(type(permissions["totalSignNum"]) is int and permissions["totalSignNum"] >= 2 and
          type(permissions["duplicateByAddress"]) is bool, "incomplete permission policy")
    if target.historical:
        require(permissions, transactions=556, signatures=563, active=113, multisigned=7)
        require(probe["receiptOracle"], transactions=556, vmResults=208,
                outcomes={"SUCCESS": 201, "OUT_OF_ENERGY": 7})


def prepare(args, strict):
    directory, pin = getattr(args, "bundle", None), getattr(args, "bundle_sha256", None)
    path, target_pin = getattr(args, "target", None), getattr(args, "target_sha256", None)
    fixture = getattr(args, "fixture", None)
    if directory is not None or pin is not None:
        check(directory and pin, "supply --bundle and --bundle-sha256 together")
        target = bundle_target(directory, pin, target_pin, path, fixture)
    else:
        target = load_target(path, target_pin, fixture)
        if target.recipe_pin:
            return {"status": "BLOCKED", "stage": "bundle", "reason": "missing verified bundle inputs",
                    **target.identity}
    try:
        parent, child, out = paths(args.parent, args.child, args.out, strict is not None)
        review = scan_review(args)
    except FileNotFoundError as exc:
        return {"status": "BLOCKED", "stage": "inputs", "reason": str(exc), "requiredTips": target.tips,
                **target.identity}
    with tempfile.TemporaryDirectory(prefix="gotron-probe-") as tmp:
        evidence = None
        if directory:
            try:
                frozen = bundle_paths(target, parent, child, out, review)
                verifier = Path(tmp) / "checkpoint-capture"
                subprocess.run(["go", "build", "-mod=readonly", "-p=1", "-o", verifier,
                                "./tools/checkpoint-capture"], cwd=ROOT, env=ENV, check=True, timeout=180)
                evidence = verify_bundle(verifier, target, frozen, pin, ENV, review)
                revision = os.environ.get("JAVA_TRON_REVISION")
                check(not revision or revision == evidence.identity["javaRevision"],
                      "declared Java revision differs from verified trace")
            except MissingScanInput as exc:
                return {"status": "BLOCKED", "stage": "bundle", "reason": str(exc), **target.identity}
            except ERRORS as exc:
                return {"status": "FAIL", "stage": "bundle", "reason": str(exc), **target.identity}
        binary = Path(tmp) / "gotron"
        subprocess.run(["go", "build", "-mod=readonly", "-p=1", "-o", binary, "./cmd/gotron"],
                       cwd=ROOT, env=ENV, check=True, timeout=180)
        # Validate the root OUT before any report files are created. This flag
        # on a preflight is only a path check, never permission to export.
        pin_from_build = None
        try:
            pin_from_build = gotron_sha256(binary, "anchor")
            result = run_gotron(command(binary, parent, child, out, target) + ["--contract-preflight"],
                               pin_from_build, env=ENV, capture_output=True, timeout=180)
        except GotronIdentityError as exc:
            failed = {"status": "FAIL", "stage": "preflight", "reason": str(exc),
                      "gotronIdentityFailure": exc.detail, **target.identity}
            if pin_from_build is not None:
                failed["gotronSHA256"] = pin_from_build
            if "processExitCode" in exc.detail:
                failed["exitCode"] = exc.detail["processExitCode"]
            return failed
        probe = decode(result.stdout) if result.stdout else {}
        if result.returncode:
            return {"status": "FAIL", "stage": "preflight", "exitCode": result.returncode,
                    "reason": result.stderr.decode(errors="replace").strip(), "probe": probe, **target.identity}
        try:
            check_inventory(probe, target)
            if evidence:
                evidence.check_pair()
                for role in target.tips:
                    require(probe[role], format="leveldb")
                require(probe, transactionPermissions=evidence.permissions)
                probe["bundle"] = evidence.identity
        except ERRORS as exc:
            return {"status": "FAIL", "stage": "preflight", "reason": str(exc), "probe": probe, **target.identity}
        probe["fixtureSHA256"] = target.manifest["fixtureSHA256"]
        probe["gotronSHA256"] = pin_from_build
        # Source revisions are supplied by the backup operator, not inferred
        # from a matching block ID or the local Go repository.
        probe["declaredVersions"] = {key: os.environ.get(key) for key in
                                     ("JAVA_TRON_REVISION", "CHECKPOINT_EXPORTER_REVISION")}
        if strict is None:
            return {"status": "PREFLIGHT_OK", "stage": "preflight", "probe": probe, **target.identity}
        replay = command(binary, parent, child, out / "inputs", target)
        if evidence:
            return strict(replay, out, probe, target, evidence)
        return strict(replay, out, probe, target)


def main(strict=None):
    parser = argparse.ArgumentParser(description="Offline mainnet (default #86495208) " +
                                     ("strict differential gate" if strict else "checkpoint preflight"),
                                     allow_abbrev=False)
    for arg in ("target", "target-sha256", "fixture", "bundle", "bundle-sha256",
                "scan-dir", "scan-archive", "scan-report-sha256"):
        env = "CHECKPOINT_" + arg.upper().replace("-", "_")
        parser.add_argument("--" + arg, default=os.environ.get(env), help=f"defaults to {env}")
    for arg in ("parent", "child", "out"):
        parser.add_argument("--" + arg, default=os.environ.get(arg.upper()), help=f"defaults to {arg.upper()}")
    args = parser.parse_args()
    try:
        result = prepare(args, strict)
    except ERRORS as exc:
        result = {"status": "FAIL", "stage": "inputs", "reason": str(exc)}
    print(json.dumps(result, sort_keys=True))
    return {"PASS": 0, "PREFLIGHT_OK": 0, "FAIL": 1, "BLOCKED": 2}[result["status"]]


if __name__ == "__main__":
    raise SystemExit(main())
