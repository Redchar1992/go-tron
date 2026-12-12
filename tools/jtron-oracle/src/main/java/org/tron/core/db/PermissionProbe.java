package org.tron.core.db;

import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import org.bouncycastle.util.encoders.Hex;
import org.mockito.MockedStatic;
import org.mockito.Mockito;
import org.tron.common.utils.ForkController;
import org.tron.core.ChainBaseManager;
import org.tron.core.capsule.AccountCapsule;
import org.tron.core.capsule.BlockCapsule;
import org.tron.core.capsule.TransactionCapsule;
import org.tron.core.config.Parameter.ForkBlockVersionEnum;
import org.tron.core.exception.ValidateSignatureException;
import org.tron.core.store.AccountStore;
import org.tron.core.store.DynamicPropertiesStore;
import org.tron.protos.Protocol;

/** Original validateSignature and fork checks against controlled store inputs.
 * The mainnet wires are real. Address-only accounts are NOT historical state. */
public final class PermissionProbe {
  public static final class Input {
    String block;
    List<Control> controls;
  }

  public static final class Control {
    String wire, account, stats, defaultOps;
    int limit;
    long parentMS, interval;
  }

  public static final class Result {
    String blockID;
    List<Boolean> controls = new ArrayList<>();
    List<Boolean> forks = new ArrayList<>();
    List<Boolean> defaults = new ArrayList<>();
  }

  private static boolean accepted(TransactionCapsule tx, AccountStore accounts,
      DynamicPropertiesStore props) throws Exception {
    try {
      return tx.validateSignature(accounts, props);
    } catch (ValidateSignatureException e) {
      return false;
    }
  }

  public static Result run(Input input) throws Exception {
    CommonAdmissionProbe.registerContracts();
    BlockCapsule block = new BlockCapsule(Hex.decode(input.block));
    if (!block.calcMerkleRoot().equals(block.getMerkleRoot())) {
      throw new IllegalArgumentException("wrong signature control block");
    }
    Result out = new Result();
    out.blockID = block.getBlockId().toString();
    ChainBaseManager chain = Mockito.mock(ChainBaseManager.class);
    DynamicPropertiesStore props = Mockito.mock(DynamicPropertiesStore.class);
    Mockito.when(chain.getDynamicPropertiesStore()).thenReturn(props);
    // Skip initialization of unrelated fork versions. The actual pass()
    // implementation reads the controlled parent clock and vote vector.
    Mockito.when(props.getLatestVersion()).thenReturn(37);
    ForkController fork = new ForkController();
    fork.init(chain);
    try (MockedStatic<ForkController> factory = Mockito.mockStatic(ForkController.class)) {
      factory.when(ForkController::instance).thenReturn(fork);
      AccountStore defaults = Mockito.mock(AccountStore.class);
      Mockito.when(defaults.get(Mockito.any(byte[].class))).thenAnswer(call -> {
        byte[] owner = call.getArgument(0);
        if (owner.length != 21) {
          throw new IllegalArgumentException("missing owner");
        }
        return new AccountCapsule(Protocol.Account.newBuilder()
            .setAddress(com.google.protobuf.ByteString.copyFrom(owner)).build());
      });
      byte[] votes = new byte[27];
      Arrays.fill(votes, (byte) 1);
      Mockito.when(props.getTotalSignNum()).thenReturn(5);
      Mockito.when(props.getLatestBlockHeaderTimestamp()).thenReturn(block.getTimeStamp() - 3000);
      Mockito.when(props.getMaintenanceTimeInterval()).thenReturn(21600000L);
      Mockito.when(props.statsByVersion(27)).thenReturn(votes);
      for (TransactionCapsule tx : block.getTransactions()) {
        out.defaults.add(accepted(tx, defaults, props));
      }
      for (Control c : input.controls) {
        Mockito.when(props.getLatestBlockHeaderTimestamp()).thenReturn(c.parentMS);
        Mockito.when(props.getMaintenanceTimeInterval()).thenReturn(c.interval);
        Mockito.when(props.getTotalSignNum()).thenReturn(c.limit);
        Mockito.when(props.statsByVersion(27)).thenReturn(c.stats.isEmpty() ? null : Hex.decode(c.stats));
        Mockito.when(props.getActiveDefaultOperations()).thenReturn(Hex.decode(c.defaultOps));
        AccountStore store = Mockito.mock(AccountStore.class);
        TransactionCapsule tx = new TransactionCapsule(Protocol.Transaction.parseFrom(Hex.decode(c.wire)));
        if (!c.account.isEmpty()) {
          AccountCapsule a = new AccountCapsule(Protocol.Account.parseFrom(Hex.decode(c.account)));
          if (!Arrays.equals(a.getAddress().toByteArray(), tx.getOwnerAddress())) {
            throw new IllegalArgumentException("unbound permission control");
          }
          Mockito.when(store.get(a.getAddress().toByteArray())).thenReturn(a);
        }
        out.forks.add(fork.pass(ForkBlockVersionEnum.VERSION_4_7_1));
        out.controls.add(accepted(tx, store, props));
      }
    }
    return out;
  }

  private PermissionProbe() {}
}
