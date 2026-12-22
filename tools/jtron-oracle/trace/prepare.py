#!/usr/bin/env python3
"""Emit a revision-bound patch. Never change or build the input checkout."""
import argparse
import difflib
import hashlib
import json
from pathlib import Path
import subprocess
import sys


COMPAT = "a79693e4508c05650cc474f23e7f97451d2861ec"
TARGET = "d5c3d1d1fd0cad12f09c4346d6ac937ab2cbb071"
CORE = "/src/main/java/org/tron/core/"
DB = "chainbase" + CORE + "db/"
ACT = "actuator" + CORE
WRITER = DB + "BlockTrace.java"


def splice(text, anchor, replacement):
    if text.count(anchor) != 1:
        raise ValueError("missing or ambiguous hook site: " + anchor)
    return text.replace(anchor, replacement)


def instrument_session(text, revision, hook):
    # v37 also clears cached solidity triggers on failure. Require the
    # exact catch body for the pinned revision; never make cleanup optional.
    cleanup = {
        COMPAT: "",
        TARGET: "              clearSolidityContractTriggerCache(block.getNum());\n",
    }[revision]
    session = """              applyBlock(newBlock, txs);
              tmpSession.commit();
            } catch (Throwable throwable) {
              logger.error(throwable.getMessage(), throwable);
              khaosDb.removeBlk(block.getBlockId());
""" + cleanup + """              throw throwable;
            }"""
    return splice(text, session, f'''              if (!newBlock.generatedByMyself && newBlock.hasWitnessSignature()) {{
                BlockTrace.begin("{revision}",
                    "{hook}",
                    newBlock.getBlockId().getBytes(), newBlock.getParentHash().getBytes(),
                    newBlock.getNum(), newBlock.getTimeStamp(), newBlock.getTransactions().size());
              }}
''' + session.replace("              logger.error", """              BlockTrace.abort();
              logger.error""") + """
            BlockTrace.publish();""")


def instrument(read, revision, hook):
    manager = "framework" + CORE + "db/Manager.java"
    text = instrument_session(read(manager), revision, hook)
    call = "        TransactionInfo result = processTransaction(transactionCapsule, block);"
    text = splice(text, call, """        BlockTrace.startTx(transactionCapsule.getTransactionId().getBytes());
""" + call)
    retry = "      if (trace.checkNeedRetry()) {"
    text = splice(text, retry, retry + "\n        BlockTrace.retry();")
    info = "        .buildTransactionInfoInstance(trxCap, blockCap, trace);"
    text = splice(text, info, info + """
    if (BlockTrace.active()) {
      BlockTrace.finish(trxCap.getOwnerAddress(), transactionInfo.getInstance().toByteArray(),
          trace.getRuntimeResult().getEnergyUsed(), trace.getRuntimeResult().getEnergyPenaltyTotal(),
          trace.getRuntimeResult().isRevert(), trace.getRuntimeResult().getException() != null,
          trace.getReceipt().getMultiSignFee(), trace.getReceipt().getMemoFee(),
          trace.getRuntimeResult().getRet().getFee());
    }""")
    yield manager, text

    payment = "        EnergyProcessor.getHeadSlot(dynamicPropertiesStore));"
    path = DB + "TransactionTrace.java"
    yield path, splice(read(path), payment, payment + """
    BlockTrace.energy(originAccount, callerAccount);""")
    sponsor = """    chainBaseManager.getAccountStore().put(issuerAccountCapsule.createDbKey(),
        issuerAccountCapsule);"""
    path = DB + "BandwidthProcessor.java"
    yield path, splice(read(path), sponsor, sponsor + """
    BlockTrace.sponsor(issuerAccountCapsule.createDbKey());""")

    path = ACT + "actuator/VMActuator.java"
    text = read(path)
    if text.count("rootRepository.commit();") != 2:
        raise ValueError("unexpected VM commit paths")
    for indent in ("          ", "        "):
        commit = "\n" + indent + "rootRepository.commit();"
        text = splice(text, commit, commit + "\n" + indent + "org.tron.core.db.BlockTrace.committed();")
    yield path, text

    path = ACT + "vm/repository/RepositoryImpl.java"
    walk = "    commitStorageCache(repository);"
    yield path, splice(read(path), walk, walk + """
    if (repository == null) {
      org.tron.core.db.BlockTrace.scanned(storageCache.size());
    }""")
    path = ACT + "vm/program/Storage.java"
    commit = "  public void commit() {"
    text = splice(read(path), commit, commit + """
    org.tron.core.db.BlockTrace.visitStore();""")
    dirty = """    rowCache.forEach((DataWord rowKey, StorageRowCapsule row) -> {
      if (row.isDirty()) {"""
    yield path, splice(text, dirty, dirty + """
        if (org.tron.core.db.BlockTrace.inTransaction()) {
          try {
            StorageRowCapsule original = this.store.get(row.getRowKey());
            org.tron.core.db.BlockTrace.write(address, rowKey.getData(),
                original.getValue(), row.getValue());
          } catch (RuntimeException e) {
            org.tron.core.db.BlockTrace.invalidStorage();
            throw e;
          }
        }""")


def prepare(source, out, revision):
    def git(*args, data=None):
        return subprocess.run(["git", "--no-optional-locks", "-C", source, *args],
                              input=data, stdout=subprocess.PIPE, check=True, timeout=20).stdout

    if revision not in (COMPAT, TARGET) or git("rev-parse", "HEAD").decode().strip() != revision:
        raise ValueError("need the exact requested java-tron checkout")
    if git("status", "--porcelain") or (source / WRITER).exists():
        raise ValueError("need a clean checkout without a previous overlay")
    if out.resolve().is_relative_to(source.resolve()):
        raise ValueError("output must be outside java-tron")
    writer = Path(__file__).with_name("BlockTrace.java").read_bytes()
    hook = hashlib.sha256(Path(__file__).read_bytes() + b"\0" + writer).hexdigest()

    def read(path):
        return git("show", revision + ":" + path).decode()

    files = dict(instrument(read, revision, hook))
    files[WRITER] = writer.decode()
    diff = []
    for path, after in files.items():
        before = "" if path == WRITER else read(path)
        diff.extend(difflib.unified_diff(
            before.splitlines(True), after.splitlines(True),
            "/dev/null" if path == WRITER else "a/" + path, "b/" + path))
    patch = "".join(diff).encode()
    git("apply", "--check", "--whitespace=error", "-", data=patch)
    out.mkdir(mode=0o700)
    (out / "trace.patch").write_bytes(patch)
    pins = {"traceRevision": revision, "traceHookSHA256": hook}
    (out / "pins.json").write_text(json.dumps(pins, indent=2) + "\n")
    print(json.dumps({**pins, "patchSHA256": hashlib.sha256(patch).hexdigest()}))


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--source", type=Path, required=True)
    p.add_argument("--revision", required=True, choices=(COMPAT, TARGET))
    p.add_argument("--out", type=Path, required=True)
    args = p.parse_args()
    try:
        prepare(args.source, args.out, args.revision)
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        sys.exit("prepare: " + str(exc))


if __name__ == "__main__":
    main()
