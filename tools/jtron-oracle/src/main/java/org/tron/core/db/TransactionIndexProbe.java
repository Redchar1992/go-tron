package org.tron.core.db;

import java.lang.reflect.Field;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import org.bouncycastle.util.encoders.Hex;
import org.mockito.Mockito;
import org.tron.core.ChainBaseManager;
import org.tron.core.capsule.BlockCapsule;
import org.tron.core.capsule.BytesCapsule;
import org.tron.core.capsule.TransactionCapsule;
import org.tron.core.db2.common.IRevokingDB;
import org.tron.core.exception.DupTransactionException;

/** Runs the native duplicate check, transaction store encoder and recent ring writer.
 * Underlying KV rows start empty by design, NOT from an actual parent database. */
public final class TransactionIndexProbe {
  public static final class Input {
    List<String> blocks;
  }

  public static final class Batch {
    String blockID, slot, recentHex;
    Map<String,String> inclusion = new LinkedHashMap<>();
    int acceptedInModel, rejectedAfterPut;
    boolean presentLegacyRejected;
  }

  public static final class Result {
    List<Batch> batches = new ArrayList<>();
    String emptyRingHex;
  }

  public static Result run(Input in) throws Exception {
    if (in == null || in.blocks == null || in.blocks.size() != 2) {
      throw new IllegalArgumentException("need two signed blocks sharing a recent slot");
    }
    Manager manager = Mockito.mock(Manager.class);
    ChainBaseManager chain = Mockito.mock(ChainBaseManager.class);
    Field field = Manager.class.getDeclaredField("chainBaseManager");
    field.setAccessible(true);
    field.set(manager, chain);
    Mockito.doCallRealMethod().when(manager).validateDup(Mockito.any(TransactionCapsule.class));
    Mockito.doCallRealMethod().when(manager).updateRecentTransaction(Mockito.any(BlockCapsule.class));

    // Real TransactionStore.put chooses the wire value and real Store.has queries KV.
    TransactionStore trans = Mockito.mock(TransactionStore.class);
    Map<String,byte[]> index = new HashMap<>();
    trans.revokingDB = backing(index);
    Mockito.doCallRealMethod().when(trans).has(Mockito.any(byte[].class));
    Mockito.doCallRealMethod().when(trans).put(Mockito.any(byte[].class), Mockito.any(TransactionCapsule.class));
    Mockito.when(chain.getTransactionStore()).thenReturn(trans);
    RecentTransactionStore ring = Mockito.mock(RecentTransactionStore.class);
    Map<String,byte[]> recent = new HashMap<>();
    ring.revokingDB = backing(recent);
    Mockito.doCallRealMethod().when(ring).put(Mockito.any(byte[].class), Mockito.any(BytesCapsule.class));
    Mockito.when(chain.getRecentTransactionStore()).thenReturn(ring);

    Result result = new Result();
    long first = -1;
    for (String input : in.blocks) {
      BlockCapsule b = new BlockCapsule(Hex.decode(input));
      if (b.getTransactions().isEmpty() || !b.calcMerkleRoot().equals(b.getMerkleRoot()) ||
          (first >= 0 && b.getNum() != first + 65536)) {
        throw new IllegalArgumentException("unbound body or wrong ring interval");
      }
      if (first < 0) {
        first = b.getNum();
      }
      Batch batch = new Batch();
      batch.blockID = b.getBlockId().toString();
      TransactionCapsule control = b.getTransactions().get(0);
      String controlID = Hex.toHexString(control.getTransactionId().getBytes());
      if (index.containsKey(controlID)) {
        throw new IllegalArgumentException("overlapping historical IDs");
      }
      index.put(controlID, control.getData()); // legacy full-wire record also participates in has()
      batch.presentLegacyRejected = rejected(manager, control);
      index.remove(controlID);
      for (TransactionCapsule tx : b.getTransactions()) {
        byte[] key = tx.getTransactionId().getBytes();
        manager.validateDup(tx);
        batch.acceptedInModel++;
        tx.setBlockNum(b.getNum());
        trans.put(key, tx);
        String id = Hex.toHexString(key);
        batch.inclusion.put(id, Hex.toHexString(index.get(id)));
        if (rejected(manager, tx)) {
          batch.rejectedAfterPut++;
        }
      }
      manager.updateRecentTransaction(b);
      if (recent.size() != 1) {
        throw new IllegalArgumentException("native writer did not replace the same slot");
      }
      Map.Entry<String,byte[]> entry = recent.entrySet().iterator().next();
      batch.slot = entry.getKey();
      batch.recentHex = Hex.toHexString(entry.getValue());
      result.batches.add(batch);
      if (result.batches.size() == 2) {
        // Separate layout control, not part of either historical block.
        BlockCapsule empty = new BlockCapsule(65536L, b.getBlockId(),
            b.getTimeStamp() + 3000, b.getWitnessAddress());
        manager.updateRecentTransaction(empty);
        result.emptyRingHex = Hex.toHexString(recent.get("0000"));
      }
    }
    return result;
  }

  private static IRevokingDB backing(Map<String,byte[]> rows) {
    IRevokingDB db = Mockito.mock(IRevokingDB.class);
    Mockito.when(db.has(Mockito.any(byte[].class))).thenAnswer(i ->
        rows.containsKey(Hex.toHexString((byte[]) i.getArgument(0))));
    Mockito.doAnswer(i -> {
      byte[] k = i.getArgument(0);
      byte[] v = i.getArgument(1);
      rows.put(Hex.toHexString(k), v.clone());
      return null;
    }).when(db).put(Mockito.any(byte[].class), Mockito.any(byte[].class));
    return db;
  }

  private static boolean rejected(Manager m, TransactionCapsule tx) throws Exception {
    try {
      m.validateDup(tx);
      return false;
    } catch (DupTransactionException duplicate) {
      return true;
    }
  }

  private TransactionIndexProbe() {}
}
