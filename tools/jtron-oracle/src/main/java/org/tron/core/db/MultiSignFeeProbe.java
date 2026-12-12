package org.tron.core.db;

import com.google.protobuf.ByteString;
import java.util.Arrays;
import org.mockito.Mockito;
import org.tron.core.capsule.AccountCapsule;
import org.tron.core.capsule.ReceiptCapsule;
import org.tron.core.capsule.TransactionCapsule;
import org.tron.core.exception.AccountResourceInsufficientException;
import org.tron.core.store.AccountStore;
import org.tron.core.store.DynamicPropertiesStore;
import org.tron.protos.Protocol;

/**
 * Execute the real Manager charge against a fresh, controlled post-bandwidth
 * balance. No target receipt, real resource stock or presumed permission.
 */
final class MultiSignFeeProbe {
  private final Manager manager = Mockito.mock(Manager.class);
  private final TransactionTrace trace = Mockito.mock(TransactionTrace.class);
  private AccountCapsule current;
  private ReceiptCapsule receipt;
  private long burned;
  private int writes;

  MultiSignFeeProbe(long fee) throws Exception {
    if (fee <= 0 || fee == Long.MAX_VALUE) {
      throw new IllegalArgumentException("missing or invalid fee policy");
    }
    AccountStore accounts = Mockito.mock(AccountStore.class);
    DynamicPropertiesStore props = Mockito.mock(DynamicPropertiesStore.class);
    Mockito.when(manager.getAccountStore()).thenReturn(accounts);
    Mockito.when(manager.getDynamicPropertiesStore()).thenReturn(props);
    Mockito.when(props.getMultiSignFee()).thenReturn(fee);
    Mockito.when(props.supportBlackHoleOptimization()).thenReturn(true);
    Mockito.when(trace.getReceipt()).thenAnswer(call -> receipt);
    Mockito.when(accounts.get(Mockito.any(byte[].class))).thenAnswer(call -> {
      if (!Arrays.equals(current.getAddress().toByteArray(), (byte[]) call.getArgument(0))) {
        throw new IllegalStateException("fee lookup for another account");
      }
      return current;
    });
    Mockito.doAnswer(call -> {
      if (!Arrays.equals(current.getAddress().toByteArray(), (byte[]) call.getArgument(0))
          || current != call.getArgument(1)) {
        throw new IllegalStateException("foreign fee write");
      }
      writes++;
      return null;
    }).when(accounts).put(Mockito.any(byte[].class), Mockito.any(AccountCapsule.class));
    Mockito.doAnswer(call -> {
      burned = Math.addExact(burned, (long) call.getArgument(0));
      return null;
    }).when(props).burnTrx(Mockito.anyLong());
    Mockito.doCallRealMethod().when(manager).consumeMultiSignFee(
        Mockito.any(TransactionCapsule.class), Mockito.any(TransactionTrace.class));
  }

  // Return -1 only for an insufficient balance, with no partial side effects.
  long charge(TransactionCapsule tx, long balance) throws Exception {
    current = new AccountCapsule(Protocol.Account.newBuilder()
        .setAddress(ByteString.copyFrom(tx.getOwnerAddress())).setBalance(balance).build());
    receipt = new ReceiptCapsule(tx.getTransactionId());
    burned = 0;
    writes = 0;
    boolean insufficient = false;
    try {
      manager.consumeMultiSignFee(tx, trace);
    } catch (AccountResourceInsufficientException e) {
      insufficient = true;
    }
    long debit = balance - current.getBalance();
    if (debit < 0 || debit > balance || burned != debit || receipt.getMultiSignFee() != debit
        || writes != (debit == 0 ? 0 : 1) || (insufficient && debit != 0)) {
      throw new IllegalStateException("payer, account writes, burned amount and receipt differ");
    }
    return insufficient ? -1 : debit;
  }
}
