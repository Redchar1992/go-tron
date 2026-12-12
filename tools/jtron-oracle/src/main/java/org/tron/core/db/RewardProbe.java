package org.tron.core.db;

import static org.mockito.Mockito.*;

import com.google.protobuf.ByteString;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.TreeMap;
import org.bouncycastle.util.encoders.Hex;
import org.tron.common.utils.ByteArray;
import org.tron.consensus.ConsensusDelegate;
import org.tron.consensus.dpos.DposService;
import org.tron.consensus.dpos.DposSlot;
import org.tron.consensus.dpos.MaintenanceManager;
import org.tron.consensus.dpos.StatisticManager;
import org.tron.core.ChainBaseManager;
import org.tron.core.capsule.AccountCapsule;
import org.tron.core.capsule.BlockCapsule;
import org.tron.core.capsule.BytesCapsule;
import org.tron.core.capsule.WitnessCapsule;
import org.tron.core.service.MortgageService;
import org.tron.core.store.AccountStore;
import org.tron.core.store.DelegationStore;
import org.tron.core.store.DynamicPropertiesStore;
import org.tron.core.store.WitnessStore;
import org.tron.protos.Protocol;

/** Native post-transaction rules, NOT historical balances. Only the backing
 * rows, policy, clock and inactive maintenance service are controlled. */
public final class RewardProbe {
  public static final class Candidate {
    String witness;
    long allowance, pool;
    Integer brokerage;
  }

  public static final class Input {
    String block, active, ring;
    long parentMS, solid, cycle, producerSun, standbySun;
    boolean optimized, delegated;
    int index;
    List<Candidate> rows;
  }

  public static final class Result {
    Map<String, Long> allowances = new TreeMap<>();
    Map<String, Long> rewardWrites = new TreeMap<>();
    Map<String, String> witnesses = new TreeMap<>();
    String ring;
    int index;
    long solid;
  }

  public static Result run(Input in) throws Exception {
    Result out = new Result();
    BlockCapsule block = new BlockCapsule(Hex.decode(in.block));
    Map<String, WitnessCapsule> ws = new TreeMap<>();
    Map<String, AccountCapsule> as = new TreeMap<>();
    Map<String, BytesCapsule> kv = new TreeMap<>();
    DelegationStore store = mock(DelegationStore.class, CALLS_REAL_METHODS);
    doAnswer(i -> kv.get(key(i.getArgument(0)))).when(store).get(any(byte[].class));
    doAnswer(i -> {
      String key = key(i.getArgument(0));
      BytesCapsule cell = i.getArgument(1);
      kv.put(key, cell);
      if (key.endsWith("-reward")) {
        out.rewardWrites.put(key, ByteArray.toLong(cell.getData()));
      }
      return null;
    }).when(store).put(any(byte[].class), any(BytesCapsule.class));
    for (Candidate seed : in.rows) {
      WitnessCapsule w = new WitnessCapsule(Hex.decode(seed.witness));
      byte[] addr = w.getAddress().toByteArray();
      String id = Hex.toHexString(addr);
      ws.put(id, w);
      as.put(id, new AccountCapsule(Protocol.Account.newBuilder()
          .setAddress(w.getAddress()).setAllowance(seed.allowance).build()));
      store.addReward(in.cycle, addr, seed.pool);
      if (seed.brokerage != null) {
        store.setBrokerage(in.cycle, addr, seed.brokerage);
      }
    }
    out.rewardWrites.clear();
    WitnessStore witnesses = mock(WitnessStore.class);
    when(witnesses.getUnchecked(any(byte[].class)))
        .thenAnswer(i -> ws.get(Hex.toHexString((byte[]) i.getArgument(0))));
    when(witnesses.getAllWitnesses()).thenAnswer(i -> new ArrayList<>(ws.values()));
    when(witnesses.getWitnessStandby(anyBoolean())).thenCallRealMethod();
    AccountStore accounts = mock(AccountStore.class);
    when(accounts.getUnchecked(any(byte[].class)))
        .thenAnswer(i -> as.get(Hex.toHexString((byte[]) i.getArgument(0))));
    when(accounts.get(any(byte[].class)))
        .thenAnswer(i -> as.get(Hex.toHexString((byte[]) i.getArgument(0))));
    doAnswer(i -> {
      AccountCapsule a = i.getArgument(1);
      as.put(Hex.toHexString(i.getArgument(0)), a);
      return null;
    }).when(accounts).put(any(byte[].class), any(AccountCapsule.class));

    DynamicPropertiesStore props = mock(DynamicPropertiesStore.class, CALLS_REAL_METHODS);
    doReturn(in.delegated).when(props).allowChangeDelegation();
    doReturn(in.optimized).when(props).allowConsensusLogicOptimization();
    doReturn(in.producerSun).when(props).getWitnessPayPerBlock();
    doReturn(in.standbySun).when(props).getWitness127PayPerBlock();
    doReturn(in.cycle).when(props).getCurrentCycleNumber();
    doReturn(false).when(props).supportTransactionFeePool();
    Map<String, BytesCapsule> properties = recordProperties(props);
    props.saveBlockFilledSlots(in.ring.chars().map(c -> c - '0').toArray());
    props.saveBlockFilledSlotsIndex(in.index);

    MortgageService mortgage = new MortgageService();
    mortgage.initStore(witnesses, store, props, accounts);
    ChainBaseManager chain = mock(ChainBaseManager.class);
    when(chain.getWitnessStore()).thenReturn(witnesses);
    when(chain.getDynamicPropertiesStore()).thenReturn(props);
    Manager manager = mock(Manager.class);
    when(manager.getDynamicPropertiesStore()).thenReturn(props);
    when(manager.getAccountStore()).thenReturn(accounts);
    inject(Manager.class, manager, "chainBaseManager", chain);
    inject(Manager.class, manager, "mortgageService", mortgage);
    Method pay = Manager.class.getDeclaredMethod("payReward", BlockCapsule.class);
    pay.setAccessible(true);
    pay.invoke(manager, block);

    List<ByteString> active = new ArrayList<>();
    byte[] raw = Hex.decode(in.active);
    for (int pos = 0; pos < raw.length; pos += 21) {
      active.add(ByteString.copyFrom(raw, pos, 21));
    }
    ConsensusDelegate delegate = mock(ConsensusDelegate.class);
    when(delegate.getLatestBlockHeaderNumber()).thenReturn(block.getNum() - 1);
    when(delegate.getLatestBlockHeaderTimestamp()).thenReturn(in.parentMS);
    when(delegate.getActiveWitnesses()).thenReturn(active);
    when(delegate.getDynamicPropertiesStore()).thenReturn(props);
    out.solid = in.solid;
    DposService dpos = recordProduction(ws, delegate, props, out);
    if (!dpos.applyBlock(block)) {
      throw new IllegalStateException("DPoS apply rejected");
    }
    out.ring = key(properties.get("BLOCK_FILLED_SLOTS").getData());
    out.index = ByteArray.toInt(properties.get("BLOCK_FILLED_SLOTS_INDEX").getData());
    as.forEach((id, a) -> out.allowances.put(id, a.getAllowance()));
    ws.forEach((id, w) -> out.witnesses.put(id, Hex.toHexString(w.getData())));
    return out;
  }

  static Map<String, BytesCapsule> recordProperties(DynamicPropertiesStore props) {
    Map<String, BytesCapsule> properties = new TreeMap<>();
    doAnswer(i -> properties.get(key(i.getArgument(0)))).when(props).getUnchecked(any(byte[].class));
    doAnswer(i -> {
      properties.put(key(i.getArgument(0)), i.getArgument(1));
      return null;
    }).when(props).put(any(byte[].class), any(BytesCapsule.class));
    return properties;
  }

  static DposService recordProduction(Map<String, WitnessCapsule> ws,
      ConsensusDelegate delegate, DynamicPropertiesStore props, Result out) throws Exception {
    when(delegate.getWitness(any(byte[].class)))
        .thenAnswer(i -> ws.get(Hex.toHexString((byte[]) i.getArgument(0))));
    doAnswer(i -> {
      WitnessCapsule w = i.getArgument(0);
      ws.put(Hex.toHexString(w.getAddress().toByteArray()), w);
      return null;
    }).when(delegate).saveWitness(any(WitnessCapsule.class));
    when(delegate.getLatestSolidifiedBlockNum()).thenAnswer(i -> out.solid);
    doAnswer(i -> { out.solid = i.getArgument(0); return null; })
        .when(delegate).saveLatestSolidifiedBlockNum(anyLong());
    doAnswer(i -> { props.applyBlock(i.getArgument(0)); return null; })
        .when(delegate).applyBlock(anyBoolean());

    DposService dpos = mock(DposService.class);
    when(dpos.getGenesisBlockTime()).thenReturn(0L);
    DposSlot slot = new DposSlot();
    slot.setDposService(dpos);
    StatisticManager stats = new StatisticManager();
    inject(DposSlot.class, slot, "consensusDelegate", delegate);
    inject(StatisticManager.class, stats, "dposSlot", slot);
    inject(StatisticManager.class, stats, "consensusDelegate", delegate);
    inject(DposService.class, dpos, "consensusDelegate", delegate);
    inject(DposService.class, dpos, "statisticManager", stats);
    inject(DposService.class, dpos, "maintenanceManager", mock(MaintenanceManager.class));
    when(dpos.applyBlock(any(BlockCapsule.class))).thenCallRealMethod();
    return dpos;
  }

  private static String key(byte[] v) {
    return new String(v, StandardCharsets.US_ASCII);
  }

  private static void inject(Class<?> owner, Object obj, String name, Object value) throws Exception {
    Field field = owner.getDeclaredField(name);
    field.setAccessible(true);
    field.set(obj, value);
  }

  private RewardProbe() {}
}
