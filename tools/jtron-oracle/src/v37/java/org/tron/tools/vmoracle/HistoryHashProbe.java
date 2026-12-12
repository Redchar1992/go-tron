package org.tron.tools.vmoracle;

import static org.mockito.Mockito.*;

import java.security.MessageDigest;
import java.util.Arrays;
import java.util.HashMap;
import java.util.Map;
import java.util.TreeMap;
import org.bouncycastle.util.encoders.Hex;
import org.tron.core.capsule.BlockCapsule;
import org.tron.core.capsule.BytesCapsule;
import org.tron.core.capsule.CodeCapsule;
import org.tron.core.capsule.StorageRowCapsule;
import org.tron.core.db.HistoryBlockHashUtil;
import org.tron.core.db.Manager;
import org.tron.core.store.AccountStore;
import org.tron.core.store.CodeStore;
import org.tron.core.store.ContractStore;
import org.tron.core.store.DynamicPropertiesStore;
import org.tron.core.store.StorageRowStore;
import org.tron.protos.Protocol;

/** Invoke original v37 deployment and writes, including physical key
 * composition. Only storage, account and code backends are in memory.
 * No Go-calculated slot number, address, previous value or digest is sent. */
final class HistoryHashProbe {
  static final class Result {
    String address, runtime, previousID, writtenID, physicalKey, parentDigest, childDigest, keyDigest;
    boolean collisionSkipped, installed;
    int distinctRows, writes;
  }

  static Result run(OracleTypes.HistoryInput in) throws Exception {
    Result r = new Result();
    BlockCapsule target = new BlockCapsule(Hex.decode(in.block));
    if (!target.calcMerkleRoot().equals(target.getMerkleRoot())
        || in.headers.size() != HistoryBlockHashUtil.HISTORY_SERVE_WINDOW + 1) {
      throw new IllegalArgumentException("invalid body or history length");
    }
    Manager manager = mock(Manager.class, withSettings().stubOnly());
    DynamicPropertiesStore props = mock(DynamicPropertiesStore.class, CALLS_REAL_METHODS);
    Map<String, BytesCapsule> flags = new HashMap<>();
    doAnswer(i -> flags.get(Hex.toHexString((byte[]) i.getArgument(0))))
        .when(props).getUnchecked(any(byte[].class));
    doAnswer(i -> {
      flags.put(Hex.toHexString((byte[]) i.getArgument(0)), i.getArgument(1));
      return null;
    }).when(props).put(any(byte[].class), any(BytesCapsule.class));
    CodeStore code = mock(CodeStore.class);
    ContractStore contracts = mock(ContractStore.class);
    StorageRowStore store = mock(StorageRowStore.class, withSettings().stubOnly());
    when(manager.getDynamicPropertiesStore()).thenReturn(props);
    when(manager.getStorageRowStore()).thenReturn(store);
    when(manager.getContractStore()).thenReturn(contracts);
    when(manager.getCodeStore()).thenReturn(code);
    AccountStore accounts = mock(AccountStore.class);
    when(manager.getAccountStore()).thenReturn(accounts);
    doAnswer(i -> {
      r.address = Hex.toHexString((byte[]) i.getArgument(0));
      r.runtime = Hex.toHexString(((CodeCapsule) i.getArgument(1)).getData());
      return null;
    }).when(code).put(any(byte[].class), any(CodeCapsule.class));
    TreeMap<String, byte[]> rows = new TreeMap<>();
    when(store.get(any(byte[].class))).thenAnswer(i -> {
      byte[] key = i.getArgument(0);
      byte[] v = rows.get(Hex.toHexString(key));
      return v == null ? null : new StorageRowCapsule(key, v.clone());
    });
    doAnswer(i -> {
      String key = Hex.toHexString((byte[]) i.getArgument(0));
      byte[] value = ((StorageRowCapsule) i.getArgument(1)).getValue().clone();
      byte[] replaced = rows.put(key, value);
      if (replaced != null) {
        if (r.previousID != null) {
          throw new IllegalStateException("more than one overwrite");
        }
        r.physicalKey = key;
        r.previousID = Hex.toHexString(replaced);
        r.writtenID = Hex.toHexString(value);
      }
      r.writes++;
      return null;
    }).when(store).put(any(byte[].class), any(StorageRowCapsule.class));

    // The committee switch alone cannot override foreign state at deployment.
    when(code.has(any(byte[].class))).thenReturn(true, false);
    HistoryBlockHashUtil.deploy(manager);
    HistoryBlockHashUtil.write(manager, target);
    r.collisionSkipped = !props.isBlockHashHistoryInstalled() && rows.isEmpty() && r.address == null;
    HistoryBlockHashUtil.deploy(manager);
    r.installed = props.isBlockHashHistoryInstalled();

    BlockCapsule prev = null;
    for (String raw : in.headers) {
      Protocol.BlockHeader h = Protocol.BlockHeader.parseFrom(Hex.decode(raw));
      BlockCapsule current = new BlockCapsule(Protocol.Block.newBuilder().setBlockHeader(h).build());
      if (prev != null) {
        requireParent(prev, current);
        HistoryBlockHashUtil.write(manager, current);
      }
      prev = current;
    }
    requireParent(prev, target);
    r.distinctRows = rows.size();
    r.parentDigest = digest(rows);
    MessageDigest keys = MessageDigest.getInstance("SHA-256");
    rows.keySet().forEach(k -> keys.update(Hex.decode(k)));
    r.keyDigest = Hex.toHexString(keys.digest());
    HistoryBlockHashUtil.write(manager, target);
    r.childDigest = digest(rows);
    return r;
  }

  private static String digest(TreeMap<String, byte[]> rows) throws Exception {
    MessageDigest md = MessageDigest.getInstance("SHA-256");
    rows.values().forEach(md::update);
    return Hex.toHexString(md.digest());
  }

  private static void requireParent(BlockCapsule prev, BlockCapsule b) {
    if (prev == null || b.getNum() != prev.getNum() + 1
        || !Arrays.equals(b.getParentHash().getBytes(), prev.getBlockId().getBytes())) {
      throw new IllegalArgumentException("broken native history chain");
    }
  }

  private HistoryHashProbe() {}
}
