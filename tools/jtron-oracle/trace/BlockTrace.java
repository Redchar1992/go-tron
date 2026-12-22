package org.tron.core.db;

import java.io.IOException;
import java.io.UncheckedIOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.nio.file.StandardOpenOption;
import java.nio.file.attribute.PosixFilePermissions;
import java.util.Map;
import java.util.TreeMap;

/** One normal, synchronous pushBlock session. No VM, protobuf or JSON dependencies. */
public final class BlockTrace {
  private static final ThreadLocal<BlockTrace> CURRENT = new ThreadLocal<>();
  private static final char[] HEX = "0123456789abcdef".toCharArray();
  private static final int MAX_BYTES = 64 << 20;

  private final StringBuilder out = new StringBuilder();
  private final Map<String, Change> changes = new TreeMap<>();
  private final int count;
  private int index;
  private String txID;
  private String sponsor;
  private String origin;
  private String caller;
  private int stores;
  private boolean scanned;
  private boolean committed;
  private boolean failed;

  private static final class Change {
    final String before;
    String after;

    Change(String before, String after) {
      this.before = before;
      this.after = after;
    }
  }

  private BlockTrace(String revision, String hook, String id, byte[] parent,
      long number, long timestamp, int count) {
    this.count = count;
    out.append("{\"version\":1,\"revision\":\"").append(revision)
        .append("\",\"hookSHA256\":\"").append(hook)
        .append("\",\"blockID\":\"").append(id)
        .append("\",\"parentID\":\"").append(hex(parent))
        .append("\",\"number\":").append(number)
        .append(",\"timestamp\":").append(timestamp).append(",\"transactions\":[");
  }

  private static String hex(byte[] data) {
    char[] chars = new char[2 * data.length];
    for (int i = 0; i < data.length; i++) {
      chars[i * 2] = HEX[(data[i] & 255) >>> 4];
      chars[i * 2 + 1] = HEX[data[i] & 15];
    }
    return new String(chars);
  }

  // An exception inside the VM can become a normal failed receipt. Latch
  // instrumentation errors so they cannot be mistaken for a clean rollback.
  private void require(boolean condition) {
    if (failed || !condition) {
      failed = true;
      throw new IllegalStateException("invalid capture at transaction " + index);
    }
  }

  public static boolean active() {
    return CURRENT.get() != null;
  }

  // Block-level system writes are not part of any transaction.
  public static boolean inTransaction() {
    BlockTrace t = CURRENT.get();
    return t != null && t.txID != null;
  }

  public static void begin(String revision, String hook, byte[] block, byte[] parent,
      long number, long timestamp, int count) {
    String target = System.getProperty("gotron.trace.block");
    if (target == null || !target.equals(hex(block))) {
      return;
    }
    if (active()) {
      throw new IllegalStateException("nested capture");
    }
    CURRENT.set(new BlockTrace(revision, hook, target, parent, number, timestamp, count));
  }

  public static void startTx(byte[] id) {
    BlockTrace t = CURRENT.get();
    if (t != null) {
      t.require(t.txID == null && t.index < t.count);
      t.txID = hex(id);
    }
  }

  public static void sponsor(byte[] payer) {
    BlockTrace t = CURRENT.get();
    if (t != null) {
      t.require(t.txID != null && t.sponsor == null);
      t.sponsor = hex(payer);
    }
  }

  public static void energy(byte[] origin, byte[] caller) {
    BlockTrace t = CURRENT.get();
    if (t != null) {
      t.require(t.txID != null && t.origin == null);
      t.origin = hex(origin);
      t.caller = hex(caller);
    }
  }

  public static void retry() {
    BlockTrace t = CURRENT.get();
    if (t != null) {
      // Only OUT_OF_TIME before finalization may retry. Retain bandwidth;
      // never hide a first attempt that actually reached storage or payment.
      t.require(t.txID != null && !t.scanned && t.stores == 0 && t.origin == null);
    }
  }

  public static void visitStore() {
    if (inTransaction()) {
      BlockTrace t = CURRENT.get();
      t.require(!t.scanned);
      t.stores++;
    }
  }

  public static void scanned(int expected) {
    if (inTransaction()) {
      BlockTrace t = CURRENT.get();
      t.require(!t.scanned && t.stores == expected);
      t.scanned = true;
    }
  }

  public static void invalidStorage() {
    CURRENT.get().failed = true;
  }

  // Only called from Storage.commit on the root repository, NOT from
  // SSTORE. Nested/reverted frames must not escape as committed writes.
  public static void write(byte[] address, byte[] slot, byte[] before, byte[] after) {
    BlockTrace t = CURRENT.get();
    t.require(t.txID != null && !t.scanned && t.stores > 0 && address.length == 21 && slot.length == 32
        && (before == null || before.length == 32) && after.length == 32);
    String key = hex(address) + hex(slot);
    String old = hex(before == null ? new byte[32] : before);
    Change change = t.changes.get(key);
    if (change == null) {
      t.changes.put(key, new Change(old, hex(after)));
    } else {
      t.require(old.equals(change.after));
      change.after = hex(after);
    }
  }

  public static void committed() {
    BlockTrace t = CURRENT.get();
    if (t != null) {
      t.require(t.txID != null && t.scanned && !t.committed);
      t.committed = true;
    }
  }

  public static void finish(byte[] owner, byte[] info, long total, long penalty,
      boolean revert, boolean fault, long multiSign, long memo, long actuator) {
    BlockTrace t = CURRENT.get();
    t.require(t.txID != null);
    String sender = hex(owner);
    boolean vm = t.origin != null;
    t.require(!vm || sender.equals(t.caller));
    t.require(vm || (!fault && !revert));
    t.require(t.committed == (vm && !revert && !fault));
    t.require(t.committed || (!t.scanned && t.stores == 0 && t.changes.isEmpty()));
    String state = !vm ? "NATIVE" : t.committed ? "COMMIT" : fault ? "FAULT" : "REVERT";
    if (t.index != 0) {
      t.out.append(',');
    }
    t.out.append("{\"index\":").append(t.index)
        .append(",\"txID\":\"").append(t.txID)
        .append("\",\"state\":\"").append(state)
        .append("\",\"info\":\"").append(hex(info))
        .append("\",\"owner\":\"").append(sender)
        .append("\",\"netPayer\":\"").append(t.sponsor == null ? sender : t.sponsor)
        .append("\",\"origin\":\"").append(vm ? t.origin : "")
        .append("\",\"energyTotal\":").append(total)
        .append(",\"energyPenalty\":").append(penalty)
        .append(",\"multiSignFee\":").append(multiSign)
        .append(",\"memoFee\":").append(memo)
        .append(",\"actuatorFee\":").append(actuator)
        .append(",\"writes\":[");
    boolean first = true;
    for (Map.Entry<String, Change> e : t.changes.entrySet()) {
      Change change = e.getValue();
      if (change.before.equals(change.after)) {
        continue;
      }
      if (!first) {
        t.out.append(',');
      }
      first = false;
      t.out.append("{\"address\":\"").append(e.getKey(), 0, 42)
          .append("\",\"slot\":\"").append(e.getKey().substring(42))
          .append("\",\"before\":\"").append(change.before)
          .append("\",\"after\":\"").append(change.after).append("\"}");
    }
    t.out.append("]}");
    t.require(t.out.length() < MAX_BYTES);
    t.index++;
    t.txID = t.sponsor = t.origin = t.caller = null;
    t.stores = 0;
    t.scanned = false;
    t.committed = false;
    t.changes.clear();
  }

  public static void abort() {
    CURRENT.remove();
  }

  // Called only AFTER tmpSession.commit() and close. Never replace a
  // previous result, even on a duplicate push or restart.
  public static void publish() {
    BlockTrace t = CURRENT.get();
    if (t == null) {
      return;
    }
    CURRENT.remove();
    t.require(t.txID == null && t.index == t.count && t.index > 0);
    t.out.append("]}\n");
    t.require(t.out.length() <= MAX_BYTES);
    Path tmp = Paths.get(".trace.pending");
    try {
      Files.write(tmp, t.out.toString().getBytes(StandardCharsets.US_ASCII),
          StandardOpenOption.CREATE_NEW, StandardOpenOption.WRITE);
      Files.setPosixFilePermissions(tmp, PosixFilePermissions.fromString("r--------"));
      Files.createLink(Paths.get("trace.json"), tmp);
      Files.delete(tmp);
    } catch (IOException e) {
      throw new UncheckedIOException(e);
    }
  }
}
