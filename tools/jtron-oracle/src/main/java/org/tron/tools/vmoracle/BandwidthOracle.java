package org.tron.tools.vmoracle;

import com.google.protobuf.ByteString;
import java.util.Arrays;
import org.bouncycastle.util.encoders.Hex;
import org.mockito.Mockito;
import org.tron.core.ChainBaseManager;
import org.tron.core.capsule.AccountCapsule;
import org.tron.core.capsule.AssetIssueCapsule;
import org.tron.core.capsule.TransactionCapsule;
import org.tron.core.db.BandwidthProcessor;
import org.tron.core.db.TransactionTrace;
import org.tron.core.store.AccountStore;
import org.tron.core.store.AssetIssueV2Store;
import org.tron.core.store.DynamicPropertiesStore;
import org.tron.protos.Protocol.AccountType;
import org.tron.protos.Protocol.Transaction;

/** Original BandwidthProcessor, real signed capsules and two controlled resource stocks.
 * The wire request cannot carry a target receipt, resource-source label or expected fee. */
final class BandwidthOracle {
  static final class Input {
    String signed;
    long parentTimestamp;
    boolean creates;
    boolean supportVM;
    long bytePrice;
    long createPrice;
    long createRate;
  }

  static final class Bill {
    long units;
    long fee;
    long debit;
    long operationMs;
    boolean creation;
  }

  static final class Result {
    String txID;
    Bill covered;
    Bill burned;
  }

  private static final long BALANCE = 100_000_000_000L;
  private static final BandwidthOracle INSTANCE = new BandwidthOracle();

  private final BandwidthProcessor processor;
  private final TransactionTrace sink = Mockito.mock(TransactionTrace.class);
  private Input input;
  private byte[] owner;
  private AccountCapsule payer;
  private Bill bill;

  private BandwidthOracle() {
    ChainBaseManager chain = Mockito.mock(ChainBaseManager.class);
    DynamicPropertiesStore props = Mockito.mock(DynamicPropertiesStore.class);
    AccountStore accounts = Mockito.mock(AccountStore.class);
    AssetIssueV2Store assets = Mockito.mock(AssetIssueV2Store.class);
    // The public issuer pool is disabled in BOTH controls. This is not an issuer snapshot.
    AssetIssueCapsule asset = Mockito.mock(AssetIssueCapsule.class);
    Mockito.when(assets.get(Mockito.any(byte[].class))).thenReturn(asset);
    Mockito.when(chain.getDynamicPropertiesStore()).thenReturn(props);
    Mockito.when(chain.getAssetIssueV2Store()).thenReturn(assets);
    Mockito.when(chain.getAccountStore()).thenReturn(accounts);
    Mockito.when(chain.getHeadSlot()).thenReturn(1L);
    Mockito.when(chain.getHeadBlockTimeStamp()).thenAnswer(i -> input.parentTimestamp);
    Mockito.when(props.getLatestBlockHeaderTimestamp()).thenAnswer(i -> input.parentTimestamp);
    Mockito.when(props.getAllowSameTokenName()).thenReturn(1L);
    Mockito.when(props.supportVM()).thenAnswer(i -> input.supportVM);
    Mockito.when(props.getTransactionFee()).thenAnswer(i -> input.bytePrice);
    Mockito.when(props.getCreateAccountFee()).thenAnswer(i -> input.createPrice);
    Mockito.when(props.getCreateNewAccountBandwidthRate()).thenAnswer(i -> input.createRate);
    Mockito.when(props.getTotalNetLimit()).thenReturn(1_000_000L);
    Mockito.when(props.getTotalNetWeight()).thenReturn(1L);
    Mockito.when(props.supportBlackHoleOptimization()).thenReturn(true);
    Mockito.when(accounts.get(Mockito.any(byte[].class))).thenAnswer(i -> {
      byte[] key = i.getArgument(0);
      if (Arrays.equals(key, owner)) {
        return payer;
      }
      return input.creates ? null : new AccountCapsule(ByteString.copyFrom(key), AccountType.Normal);
    });
    Mockito.doAnswer(i -> {
      bill.units = i.getArgument(0); bill.fee = i.getArgument(1); return null;
    }).when(sink).setNetBill(Mockito.anyLong(), Mockito.anyLong());
    Mockito.doAnswer(i -> {
      bill.units = i.getArgument(0); bill.fee = i.getArgument(1); bill.creation = true; return null;
    }).when(sink).setNetBillForCreateNewAccount(Mockito.anyLong(), Mockito.anyLong());
    processor = new BandwidthProcessor(chain);
  }

  static Result run(Input request) throws Exception {
    return INSTANCE.compare(request);
  }

  private Result compare(Input request) throws Exception {
    input = request;
    TransactionCapsule tx = new TransactionCapsule(Transaction.parseFrom(Hex.decode(input.signed)));
    tx.setInBlock(true);
    owner = tx.getOwnerAddress();
    Result result = new Result();
    result.txID = tx.getTransactionId().toString();
    result.covered = consume(tx, true);
    result.burned = consume(tx, false);
    return result;
  }

  private Bill consume(TransactionCapsule tx, boolean covered) throws Exception {
    payer = new AccountCapsule(ByteString.copyFrom(owner), AccountType.Normal);
    payer.setBalance(BALANCE);
    if (covered) {
      payer.setFrozen(1_000_000L, 0);
    }
    bill = new Bill();
    processor.consume(tx, sink);
    bill.debit = BALANCE - payer.getBalance();
    bill.operationMs = payer.getLatestOperationTime();
    return bill;
  }
}
