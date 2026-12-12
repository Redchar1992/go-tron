package org.tron.core.db;

import com.google.protobuf.ByteString;
import java.lang.reflect.Field;
import java.nio.charset.StandardCharsets;
import java.util.Arrays;
import java.util.Collections;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.TreeMap;
import org.tron.core.capsule.WitnessCapsule;
import org.tron.protos.Protocol;
import org.bouncycastle.util.encoders.Hex;
import org.mockito.Mockito;
import org.tron.consensus.ConsensusDelegate;
import org.tron.consensus.dpos.DposService;
import org.tron.consensus.dpos.DposSlot;
import org.tron.core.capsule.BlockCapsule;
import org.tron.core.capsule.BytesCapsule;
import org.tron.core.store.DynamicPropertiesStore;
import org.tron.core.store.WitnessScheduleStore;

/** The probe receives headers, never Go's inferred order or target seat. Only
 * the backing row and parent clock are controlled; the store codec and DPoS
 * checker are original java-tron. Not an export from a historical database. */
final class WitnessRotationProbe {
  static final class Result {
    ProductionWindow parentProduction, childProduction;
    String rawHex, key;
    int heldOut, targetIndex;
    boolean wrongOrderRejected, maintenanceOffsetMatched;
  }

  static Result check(List<BlockCapsule> blocks) throws Exception {
    if (blocks.size() < 55) { throw new IllegalArgumentException("need two rotations"); }
    for (int i = 1; i < blocks.size(); i++) {
      long t = blocks.get(i).getTimeStamp();
      if (t % 3000 != 0 || t - blocks.get(i-1).getTimeStamp() != 3000) {
        throw new IllegalArgumentException("missed slot or maintenance in reference interval");
      }
    }
    DynamicPropertiesStore props = Mockito.mock(DynamicPropertiesStore.class);
    Mockito.when(props.allowConsensusLogicOptimization()).thenReturn(true);
    DposService dpos = Mockito.mock(DposService.class);
    Mockito.when(dpos.getGenesisBlockTime()).thenReturn(0L);
    DposSlot slot = new DposSlot();
    slot.setDposService(dpos);
    List<ByteString> seats = Arrays.asList(new ByteString[27]);
    for (int i = 1; i <= seats.size(); ++i) {
      BlockCapsule b = blocks.get(i);
      seats.set((int)(slot.getAbSlot(b.getTimeStamp()) % seats.size()), b.getWitnessAddress());
    }
    if (seats.contains(null) || new HashSet<>(seats).size() != 27) {
      throw new IllegalArgumentException("incomplete calibration");
    }
    WitnessScheduleStore store = Mockito.mock(WitnessScheduleStore.class);
    Result r = new Result();
    BytesCapsule[] cell = new BytesCapsule[1];
    Mockito.doAnswer(i -> {
      r.key = new String((byte[])i.getArgument(0), StandardCharsets.UTF_8);
      cell[0] = i.getArgument(1);
      return null;
    }).when(store).put(Mockito.any(byte[].class), Mockito.any(BytesCapsule.class));
    Mockito.when(store.getUnchecked(Mockito.any(byte[].class))).thenAnswer(i ->
        Arrays.equals((byte[])i.getArgument(0), "active_witnesses".getBytes(StandardCharsets.UTF_8)) ? cell[0] : null);
    Mockito.doCallRealMethod().when(store).saveActiveWitnesses(Mockito.anyList());
    Mockito.when(store.getActiveWitnesses()).thenCallRealMethod();
    store.saveActiveWitnesses(seats);
    r.rawHex = Hex.toHexString(cell[0].getData());

    BlockCapsule[] parent = new BlockCapsule[1];
    ConsensusDelegate delegate = Mockito.mock(ConsensusDelegate.class);
    inject(ConsensusDelegate.class, delegate, "witnessScheduleStore", store);
    Mockito.when(delegate.getActiveWitnesses()).thenCallRealMethod();
    Mockito.when(delegate.getLatestBlockHeaderTimestamp()).thenAnswer(i -> parent[0].getTimeStamp());
    Mockito.when(delegate.getLatestBlockHeaderNumber()).thenAnswer(i -> parent[0].getNum());
    Mockito.when(delegate.lastHeadBlockIsMaintenance()).thenReturn(false);
    Mockito.when(delegate.getDynamicPropertiesStore()).thenReturn(props);
    inject(DposSlot.class, slot, "consensusDelegate", delegate);
    inject(DposService.class, dpos, "dposSlot", slot);
    inject(DposService.class, dpos, "consensusDelegate", delegate);
    Mockito.doCallRealMethod().when(dpos).validBlock(Mockito.any(BlockCapsule.class));
    for (int i = 28; i < blocks.size(); ++i) {
      parent[0] = blocks.get(i-1);
      if (!dpos.validBlock(blocks.get(i))) { throw new IllegalArgumentException("wrong held-out witness"); }
      r.heldOut++;
    }
    // A whole 128-slot warm-up overwrites the entire initial ring. After
    // 27 distinct turns the latest heights and slots no longer depend on
    // initial witness counters. Only compare those observable fields.
    if (r.heldOut >= 129) {
      Map<String, WitnessCapsule> ws = new TreeMap<>();
      for (ByteString addr : store.getActiveWitnesses()) {
        ws.put(Hex.toHexString(addr.toByteArray()), new WitnessCapsule(
            Protocol.Witness.newBuilder().setAddress(addr).build()));
      }
      DynamicPropertiesStore stats = Mockito.mock(DynamicPropertiesStore.class,
          Mockito.CALLS_REAL_METHODS);
      Map<String, BytesCapsule> properties = RewardProbe.recordProperties(stats);
      stats.saveBlockFilledSlots(new int[128]);
      stats.saveBlockFilledSlotsIndex(37); // arbitrary: a complete wrap replaces every entry
      RewardProbe.Result trace = new RewardProbe.Result();
      DposService recorder = RewardProbe.recordProduction(ws, delegate, stats, trace);
      for (int i = blocks.size() - 129; i < blocks.size(); i++) {
        parent[0] = blocks.get(i - 1);
        if (!recorder.applyBlock(blocks.get(i))) {
          throw new IllegalStateException("DPoS window rejected");
        }
        if (i == blocks.size() - 2) {
          r.parentProduction = new ProductionWindow(ws, properties, trace.solid);
        }
      }
      r.childProduction = new ProductionWindow(ws, properties, trace.solid);
    }
    BlockCapsule target = blocks.get(blocks.size()-1);
    r.targetIndex = store.getActiveWitnesses().indexOf(target.getWitnessAddress());
    // The first post-maintenance block is still one seat after the parent:
    // three wall-clock slots have elapsed, but two did not advance the turn.
    Mockito.when(delegate.lastHeadBlockIsMaintenance()).thenReturn(true);
    Mockito.when(delegate.getMaintenanceSkipSlots()).thenReturn(2L);
    BlockCapsule later = new BlockCapsule(target.getNum(), parent[0].getBlockId(),
        parent[0].getTimeStamp() + 9000, target.getWitnessAddress());
    BlockCapsule wrongSeat = new BlockCapsule(target.getNum(), parent[0].getBlockId(),
        later.getTimeStamp(), seats.get((r.targetIndex+2) % seats.size()));
    r.maintenanceOffsetMatched = !dpos.validBlock(target) && dpos.validBlock(later) && !dpos.validBlock(wrongSeat);
    Mockito.when(delegate.lastHeadBlockIsMaintenance()).thenReturn(false);
    Collections.rotate(seats, 1);
    store.saveActiveWitnesses(seats);
    r.wrongOrderRejected = !dpos.validBlock(target);
    return r;
  }

  static final class ProductionStamp {
    final long height, slot;

    ProductionStamp(WitnessCapsule w) {
      height = w.getLatestBlockNum();
      slot = w.getLatestSlotNum();
    }
  }

  static final class ProductionWindow {
    final Map<String, ProductionStamp> latest = new TreeMap<>();
    final String filledSlots;
    final long solidHeight;

    ProductionWindow(Map<String, WitnessCapsule> witnesses, Map<String, BytesCapsule> properties,
        long height) {
      witnesses.forEach((id, w) -> latest.put(id, new ProductionStamp(w)));
      filledSlots = new String(properties.get("BLOCK_FILLED_SLOTS").getData(),
          StandardCharsets.US_ASCII);
      solidHeight = height;
    }
  }

  private static void inject(Class<?> owner, Object obj, String name, Object value) throws Exception {
    Field f = owner.getDeclaredField(name);
    f.setAccessible(true);
    f.set(obj, value);
  }
  private WitnessRotationProbe() {}
}
