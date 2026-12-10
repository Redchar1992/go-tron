package org.tron.core.db;

import com.google.protobuf.ByteString;
import java.lang.reflect.Field;
import java.util.Arrays;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import org.bouncycastle.util.encoders.Hex;
import org.mockito.Mockito;
import org.tron.core.ChainBaseManager;
import org.tron.core.capsule.AccountCapsule;
import org.tron.core.capsule.BlockCapsule;
import org.tron.core.capsule.BytesCapsule;
import org.tron.core.capsule.TransactionCapsule;
import org.tron.core.exception.ItemNotFoundException;
import org.tron.core.exception.TaposException;
import org.tron.core.store.AccountStore;
import org.tron.core.store.DynamicPropertiesStore;
import org.tron.protos.Protocol;

// Same package as the unmodified, package-private Manager.validateTapos. Only
// the backing KV and permission controls are substituted, not the native logic.
public final class HeaderAdmissionProbe {
  public static final class Input {
    String block;
    boolean rotation;
    List<String> ancestors; // serialized headers, parent first
  }

  public static final class Result {
    String blockID, childKey, childValue;
    WitnessRotationProbe.Result rotation;
    int ancestors, distinctReferences, matched;
    boolean wrongRowRejected, missingRowRejected;
    boolean declaredKeyMatched, defaultPermissionMatched, differentPermissionRejected;
  }

  public static Result run(Input in) throws Exception {
    if (in == null || in.ancestors == null || in.ancestors.isEmpty() || in.ancestors.size() > 65536) {
      throw new IllegalArgumentException("invalid ancestor interval");
    }
    BlockCapsule target = new BlockCapsule(Hex.decode(in.block));
    if (target.getTransactions().isEmpty() || !target.calcMerkleRoot().equals(target.getMerkleRoot())) {
      throw new IllegalArgumentException("target body does not match Merkle root");
    }
    ChainBaseManager chain = Mockito.mock(ChainBaseManager.class);
    Manager manager = Mockito.mock(Manager.class);
    Field field = Manager.class.getDeclaredField("chainBaseManager");
    field.setAccessible(true);
    field.set(manager, chain);
    Mockito.doCallRealMethod().when(manager).updateRecentBlock(Mockito.any(BlockCapsule.class));
    Mockito.doCallRealMethod().when(manager).validateTapos(Mockito.any(TransactionCapsule.class));
    RecentBlockStore store = Mockito.mock(RecentBlockStore.class);
    Mockito.when(chain.getRecentBlockStore()).thenReturn(store);
    Map<String,byte[]> rows = new HashMap<>();
    String[] lastWrite = new String[2];
    Mockito.doAnswer(i -> {
      String key = Hex.toHexString((byte[]) i.getArgument(0));
      byte[] value = ((BytesCapsule) i.getArgument(1)).getData();
      rows.put(key,value);
      lastWrite[0] = key;
      lastWrite[1] = Hex.toHexString(value);
      return null;
    }).when(store).put(Mockito.any(byte[].class),Mockito.any(BytesCapsule.class));
    Mockito.when(store.get(Mockito.any(byte[].class))).thenAnswer(i -> {
      byte[] v = rows.get(Hex.toHexString((byte[]) i.getArgument(0)));
      if (v == null) { throw new ItemNotFoundException("missing recent block"); }
      return new BytesCapsule(v);
    });
    Result r = new Result();
    r.blockID = Hex.toHexString(target.getBlockId().getBytes());
    BlockCapsule prev = null;
    List<BlockCapsule> history = new java.util.ArrayList<>();
    for (int i = in.ancestors.size()-1; i >= 0; --i) {
      Protocol.BlockHeader h = Protocol.BlockHeader.parseFrom(Hex.decode(in.ancestors.get(i)));
      BlockCapsule b = new BlockCapsule(Protocol.Block.newBuilder().setBlockHeader(h).build());
      if (prev != null) { requireParent(prev,b); }
      if (in.rotation) { history.add(b); }
      manager.updateRecentBlock(b);
      prev = b;
      r.ancestors++;
    }
    requireParent(prev,target);
    if (in.rotation) { history.add(target); r.rotation = WitnessRotationProbe.check(history); }
    Mockito.when(chain.getHeadBlockId()).thenReturn(prev.getBlockId());
    Mockito.when(chain.getSolidBlockId()).thenReturn(prev.getBlockId());
    Set<String> used = new HashSet<>();
    for (TransactionCapsule tx : target.getTransactions()) {
      manager.validateTapos(tx);
      used.add(Hex.toHexString(tx.getInstance().getRawData().getRefBlockBytes().toByteArray()));
      r.matched++;
    }
    r.distinctReferences = used.size();
    TransactionCapsule first = target.getTransactions().get(0);
    String slot = Hex.toHexString(first.getInstance().getRawData().getRefBlockBytes().toByteArray());
    byte[] actual = rows.get(slot);
    byte[] wrong = actual.clone();
    wrong[0] ^= 1;
    rows.put(slot,wrong);
    r.wrongRowRejected = rejected(manager,first);
    rows.remove(slot);
    r.missingRowRejected = rejected(manager,first);
    rows.put(slot,actual);
    manager.updateRecentBlock(target);
    r.childKey = lastWrite[0];
    r.childValue = lastWrite[1];

    DynamicPropertiesStore props = Mockito.mock(DynamicPropertiesStore.class);
    AccountStore accounts = Mockito.mock(AccountStore.class);
    ByteString declared = target.getInstance().getBlockHeader().getRawData().getWitnessAddress();
    Mockito.when(props.getAllowMultiSign()).thenReturn(0L);
    r.declaredKeyMatched = target.validateSignature(props,accounts);
    Mockito.when(props.getAllowMultiSign()).thenReturn(1L);
    Protocol.Account account = Protocol.Account.newBuilder().setAddress(declared).build();
    Mockito.when(accounts.get(declared.toByteArray())).thenReturn(new AccountCapsule(account));
    r.defaultPermissionMatched = target.validateSignature(props,accounts);
    byte[] other = declared.toByteArray();
    other[20] ^= 1;
    Protocol.Account changed = account.toBuilder().setWitnessPermission(Protocol.Permission.newBuilder()
        .addKeys(Protocol.Key.newBuilder().setAddress(ByteString.copyFrom(other)).setWeight(1))).build();
    Mockito.when(accounts.get(declared.toByteArray())).thenReturn(new AccountCapsule(changed));
    r.differentPermissionRejected = !target.validateSignature(props,accounts);
    return r;
  }

  private static boolean rejected(Manager manager, TransactionCapsule tx) throws Exception {
    try { manager.validateTapos(tx); } catch (TaposException e) { return true; }
    return false;
  }

  private static void requireParent(BlockCapsule p, BlockCapsule c) {
    if (c.getNum() != p.getNum()+1 || c.getTimeStamp() <= p.getTimeStamp() ||
        !Arrays.equals(c.getParentHash().getBytes(),p.getBlockId().getBytes())) {
      throw new IllegalArgumentException("disconnected native header chain");
    }
  }

  private HeaderAdmissionProbe() {}
}
