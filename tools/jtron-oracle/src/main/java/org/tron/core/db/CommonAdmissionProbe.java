package org.tron.core.db;

import com.google.protobuf.ByteString;
import java.lang.reflect.Field;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import org.bouncycastle.util.encoders.Hex;
import org.mockito.Mockito;
import org.tron.common.crypto.SignUtils;
import org.tron.common.parameter.CommonParameter;
import org.tron.consensus.ConsensusDelegate;
import org.tron.consensus.dpos.MaintenanceManager;
import org.tron.consensus.dpos.DposService;
import org.tron.consensus.dpos.DposSlot;
import org.tron.consensus.pbft.PbftManager;
import org.tron.core.ChainBaseManager;
import org.tron.core.actuator.DelegateResourceActuator;
import org.tron.core.actuator.TransferActuator;
import org.tron.core.actuator.TransferAssetActuator;
import org.tron.core.actuator.UnDelegateResourceActuator;
import org.tron.core.capsule.BlockCapsule;
import org.tron.core.capsule.TransactionCapsule;
import org.tron.core.exception.TooBigTransactionException;
import org.tron.core.exception.TransactionExpirationException;
import org.tron.core.store.DynamicPropertiesStore;
import org.tron.protos.Protocol;

/** Executes Manager.validateCommon on original protobufs with an anchored parent clock.
 * Maintenance state is explicitly varied, never represented as a historical database read. */
public final class CommonAdmissionProbe {
  public static final class Input {
    String parent, block;
    long multiSignFee;
    List<Control> controls;
  }
  public static final class Control {
    String wire;
    int dataBytes, resultBytes;
  }
  public static final class Batch {
    long nextSlot, childSlot;
    boolean childTimeAdmissible;
    List<String> accepted = new ArrayList<>();
    List<Boolean> controls = new ArrayList<>();
  }
  public static final class Keys {
    String txID, owner;
    int permissionID;
    List<String> signers = new ArrayList<>();
  }
  public static final class Result {
    List<Keys> keys = new ArrayList<>();
    List<Long> multiSignCharges = new ArrayList<>();
    List<Long> multiSignControls = new ArrayList<>();
    String blockID, parentID;
    List<Integer> childFlags = new ArrayList<>();
    List<Batch> batches = new ArrayList<>();
  }

  static void registerContracts() {
    // The standalone probe has no node bootstrap. Register the four native
    // contract classes with TransactionFactory just as the actuators do on
    // startup. TriggerSmartContract is registered by the factory itself.
    new TransferActuator();
    new TransferAssetActuator();
    new DelegateResourceActuator();
    new UnDelegateResourceActuator();
  }

  public static Result run(Input in) throws Exception {
    BlockCapsule block = new BlockCapsule(Hex.decode(in.block));
    BlockCapsule parent = new BlockCapsule(Protocol.Block.newBuilder()
        .setBlockHeader(Protocol.BlockHeader.parseFrom(Hex.decode(in.parent))).build());
    if (!block.calcMerkleRoot().equals(block.getMerkleRoot()) || block.getNum()!=parent.getNum()+1
        || !block.getParentHash().equals(parent.getBlockId())) {
      throw new IllegalArgumentException("unbound admission inputs");
    }
    Manager manager = Mockito.mock(Manager.class);
    ChainBaseManager chain = Mockito.mock(ChainBaseManager.class);
    DynamicPropertiesStore props = Mockito.mock(DynamicPropertiesStore.class);
    inject(Manager.class, manager, "chainBaseManager", chain);
    inject(ChainBaseManager.class, chain, "dynamicPropertiesStore", props);
    Mockito.when(chain.getDynamicPropertiesStore()).thenReturn(props);
    Mockito.when(props.getLatestBlockHeaderTimestamp()).thenReturn(parent.getTimeStamp());
    Mockito.when(props.getMaintenanceSkipSlots()).thenCallRealMethod();
    Mockito.when(chain.getHeadBlockTimeStamp()).thenCallRealMethod();
    Mockito.when(chain.getNextBlockSlotTime()).thenCallRealMethod();
    Mockito.doCallRealMethod().when(manager).validateCommon(Mockito.any(TransactionCapsule.class));
    // Isolate the timing predicate, NOT a reconstruction of the actual SR schedule.
    ConsensusDelegate delegate = Mockito.mock(ConsensusDelegate.class);
    Mockito.when(delegate.getLatestBlockHeaderNumber()).thenReturn(parent.getNum());
    Mockito.when(delegate.getLatestBlockHeaderTimestamp()).thenReturn(parent.getTimeStamp());
    long skipSlots = props.getMaintenanceSkipSlots();
    Mockito.when(delegate.getMaintenanceSkipSlots()).thenReturn(skipSlots);
    Mockito.when(delegate.getDynamicPropertiesStore()).thenReturn(props);
    Mockito.when(delegate.getActiveWitnesses()).thenReturn(Collections.singletonList(block.getWitnessAddress()));
    DposService dpos = Mockito.mock(DposService.class);
    Mockito.when(dpos.getGenesisBlockTime()).thenReturn(0L);
    DposSlot slot = new DposSlot();
    inject(DposSlot.class, slot, "consensusDelegate", delegate);
    slot.setDposService(dpos);
    inject(DposService.class, dpos, "dposSlot", slot);
    inject(DposService.class, dpos, "consensusDelegate", delegate);
    Mockito.doCallRealMethod().when(dpos).validBlock(Mockito.any(BlockCapsule.class));
    Result result = new Result();
    result.blockID = block.getBlockId().toString();
    result.parentID = parent.getBlockId().toString();
    registerContracts();
    MultiSignFeeProbe fees = new MultiSignFeeProbe(in.multiSignFee);
    boolean ec = CommonParameter.getInstance().isECKeyCryptoEngine();
    for (TransactionCapsule tx : block.getTransactions()) {
      Protocol.Transaction.Contract contract = tx.getInstance().getRawData().getContract(0);
      Keys row = new Keys();
      byte[] hash = tx.getTransactionId().getBytes();
      row.txID = Hex.toHexString(hash);
      row.owner = Hex.toHexString(TransactionCapsule.getOwner(contract));
      row.permissionID = contract.getPermissionId();
      // Only the key recovery step of checkWeight. Do not invent a
      // permission or threshold to make the signed transaction pass.
      for (ByteString sig : tx.getInstance().getSignatureList()) {
        if (sig.size() < 65) {
          throw new IllegalArgumentException("short transaction signature");
        }
        String encoded = TransactionCapsule.getBase64FromByteString(sig);
        row.signers.add(Hex.toHexString(SignUtils.signatureToAddress(hash, encoded, ec)));
      }
      result.keys.add(row);
      result.multiSignCharges.add(fees.charge(tx, in.multiSignFee));
    }
    // Fee-only controls: vary signature multiplicity and the
    // post-bandwidth balance, not the original block or an admission result.
    Protocol.Transaction sample = block.getTransactions().get(0).getInstance();
    Protocol.Transaction.Builder count = sample.toBuilder().clearSignature();
    for (int n = 1; n <= 3; n++) {
      count.addSignature(sample.getSignature(0));
      for (int delta = -1; delta <= 1; delta++) {
        result.multiSignControls.add(fees.charge(
            new TransactionCapsule(count.build()), in.multiSignFee + delta));
      }
    }
    for (int mode = 0; mode < 3; ++mode) {
      Mockito.when(props.allowConsensusLogicOptimization()).thenReturn(mode != 0);
      Mockito.when(props.getStateFlag()).thenReturn(mode == 2 ? 1 : 0);
      Batch batch = new Batch();
      batch.nextSlot = chain.getNextBlockSlotTime();
      Mockito.when(delegate.lastHeadBlockIsMaintenance()).thenReturn(mode == 2);
      batch.childSlot = slot.getSlot(block.getTimeStamp());
      batch.childTimeAdmissible = dpos.validBlock(block);
      for (TransactionCapsule tx : block.getTransactions()) {
        if (accepted(manager, props, tx)) {
          batch.accepted.add(Hex.toHexString(tx.getTransactionId().getBytes()));
        }
      }
      for (Control c : in.controls) {
        Protocol.Transaction.Builder tx = Protocol.Transaction.parseFrom(Hex.decode(c.wire)).toBuilder();
        if (c.dataBytes < 0 || c.resultBytes < 0 || c.dataBytes > 512001 || c.resultBytes > 512001) {
          throw new IllegalArgumentException("control padding out of range");
        }
        if (c.dataBytes > 0) {
          tx.getRawDataBuilder().setData(ByteString.copyFrom(new byte[c.dataBytes]));
        }
        if (c.resultBytes > 0) {
          tx.getRetBuilder(0).setOrderId(ByteString.copyFrom(new byte[c.resultBytes]));
        }
        batch.controls.add(accepted(manager, props, new TransactionCapsule(tx.build())));
      }
      result.batches.add(batch);
    }
    // Synthetic height one avoids witness elections; exercise the actual writer
    // at the three sides of the maintenance-time boundary, not historical state.
    BlockCapsule control = Mockito.mock(BlockCapsule.class);
    Mockito.when(control.getTimeStamp()).thenReturn(block.getTimeStamp());
    Mockito.when(control.getNum()).thenReturn(1L);
    MaintenanceManager mm = new MaintenanceManager();
    inject(MaintenanceManager.class, mm, "consensusDelegate", delegate);
    mm.setPbftManager(Mockito.mock(PbftManager.class));
    Mockito.doAnswer(i -> { result.childFlags.add((Integer)i.getArgument(0)); return null; })
        .when(delegate).saveStateFlag(Mockito.anyInt());
    for (int delta = -1; delta <= 1; ++delta) {
      Mockito.when(delegate.getNextMaintenanceTime()).thenReturn(block.getTimeStamp() + delta);
      mm.applyBlock(control);
    }
    return result;
  }

  private static boolean accepted(Manager manager, DynamicPropertiesStore props,
      TransactionCapsule tx) throws Exception {
    // These checks live in processBlock/processTransaction outside validateCommon.
    if (tx.getContractCount() != 1 ||
        (props.allowConsensusLogicOptimization() && tx.retCountIsGreatThanContractCount())) {
      return false;
    }
    tx.setInBlock(true);
    try {
      manager.validateCommon(tx);
      return true;
    } catch (TransactionExpirationException | TooBigTransactionException rejected) {
      return false;
    }
  }
  private static void inject(Class<?> owner, Object obj, String name, Object value) throws Exception {
    Field field = owner.getDeclaredField(name);
    field.setAccessible(true);
    field.set(obj, value);
  }
  private CommonAdmissionProbe() {}
}
