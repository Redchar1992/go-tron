import com.google.protobuf.ByteString;
import java.lang.reflect.Method;
import java.nio.ByteBuffer;
import java.nio.charset.StandardCharsets;
import java.util.HashMap;
import java.util.Map;
import org.mockito.Mockito;
import org.tron.common.parameter.CommonParameter;
import org.tron.common.utils.ForkController;
import org.tron.common.utils.Sha256Hash;
import org.tron.core.ChainBaseManager;
import org.tron.core.capsule.AccountCapsule;
import org.tron.core.capsule.BytesCapsule;
import org.tron.core.capsule.ReceiptCapsule;
import org.tron.core.db.BandwidthProcessor;
import org.tron.core.db.EnergyProcessor;
import org.tron.core.db.TransactionTrace;
import org.tron.core.store.AccountStore;
import org.tron.core.store.DynamicPropertiesStore;
import org.tron.protos.Protocol.Account;
import org.tron.protos.Protocol.Transaction.Result.contractResult;

/** Small control for the pinned v37 release jar. No node or native database is started. */
public final class FeeLedgerCheck {
  private static final Map<String, byte[]> rows = new HashMap<>();
  private static void seed(String key, long value) {
    rows.put(key, ByteBuffer.allocate(8).putLong(value).array());
  }
  private static void check(boolean ok, String stage) {
    if (!ok) throw new AssertionError(stage);
  }
  private static void stocks(long burn, long ordinary, long creation) {
    check(ByteBuffer.wrap(rows.get("BURN_TRX_AMOUNT")).getLong() == burn, "burn");
    check(ByteBuffer.wrap(rows.get("TOTAL_TRANSACTION_COST")).getLong() == ordinary, "ordinary");
    check(ByteBuffer.wrap(rows.get("TOTAL_CREATE_ACCOUNT_COST")).getLong() == creation, "creation");
  }

  public static void main(String[] args) throws Exception {
    check(CommonParameter.getInstance().getAllowTransactionFeePool() == 0, "release fee-pool default");
    seed("ALLOW_TRANSACTION_FEE_POOL", 0); seed("ALLOW_BLACKHOLE_OPTIMIZATION", 1);
    seed("BURN_TRX_AMOUNT", 73); seed("TOTAL_TRANSACTION_COST", 41);
    seed("TOTAL_CREATE_ACCOUNT_COST", 29); seed("latest_block_header_timestamp", 3000);
    seed("TRANSACTION_FEE", 2); seed("CREATE_ACCOUNT_FEE", 100000); seed("ENERGY_FEE", 100);
    seed("CONSENSUS_LOGIC_OPTIMIZATION", 0); seed("ALLOW_TVM_FREEZE", 0);
    seed("UNFREEZE_DELAY_DAYS", 0);

    // Mock only raw property storage. All routing, counter reads/adds, raw key
    // selection and long encoding are methods of the original released classes.
    DynamicPropertiesStore p = Mockito.mock(DynamicPropertiesStore.class, Mockito.CALLS_REAL_METHODS);
    Mockito.doAnswer(i -> {
      String key = new String(i.<byte[]>getArgument(0), StandardCharsets.US_ASCII);
      byte[] bytes = rows.get(key);
      if (bytes == null) throw new AssertionError("unseeded control key: " + key);
      return new BytesCapsule(bytes);
    }).when(p).getUnchecked(Mockito.any(byte[].class));
    Mockito.doAnswer(i -> {
      String key = new String(i.<byte[]>getArgument(0), StandardCharsets.US_ASCII);
      if (!rows.containsKey(key)) throw new AssertionError("unexpected control write: " + key);
      rows.put(key, i.<BytesCapsule>getArgument(1).getData());
      return null;
    }).when(p).put(Mockito.any(byte[].class), Mockito.any(BytesCapsule.class));

    ChainBaseManager chain = Mockito.mock(ChainBaseManager.class);
    AccountStore accounts = Mockito.mock(AccountStore.class);
    Mockito.when(chain.getDynamicPropertiesStore()).thenReturn(p);
    Mockito.when(chain.getAccountStore()).thenReturn(accounts);
    byte[] address = new byte[21]; address[0] = 0x41;
    AccountCapsule payer = new AccountCapsule(
        Account.newBuilder().setAddress(ByteString.copyFrom(address)).setBalance(2000000).build());
    TransactionTrace trace = Mockito.mock(TransactionTrace.class);
    BandwidthProcessor bw = new BandwidthProcessor(chain);
    Method pay = BandwidthProcessor.class.getDeclaredMethod("useTransactionFee",
        AccountCapsule.class, long.class, TransactionTrace.class);
    pay.setAccessible(true);
    check((Boolean) pay.invoke(bw, payer, 3L, trace), "ordinary payment");
    stocks(79, 47, 29);
    check(bw.consumeFeeForCreateNewAccount(payer, trace), "fixed creation payment");
    stocks(100079, 47, 100029);
    EnergyProcessor energy = Mockito.mock(EnergyProcessor.class); // no stake
    ForkController fork = Mockito.mock(ForkController.class); // no adaptive energy
    for (contractResult result : new contractResult[] {contractResult.SUCCESS, contractResult.OUT_OF_ENERGY}) {
      ReceiptCapsule r = new ReceiptCapsule(Sha256Hash.ZERO_HASH);
      r.setEnergyUsageTotal(66); r.setResult(result);
      r.payEnergyBill(p, accounts, fork, payer, payer, 100, 0, energy, 1);
      check(r.getEnergyFee() == 6600, result.name());
    }
    stocks(113279, 47, 100029);
    check(!(Boolean) pay.invoke(bw, payer, 1000000L, trace), "insufficient balance");
    stocks(113279, 47, 100029);
    check(payer.getBalance() == 1886794, "payer");
    System.out.println("PASS native fee control: burn=113279 ordinary=47 creation=100029 payer=1886794");
  }
}
