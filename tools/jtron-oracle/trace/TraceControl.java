package org.tron.core.db;

import java.io.UncheckedIOException;
import java.nio.file.Files;
import java.nio.file.Paths;

/** Drives the real writer with synthetic lifecycle calls, never a node. */
public final class TraceControl {
  private static byte[] bytes(String s) {
    byte[] result = new byte[s.length() / 2];
    for (int i = 0; i < result.length; i++) {
      result[i] = (byte) Integer.parseInt(s.substring(i * 2, i * 2 + 2), 16);
    }
    return result;
  }

  private static byte[] word(int n) {
    byte[] w = new byte[32];
    w[31] = (byte) n;
    return w;
  }

  private static void begin(String[] args) {
    BlockTrace.begin(args[0], args[1], bytes(args[2]), bytes(args[3]), 12, 36000, 6);
  }

  private static void expectRejected(Runnable r) {
    try {
      r.run();
      throw new AssertionError("expected invalid session to fail");
    } catch (IllegalStateException expected) {
      // Expected.
    }
  }

  private static void capture(String[] args) {
    byte[] owner = bytes(args[4]);
    byte[] origin = bytes(args[5]);
    byte[] contract = bytes(args[6]);
    begin(args);
    for (int i = 0; i < 6; i++) {
      BlockTrace.startTx(bytes(args[7 + 2 * i]));
      if (i == 0) {
        BlockTrace.visitStore();
        BlockTrace.write(contract, word(2), null, word(9));
        BlockTrace.write(contract, word(1), null, word(5));
        BlockTrace.write(contract, word(1), word(5), word(9));
        BlockTrace.write(contract, word(2), word(9), word(0));
      } else if (i == 3) {
        BlockTrace.visitStore();
        BlockTrace.write(contract, word(1), word(9), word(0));
      } else if (i == 4) {
        BlockTrace.retry();
      }
      if (i == 0 || i == 3 || i == 4) {
        BlockTrace.scanned(i == 4 ? 0 : 1);
        BlockTrace.committed();
      }
      if (i == 5) {
        BlockTrace.sponsor(origin);
      } else {
        BlockTrace.energy(origin, owner);
      }
      BlockTrace.finish(owner, bytes(args[8 + 2 * i]), i == 0 ? 12 : i == 2 ? 2 : 0,
          i == 0 ? 2 : 0, i == 1, i == 2, i == 2 ? 1 : 0, i == 1 ? 2 : 0, i == 5 ? 4 : 0);
    }
    BlockTrace.publish();
  }

  public static void main(String[] args) {
    begin(args); // property disabled
    System.setProperty("gotron.trace.block", args[3]);
    begin(args); // wrong block
    if (BlockTrace.active()) {
      throw new AssertionError("selected a non-target block");
    }
    System.setProperty("gotron.trace.block", args[2]);
    begin(args);
    BlockTrace.startTx(bytes(args[7]));
    BlockTrace.abort();
    BlockTrace.publish();
    begin(args);
    expectRejected(BlockTrace::publish); // truncated block
    begin(args);
    BlockTrace.startTx(bytes(args[7]));
    BlockTrace.energy(bytes(args[5]), bytes(args[4]));
    expectRejected(() -> BlockTrace.finish(bytes(args[4]), bytes(args[8]), 0, 0,
        false, false, 0, 0, 0)); // no root commit
    BlockTrace.abort();
    begin(args);
    BlockTrace.startTx(bytes(args[7]));
    expectRejected(() -> BlockTrace.scanned(1)); // missing store visit is not empty
    BlockTrace.abort();
    begin(args);
    BlockTrace.startTx(bytes(args[7]));
    BlockTrace.visitStore();
    BlockTrace.write(bytes(args[6]), word(1), null, word(5));
    expectRejected(BlockTrace::retry); // never discard a previous write
    BlockTrace.abort();
    if (Files.exists(Paths.get("trace.json"))) {
      throw new AssertionError("published an aborted session");
    }
    capture(args);
    try {
      capture(args);
      throw new AssertionError("overwrote an earlier capture");
    } catch (UncheckedIOException expected) {
      // Exclusive publication.
    }
  }
}
