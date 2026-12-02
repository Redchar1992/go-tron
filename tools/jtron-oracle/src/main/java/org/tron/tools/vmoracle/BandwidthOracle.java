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
import org.tron.core.store.AssetIssueStore;
import org.tron.core.store.AssetIssueV2Store;
import org.tron.core.store.DynamicPropertiesStore;
import org.tron.core.utils.TransactionRegister;
import org.tron.protos.Protocol.AccountType;
import org.tron.protos.Protocol.Transaction;

/** Execute the original processor. The driver supplies raw stores, never a lane or expected fee. */
final class BandwidthOracle {
  static final class Stock {
    String name, payer, issue, mirror, issuer;
    boolean legacyAsset;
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
    String account, issue, mirror, issuer;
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
  private byte[] owner, payerBytes, issueBytes, mirrorBytes, issuerBytes, issuerKey;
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
    AssetIssueStore legacy = Mockito.mock(AssetIssueStore.class);
    // Ordinary account-lane controls have no sponsored stock. For issuer controls
    // both stores deserialize real capsules on each get and preserve exact put bytes.
    AssetIssueCapsule zeroLimit = Mockito.mock(AssetIssueCapsule.class);
    Mockito.when(assets.get(Mockito.any(byte[].class))).thenAnswer(i ->
        issueBytes == null ? zeroLimit : readIssue(i.getArgument(0), true));
    Mockito.when(legacy.get(Mockito.any(byte[].class))).thenAnswer(i -> readIssue(i.getArgument(0), false));
    Mockito.doAnswer(i -> putIssue(i.getArgument(0), i.getArgument(1), true))
        .when(assets).put(Mockito.any(byte[].class), Mockito.any(AssetIssueCapsule.class));
    Mockito.doAnswer(i -> putIssue(i.getArgument(0), i.getArgument(1), false))
        .when(legacy).put(Mockito.any(byte[].class), Mockito.any(AssetIssueCapsule.class));
    Mockito.when(chain.getAssetIssueStore()).thenReturn(legacy);
    Mockito.when(chain.getDynamicPropertiesStore()).thenReturn(props);
    Mockito.when(chain.getAssetIssueV2Store()).thenReturn(assets);
    Mockito.when(chain.getAccountStore()).thenReturn(accounts);
    BlockCapsule genesis = Mockito.mock(BlockCapsule.class);
    Mockito.when(genesis.getTimeStamp()).thenAnswer(i -> input.genesisTimestamp);
    Mockito.when(chain.getGenesisBlock()).thenReturn(genesis);
    Mockito.when(chain.getHeadSlot()).thenCallRealMethod();
    Mockito.when(chain.getHeadBlockTimeStamp()).thenAnswer(i -> input.parentTimestamp);
    Mockito.when(props.getLatestBlockHeaderTimestamp()).thenAnswer(i -> input.parentTimestamp);
    Mockito.when(props.getAllowSameTokenName()).thenAnswer(i -> stock.legacyAsset ? 0L : 1L);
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
      if (Arrays.equals(key, issuerKey)) {
        return new AccountCapsule(issuerBytes);
      }
      return input.creates ? null : new AccountCapsule(ByteString.copyFrom(key), AccountType.Normal);
    });
    Mockito.doAnswer(i -> {
      byte[] key = i.getArgument(0);
      AccountCapsule a = i.getArgument(1);
      if (Arrays.equals(key, owner)) {
        payerBytes = a.getData();
      } else if (Arrays.equals(key, issuerKey)) {
        issuerBytes = a.getData();
      } else {
        throw new IllegalStateException("unexpected account write");
      }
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

  private AssetIssueCapsule readIssue(byte[] key, boolean v2) {
    byte[] raw = v2 && stock.legacyAsset ? mirrorBytes : issueBytes;
    if (raw == null || (!stock.legacyAsset && !v2)) {
      return null;
    }
    AssetIssueCapsule a = new AssetIssueCapsule(raw);
    return Arrays.equals(key, v2 ? a.createDbV2Key() : a.createDbKey()) ? a : null;
  }

  private Object putIssue(byte[] key, AssetIssueCapsule a, boolean v2) {
    if (readIssue(key, v2) == null || !Arrays.equals(key, v2 ? a.createDbV2Key() : a.createDbKey())) {
      throw new IllegalStateException("unexpected asset write");
    }
    if (v2 && stock.legacyAsset) {
      mirrorBytes = a.getData();
    } else {
      issueBytes = a.getData();
    }
    return null;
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
      issueBytes = s.issue == null ? null : Hex.decode(s.issue);
      mirrorBytes = s.mirror == null ? null : Hex.decode(s.mirror);
      issuerBytes = s.issuer == null ? null : Hex.decode(s.issuer);
      issuerKey = issuerBytes == null ? null : new AccountCapsule(issuerBytes).createDbKey();
      if (Arrays.equals(owner, issuerKey) && !Arrays.equals(payerBytes, issuerBytes)) {
        throw new IllegalArgumentException("two values for one aliased account key");
      }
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
        if (issueBytes != null) { bill.issue = Hex.toHexString(issueBytes); }
        if (mirrorBytes != null) { bill.mirror = Hex.toHexString(mirrorBytes); }
        if (issuerBytes != null) { bill.issuer = Hex.toHexString(Arrays.equals(owner, issuerKey) ? payerBytes : issuerBytes); }
        bill.publicUsage = publicUsage;
        bill.publicSlot = publicSlot;
        steps.add(bill);
      }
      result.runs.add(steps);
    }
    return result;
  }
}
