package org.tron.tools.vmoracle;

import com.google.protobuf.ByteString;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import org.tron.common.parameter.CommonParameter;
import java.util.List;
import org.bouncycastle.util.encoders.Hex;
import org.mockito.Mockito;
import org.tron.core.ChainBaseManager;
import org.tron.core.capsule.AccountCapsule;
import org.tron.core.capsule.AssetIssueCapsule;
import org.tron.core.capsule.BlockCapsule;
import org.tron.core.capsule.TransactionCapsule;
import org.tron.core.db.BandwidthProcessor;
import org.tron.core.db.TransactionTrace;
import org.tron.core.store.AccountStore;
import org.tron.core.store.AssetIssueV2Store;
import org.tron.core.store.DynamicPropertiesStore;
import org.tron.core.utils.TransactionRegister;
import org.tron.protos.Protocol.AccountType;
import org.tron.protos.Protocol.Transaction;

/** Execute the original processor. The driver supplies raw stores, never a lane or expected fee. */
final class BandwidthOracle {
  static final class Stock {
    String name, payer;
    long netLimit, netWeight, freeLimit, publicLimit, publicUsage, publicSlot, delayDays, cancelAll;
    int repeats;
  }

  static final class Input {
    List<Stock> stocks;
    String signed;
    long parentTimestamp, genesisTimestamp;
    boolean creates, supportVM;
    long bytePrice, createPrice, createRate;
  }

  static final class Bill {
    long units, fee, debit, publicUsage, publicSlot;
    boolean creation;
    String account;
  }

  static final class Result {
    String txID;
    List<List<Bill>> runs = new ArrayList<>();
  }

  private static final BandwidthOracle INSTANCE = new BandwidthOracle();
  private final BandwidthProcessor processor;
  private final TransactionTrace sink = Mockito.mock(TransactionTrace.class);
  private Input input;
  private Stock stock;
  private byte[] owner, payerBytes;
  private long publicUsage, publicSlot;
  private Bill bill;

  private BandwidthOracle() {
    // Manager.init registers native contract parameter types; without this, getOwner()
    // silently returns an empty byte[] for a real Transfer/Delegate/UnDelegate.
    CommonParameter.getInstance().setActuatorSet(Collections.emptySet());
    TransactionRegister.registerActuator();
    ChainBaseManager chain = Mockito.mock(ChainBaseManager.class);
    DynamicPropertiesStore props = Mockito.mock(DynamicPropertiesStore.class);
    AccountStore accounts = Mockito.mock(AccountStore.class);
    AssetIssueV2Store assets = Mockito.mock(AssetIssueV2Store.class);
    // No issue in these controls offers issuer-sponsored TRC10 bandwidth.
    AssetIssueCapsule asset = Mockito.mock(AssetIssueCapsule.class);
    Mockito.when(assets.get(Mockito.any(byte[].class))).thenReturn(asset);
    Mockito.when(chain.getDynamicPropertiesStore()).thenReturn(props);
    Mockito.when(chain.getAssetIssueV2Store()).thenReturn(assets);
    Mockito.when(chain.getAccountStore()).thenReturn(accounts);
    BlockCapsule genesis = Mockito.mock(BlockCapsule.class);
    Mockito.when(genesis.getTimeStamp()).thenAnswer(i -> input.genesisTimestamp);
    Mockito.when(chain.getGenesisBlock()).thenReturn(genesis);
    Mockito.when(chain.getHeadSlot()).thenCallRealMethod();
    Mockito.when(chain.getHeadBlockTimeStamp()).thenAnswer(i -> input.parentTimestamp);
    Mockito.when(props.getLatestBlockHeaderTimestamp()).thenAnswer(i -> input.parentTimestamp);
    Mockito.when(props.getAllowSameTokenName()).thenReturn(1L);
    Mockito.when(props.supportVM()).thenAnswer(i -> input.supportVM);
    Mockito.when(props.getTransactionFee()).thenAnswer(i -> input.bytePrice);
    Mockito.when(props.getCreateAccountFee()).thenAnswer(i -> input.createPrice);
    Mockito.when(props.getCreateNewAccountBandwidthRate()).thenAnswer(i -> input.createRate);
    Mockito.when(props.getTotalNetLimit()).thenAnswer(i -> stock.netLimit);
    Mockito.when(props.getTotalNetWeight()).thenAnswer(i -> stock.netWeight);
    Mockito.when(props.getFreeNetLimit()).thenAnswer(i -> stock.freeLimit);
    Mockito.when(props.getPublicNetLimit()).thenAnswer(i -> stock.publicLimit);
    Mockito.when(props.getPublicNetUsage()).thenAnswer(i -> publicUsage);
    Mockito.when(props.getPublicNetTime()).thenAnswer(i -> publicSlot);
    Mockito.doAnswer(i -> { publicUsage = i.getArgument(0); return null; })
        .when(props).savePublicNetUsage(Mockito.anyLong());
    Mockito.doAnswer(i -> { publicSlot = i.getArgument(0); return null; })
        .when(props).savePublicNetTime(Mockito.anyLong());
    Mockito.when(props.getUnfreezeDelayDays()).thenAnswer(i -> stock.delayDays);
    Mockito.when(props.getAllowCancelAllUnfreezeV2()).thenAnswer(i -> stock.cancelAll);
    Mockito.when(props.supportUnfreezeDelay()).thenCallRealMethod();
    Mockito.when(props.supportAllowCancelAllUnfreezeV2()).thenCallRealMethod();
    Mockito.when(props.supportBlackHoleOptimization()).thenReturn(true);
    Mockito.when(accounts.get(Mockito.any(byte[].class))).thenAnswer(i -> {
      byte[] key = i.getArgument(0);
      if (Arrays.equals(key, owner)) {
        return new AccountCapsule(payerBytes);
      }
      return input.creates ? null : new AccountCapsule(ByteString.copyFrom(key), AccountType.Normal);
    });
    Mockito.doAnswer(i -> {
      byte[] key = i.getArgument(0);
      if (!Arrays.equals(key, owner)) {
        throw new IllegalStateException("unexpected non-payer write");
      }
      AccountCapsule a = i.getArgument(1);
      payerBytes = a.getData();
      return null;
    }).when(accounts).put(Mockito.any(byte[].class), Mockito.any(AccountCapsule.class));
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
    if (owner.length != 21 || owner[0] != 0x41) {
      throw new IllegalArgumentException("signed owner not resolved by java-tron registry");
    }
    Result result = new Result();
    result.txID = tx.getTransactionId().toString();
    for (Stock s : input.stocks) {
      stock = s;
      payerBytes = Hex.decode(s.payer);
      if (!Arrays.equals(new AccountCapsule(payerBytes).createDbKey(), owner)
          || s.repeats < 1 || s.repeats > 2) {
        throw new IllegalArgumentException("invalid counterfactual payer or repeat count");
      }
      publicUsage = s.publicUsage;
      publicSlot = s.publicSlot;
      List<Bill> steps = new ArrayList<>();
      for (int step = 0; step < s.repeats; step++) {
        long before = new AccountCapsule(payerBytes).getBalance();
        bill = new Bill();
        processor.consume(tx, sink);
        bill.debit = before - new AccountCapsule(payerBytes).getBalance();
        bill.account = Hex.toHexString(payerBytes);
        bill.publicUsage = publicUsage;
        bill.publicSlot = publicSlot;
        steps.add(bill);
      }
      result.runs.add(steps);
    }
    return result;
  }
}
