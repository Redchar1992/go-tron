"""Bind G0.5-06 verification to the inputs of a fresh, offline Go replay."""
from dataclasses import dataclass
from pathlib import Path
import subprocess

from checkpoint_target import SHA256, check, decode, digest, load_target, require


class MissingScanInput(FileNotFoundError):
    """A requested scan review must never fall back to bundle-only verification."""


@dataclass(frozen=True)
class ScanReview:
    directory: Path
    archive: Path
    pin: str


def scan_review(args):
    directory, archive, pin = (getattr(args, name, None) for name in
                               ("scan_dir", "scan_archive", "scan_report_sha256"))
    if directory is None and archive is None and pin is None:
        return None
    check(getattr(args, "bundle", None), "scan review requires a fixture bundle")
    if not directory or not archive or not pin:
        raise MissingScanInput("supply --scan-dir, --scan-archive and --scan-report-sha256 together")
    check(SHA256.fullmatch(pin), "invalid scan report SHA-256")
    for path in (Path(directory), Path(archive)):
        if not path.exists():
            raise MissingScanInput(f"missing scan input: {path}")
        check(path.is_dir() and not path.is_symlink(), f"expected a real scan directory: {path}")
    return ScanReview(Path(directory).resolve(strict=True), Path(archive).resolve(strict=True), pin)


@dataclass(frozen=True)
class Bundle:
    identity: dict
    expected: list
    manifest: bytes
    permissions: dict
    frozen: Path
    snapshot: tuple

    def check_pair(self):
        check(pair_identity(self.frozen) == self.snapshot, "frozen pair changed between verification and replay")


def pair_identity(frozen):
    # A verifier process cannot hold directory handles for the later Go
    # process. Detect directory/manifest substitution across that boundary.
    # This does not replace the verifier's physical hashes or a cold mount.
    result = []
    for path in (frozen, frozen/"parent", frozen/"child", frozen/"manifest.json"):
        st = path.lstat()
        result.append((st.st_dev, st.st_ino, st.st_ctime_ns, st.st_mtime_ns))
    return tuple(result)


def bundle_target(directory, pin, target_pin, target_path=None, fixture_path=None):
    check(pin and SHA256.fullmatch(pin) and target_pin and SHA256.fullmatch(target_pin),
          "bundle mode requires separate bundle and target SHA-256 pins")
    path = Path(directory)
    check(path.is_dir() and not path.is_symlink(), "expected a real fixture bundle directory")
    path = path.resolve(strict=True)
    for supplied, name in ((target_path, "target.json"), (fixture_path, "block.json")):
        file = path / name
        check(file.is_file() and not file.is_symlink(), f"missing regular bundled {name}")
        if supplied is not None:
            provided = Path(supplied)
            check(not provided.is_symlink() and provided.resolve(strict=True) == file, f"foreign {name} in bundle mode")
    target = load_target(path / "target.json", target_pin, path / "block.json")
    check(not target.historical and target.recipe_pin, "bundle requires a recipe-bound mainnet-v1 target")
    return target


def bundle_paths(target, parent, child, out, review=None):
    frozen = parent.parent
    check(frozen.name == "frozen" and parent == frozen / "parent" and child == frozen / "child"
          and parent.is_dir() and child.is_dir(), "bundle requires one original frozen/parent and frozen/child pair")
    if out is not None:
        protected = [frozen, target.fixture.parent]
        if review:
            protected.extend((review.directory, review.archive))
        for source in protected:
            check(not any(source.samefile(d) for d in out.parents), "OUT must be outside all bundle and scan inputs")
    return frozen


def java_row(tx, info):
    # verify-bundle has decoded the exact TransactionInfo protobuf and
    # compared all these HTTP projections to it. Use the Java sidecar,
    # NOT a zero or HTTP default, for both Energy measurements and writes.
    r = info["receipt"]
    check(len(info["contractResult"]) == 1, "missing Java/HTTP return")
    logs = [dict(address=log["address"], topics=log.get("topics", []), data=log.get("data", ""))
            for log in info.get("log", [])]
    row = {key: tx[key] for key in ("index", "txID", "state", "owner", "netPayer", "origin",
                                    "energyTotal", "energyPenalty", "multiSignFee", "memoFee",
                                    "actuatorFee", "writes")}
    row.update(result=r.get("result", ""), contractAddress=info.get("contract_address", ""),
               logs=logs, netUsage=r.get("net_usage", 0), netFee=r.get("net_fee", 0),
               energyUsage=r.get("energy_usage", 0), originEnergyUsage=r.get("origin_energy_usage", 0),
               energyFee=r.get("energy_fee", 0), totalFee=info.get("fee", 0))
    row["return"] = info["contractResult"][0]
    return row


def verify_bundle(binary, target, frozen, pin, env, review=None):
    """Never accept a caller's verification receipt or a portable probe."""
    directory = target.fixture.parent
    snapshot = pair_identity(frozen)
    argv = [binary, "-verify-bundle", directory, "-handoff", frozen, "-expect-sha256", pin, "-timeout", "12h"]
    if review:
        argv.extend(["-verify-scan", review.directory, "-scan-archive", review.archive,
                     "-scan-report-sha256", review.pin])
    result = subprocess.run(argv, env=env, capture_output=True, timeout=12 * 3600 + 30)
    if review and result.returncode == 2 and result.stdout:
        blocked = decode(result.stdout)
        require(blocked, status="BLOCKED")
        raise MissingScanInput(blocked["reason"])
    check(result.returncode == 0, "bundle verification failed: " +
          (result.stderr or result.stdout).decode(errors="replace").strip())
    verified = decode(result.stdout)
    require(verified, status="BUNDLE_VERIFIED", bundleSHA256=pin, targetSHA256=target.pin,
            childID=target.tips["child"]["blockID"], files=13)
    raw = (directory / "bundle.json").read_bytes()
    check(digest(raw) == pin, "bundle manifest changed after verification")
    manifest = decode(raw)
    require(manifest, schemaVersion=1, network="mainnet", recipeSHA256=target.recipe_pin, targetSHA256=target.pin,
            parentID=target.tips["parent"]["blockID"], childID=target.tips["child"]["blockID"])

    def read(name):
        data = (directory / name).read_bytes()
        require(manifest["files"][name], bytes=len(data), sha256=digest(data))
        return decode(data)

    trace, handoff, receipts = read("trace.json"), read("handoff.json"), read("receipts.json")
    require(manifest["files"]["receipts.json"], sha256=target.manifest["receiptArchiveSHA256"])
    require(handoff, status="HANDOFF_OK", parentDatabase=manifest["parentDatabase"],
            childDatabase=manifest["childDatabase"])
    require(handoff["plan"], parent=target.tips["parent"], child=target.tips["child"],
            traceRevision=trace["revision"], traceHookSHA256=trace["hookSHA256"])
    require(trace, blockID=manifest["childID"], parentID=manifest["parentID"],
            number=target.tips["child"]["number"], timestamp=target.tips["child"]["timestamp"])
    ids = target.manifest["txIDs"]
    trace_pin = manifest["files"]["trace.json"]["sha256"]
    require(handoff["javaTrace"], sha256=trace_pin, transactions=len(ids))
    check(len(receipts) == len(trace["transactions"]) == len(ids), "incomplete trace or receipt coverage")
    expected = []
    for i, (txid, tx, info) in enumerate(zip(ids, trace["transactions"], receipts)):
        require(tx, index=i, txID=txid)
        require(info, id=txid)
        expected.append(java_row(tx, info))

    identity = dict(bundleSHA256=pin, recipeSHA256=target.recipe_pin, traceSHA256=trace_pin,
                    fixtureSHA256=target.manifest["fixtureSHA256"], nativeManifestSHA256=handoff["manifestSHA256"],
                    receiptArchiveSHA256=target.manifest["receiptArchiveSHA256"],
                    handoffSHA256=manifest["files"]["handoff.json"]["sha256"],
                    parentDatabaseSHA256=manifest["parentDatabase"]["sha256"],
                    childDatabaseSHA256=manifest["childDatabase"]["sha256"],
                    javaRevision=trace["revision"], verifierSHA256=digest(binary.read_bytes()))
    if review:
        proof = verified.get("scan")
        check(isinstance(proof, dict), "missing requested scan verification")
        selection = target.manifest["selection"]
        require(proof, status="SCAN_VERIFIED", reportSHA256=review.pin, transactions=len(ids),
                scanned=selection["throughHeight"] - selection["fromHeight"] + 1,
                scanSHA256=selection["scanSHA256"], blockSHA256=manifest["files"]["child.pb"]["sha256"],
                receiptArchiveSHA256=identity["receiptArchiveSHA256"])
        with (review.directory / "report.json").open("rb") as f:
            raw_report = f.read((4 << 20) + 1)
        check(len(raw_report) <= 4 << 20 and digest(raw_report) == review.pin, "scan report changed after verification")
        report = decode(raw_report)
        require(report, status="CANDIDATE", **{k: proof[k] for k in
                ("registrationSHA256", "solidSHA256", "archiveSHA256", "scanSHA256", "eligible", "scanned")})
        require(report["registration"], source=handoff["plan"]["source"])
        require(report["candidate"], **target.tips, selection=selection, txIDs=ids,
                txTrieRoot=target.manifest["txTrieRoot"], blockSHA256=proof["blockSHA256"],
                receiptArchiveSHA256=proof["receiptArchiveSHA256"])
        identity["scan"] = proof
    bundle = Bundle(identity, expected, raw, handoff["probe"]["transactionPermissions"], frozen, snapshot)
    bundle.check_pair()
    return bundle
