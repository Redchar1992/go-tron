package org.tron.tools.vmoracle;

import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import org.bouncycastle.util.encoders.Hex;
import org.mockito.Mockito;
import org.tron.core.ChainBaseManager;
import org.tron.core.actuator.AbstractActuator;
import org.tron.core.actuator.DelegateResourceActuator;
import org.tron.core.actuator.UnDelegateResourceActuator;
import org.tron.core.capsule.AccountCapsule;
import org.tron.core.capsule.BlockCapsule;
import org.tron.core.capsule.DelegatedResourceAccountIndexCapsule;
import org.tron.core.capsule.DelegatedResourceCapsule;
import org.tron.core.capsule.TransactionCapsule;
import org.tron.core.capsule.TransactionResultCapsule;
import org.tron.core.db.EnergyProcessor;
import org.tron.core.exception.ContractValidateException;
import org.tron.core.store.AccountStore;
import org.tron.core.store.DelegatedResourceAccountIndexStore;
import org.tron.core.store.DelegatedResourceStore;
import org.tron.core.store.DynamicPropertiesStore;
import org.tron.protos.Protocol.Transaction;
import org.tron.protos.Protocol.Transaction.Contract;

/** Native validate + execute; only the bytes underlying the three store tables are substituted. */
final class DelegationOracle {
  static final class Input {
    long parentMS;
    List<String> signed;
    List<Stock> stocks;
  }

  static final class Stock {
    String name;
    // Optional historical charge, before the signed recall. Not a target bill.
    String energyPayer;
    long chargeMS, chargeEnergy;
    Map<String,String> accounts, resources, edges;
    long netLimit, netWeight, energyLimit, energyWeight, delay, cancel, dr, maxLock;
  }

  static final class Step {
    String txID, afterCharge;
    boolean accepted;
    Map<String,String> accounts, resources, edges;
  }

  private static final DelegationOracle INSTANCE = new DelegationOracle();
  private final ChainBaseManager chain = Mockito.mock(ChainBaseManager.class);
  private long timestamp;
  private Stock p;
  private Map<String,String> accounts, resources, edges;

  private DelegationOracle() {
    // AbstractActuator registers its type in the native registry, as at node startup.
    NativeAPI.allowNativeActuators();
    DynamicPropertiesStore props = Mockito.mock(DynamicPropertiesStore.class);
    BlockCapsule genesis = Mockito.mock(BlockCapsule.class);
    Mockito.when(chain.getGenesisBlock()).thenReturn(genesis); // mainnet genesis timestamp zero
    Mockito.when(chain.getHeadBlockTimeStamp()).thenAnswer(i -> timestamp);
    Mockito.when(chain.getHeadSlot()).thenCallRealMethod();
    Mockito.when(chain.getDynamicPropertiesStore()).thenReturn(props);
    Mockito.when(props.getLatestBlockHeaderTimestamp()).thenAnswer(i -> timestamp);
    Mockito.when(props.getAllowDelegateResource()).thenAnswer(i -> p.dr);
    Mockito.when(props.getUnfreezeDelayDays()).thenAnswer(i -> p.delay);
    Mockito.when(props.getAllowCancelAllUnfreezeV2()).thenAnswer(i -> p.cancel);
    Mockito.when(props.getMaxDelegateLockPeriod()).thenAnswer(i -> p.maxLock);
    Mockito.when(props.supportDR()).thenCallRealMethod();
    Mockito.when(props.supportUnfreezeDelay()).thenCallRealMethod();
    Mockito.when(props.supportAllowCancelAllUnfreezeV2()).thenCallRealMethod();
    Mockito.when(props.supportMaxDelegateLockPeriod()).thenCallRealMethod();
    Mockito.when(props.getTotalNetLimit()).thenAnswer(i -> p.netLimit);
    Mockito.when(props.getTotalNetWeight()).thenAnswer(i -> p.netWeight);
    Mockito.when(props.getTotalEnergyCurrentLimit()).thenAnswer(i -> p.energyLimit);
    Mockito.when(props.getTotalEnergyWeight()).thenAnswer(i -> p.energyWeight);
    AccountStore as = Mockito.mock(AccountStore.class);
    DelegatedResourceStore rs = Mockito.mock(DelegatedResourceStore.class);
    DelegatedResourceAccountIndexStore ix = Mockito.mock(DelegatedResourceAccountIndexStore.class);
    Mockito.when(chain.getAccountStore()).thenReturn(as);
    Mockito.when(chain.getDelegatedResourceStore()).thenReturn(rs);
    Mockito.when(chain.getDelegatedResourceAccountIndexStore()).thenReturn(ix);
    Mockito.when(as.get(Mockito.any(byte[].class))).thenAnswer(i -> {
      String value = accounts.get(key(i.getArgument(0)));
      return value == null ? null : new AccountCapsule(Hex.decode(value));
    });
    Mockito.when(rs.get(Mockito.any(byte[].class))).thenAnswer(i -> {
      String value = resources.get(key(i.getArgument(0)));
      return value == null ? null : new DelegatedResourceCapsule(Hex.decode(value));
    });
    Mockito.doAnswer(i -> {accounts.put(key(i.getArgument(0)), key(((AccountCapsule)i.getArgument(1)).getData())); return null;})
        .when(as).put(Mockito.any(byte[].class),Mockito.any(AccountCapsule.class));
    Mockito.doAnswer(i -> {resources.put(key(i.getArgument(0)), key(((DelegatedResourceCapsule)i.getArgument(1)).getData())); return null;})
        .when(rs).put(Mockito.any(byte[].class),Mockito.any(DelegatedResourceCapsule.class));
    Mockito.doAnswer(i -> {edges.put(key(i.getArgument(0)), key(((DelegatedResourceAccountIndexCapsule)i.getArgument(1)).getData())); return null;})
        .when(ix).put(Mockito.any(byte[].class),Mockito.any(DelegatedResourceAccountIndexCapsule.class));
    Mockito.doAnswer(i -> {resources.remove(key(i.getArgument(0))); return null;}).when(rs).delete(Mockito.any(byte[].class));
    Mockito.doAnswer(i -> {edges.remove(key(i.getArgument(0))); return null;}).when(ix).delete(Mockito.any(byte[].class));
    Mockito.doCallRealMethod().when(rs).unLockExpireResource(Mockito.any(byte[].class),Mockito.any(byte[].class),Mockito.anyLong());
    Mockito.doCallRealMethod().when(ix).delegateV2(Mockito.any(byte[].class),Mockito.any(byte[].class),Mockito.anyLong());
    Mockito.doCallRealMethod().when(ix).unDelegateV2(Mockito.any(byte[].class),Mockito.any(byte[].class));
  }

  private static String key(byte[] bytes) { return Hex.toHexString(bytes); }
  static final class Result { List<List<Step>> runs; }
  static Result run(Input input) throws Exception {
    Result r = new Result();
    r.runs = INSTANCE.compare(input);
    return r;
  }

  private String priorCharge(Input in) throws Exception {
    if (p.energyPayer == null && p.chargeMS == 0 && p.chargeEnergy == 0) {
      return null;
    }
    if (p.energyPayer == null || in.signed.size() != 1 || p.chargeMS <= 0
        || p.chargeMS >= in.parentMS || p.chargeMS % 3000 != 0 || p.chargeEnergy <= 0) {
      throw new IllegalArgumentException("invalid prior charge");
    }
    timestamp = p.chargeMS;
    try {
      AccountCapsule payer = chain.getAccountStore().get(Hex.decode(p.energyPayer));
      EnergyProcessor meter = new EnergyProcessor(chain.getDynamicPropertiesStore(),
          chain.getAccountStore());
      if (payer == null || meter.getAccountLeftEnergyFromFreeze(payer) < p.chargeEnergy
          || !meter.useEnergy(payer, p.chargeEnergy, chain.getHeadSlot())) {
        throw new IllegalArgumentException("unfunded prior charge");
      }
      return accounts.get(p.energyPayer);
    } finally {
      timestamp = in.parentMS;
    }
  }

  private List<List<Step>> compare(Input in) throws Exception {
    if (in.signed == null || in.signed.size() == 0 || in.signed.size() > 200 || in.stocks == null || in.stocks.size() > 64) {
      throw new IllegalArgumentException("invalid delegation controls");
    }
    timestamp = in.parentMS;
    List<List<Step>> runs = new ArrayList<>();
    for (Stock stock : in.stocks) {
      p = stock;
      accounts = new HashMap<>(p.accounts);
      resources = new HashMap<>(p.resources);
      edges = new HashMap<>(p.edges);
      String charged = priorCharge(in);
      List<Step> steps = new ArrayList<>();
      for (String raw : in.signed) {
        TransactionCapsule signed = new TransactionCapsule(Transaction.parseFrom(Hex.decode(raw)));
        signed.setInBlock(true);
        Contract c = signed.getInstance().getRawData().getContract(0);
        AbstractActuator a;
        switch (c.getType()) {
          case DelegateResourceContract: a = new DelegateResourceActuator(); break;
          case UnDelegateResourceContract: a = new UnDelegateResourceActuator(); break;
          default: throw new IllegalArgumentException("not a delegation");
        }
        a.setAny(c.getParameter()).setChainBaseManager(chain).setTx(signed);
        Step s = new Step();
        s.afterCharge = charged;
        s.txID = signed.getTransactionId().toString();
        try {
          a.validate();
          s.accepted = true;
        } catch (ContractValidateException rejected) {
          s.accepted = false;
        }
        if (s.accepted) { a.execute(new TransactionResultCapsule()); }
        s.accounts = new HashMap<>(accounts);
        s.resources = new HashMap<>(resources);
        s.edges = new HashMap<>(edges);
        steps.add(s);
      }
      runs.add(steps);
    }
    return runs;
  }
}
