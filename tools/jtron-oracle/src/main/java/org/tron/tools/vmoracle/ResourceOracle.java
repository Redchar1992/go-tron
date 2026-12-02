package org.tron.tools.vmoracle;

import com.google.protobuf.ByteString;
import org.mockito.Mockito;
import org.tron.common.parameter.CommonParameter;
import org.tron.common.utils.ForkController;
import org.tron.core.actuator.VMActuator;
import org.tron.core.capsule.AccountCapsule;
import org.tron.core.capsule.ContractCapsule;
import org.tron.core.capsule.ReceiptCapsule;
import org.tron.core.db.EnergyProcessor;
import org.tron.core.store.AccountStore;
import org.tron.core.store.DynamicPropertiesStore;
import org.tron.core.vm.config.VMConfig;
import org.tron.core.vm.repository.Repository;
import org.tron.protos.contract.SmartContractOuterClass.TriggerSmartContract;

/** Run the pinned budget and settlement code; only the backing stores are in memory. */
final class ResourceOracle {
  private final Repository repository;
  private final AccountCapsule caller;
  private final AccountCapsule origin;
  private final ReceiptCapsule bill = new ReceiptCapsule(null);
  private final int callerPercent;
  private final long originCap;
  final long limit;

  ResourceOracle(OracleTypes.Request r, Repository repository, byte[] owner, byte[] address,
      boolean create) throws Exception {
    this.repository = repository;
    this.caller = repository.getAccount(owner);
    if (caller == null) {
      throw new IllegalArgumentException("missing fixture caller account");
    }
    OracleTypes.Account callee = r.world.accounts.get(r.tx.contract);
    if (create || callee == null || callee.contract == null) {
      // No deployer terms requested: an explicit caller-only model, not an archive claim.
      origin = caller;
      callerPercent = 100;
      originCap = 0;
    } else {
      ContractCapsule c = repository.getContract(address);
      origin = repository.getAccount(c.getOriginAddress());
      callerPercent = (int)c.getConsumeUserResourcePercent(VMConfig.disableJavaLangMath());
      originCap = c.getOriginEnergyLimit();
    }
    long forkParent = 4_727_890L;
    CommonParameter.getInstance().setBlockNumForEnergyLimit(forkParent);
    VMConfig.initVmHardFork(ReceiptCapsule.checkForEnergyLimit(repository.getDynamicPropertiesStore()));
    VMActuator actuator = new VMActuator(false);
    CreationOracle.setInput(actuator, "rootRepository", repository);
    TriggerSmartContract trigger = TriggerSmartContract.newBuilder()
        .setOwnerAddress(ByteString.copyFrom(owner)).setContractAddress(ByteString.copyFrom(address)).build();
    // With no freeze-window reservation side effects, the actual VMActuator still performs
    // the exact feeLimit, available-collateral, percentage, origin cap and checked arithmetic.
    limit = actuator.getTotalEnergyLimit(origin, caller, trigger, r.tx.feeLimit, r.tx.callValue);
    bill.setCallerEnergyLeft(repository.getAccountLeftEnergyFromFreeze(caller));
    if (origin != null) {
      bill.setOriginEnergyLeft(repository.getAccountLeftEnergyFromFreeze(origin));
    }
  }

  void settle(OracleTypes.Execution e) throws Exception {
    DynamicPropertiesStore props = repository.getDynamicPropertiesStore();
    EnergyProcessor processor = Mockito.mock(EnergyProcessor.class);
    Mockito.when(processor.getAccountLeftEnergyFromFreeze(Mockito.any(AccountCapsule.class)))
        .thenAnswer(inv -> repository.getAccountLeftEnergyFromFreeze(inv.getArgument(0)));
    // useEnergy() writes the account's recovery window in a live store. This oracle compares
    // the bill only; it does not attest the persisted window or the burn/pool store.
    bill.setEnergyUsageTotal(e.energyUsed);
    bill.payEnergyBill(props, Mockito.mock(AccountStore.class), Mockito.mock(ForkController.class), origin, caller,
        100 - callerPercent, originCap, processor, repository.getHeadSlot());
    e.energyLimit = limit;
    e.energyFee = bill.getEnergyFee();
    e.originEnergyUsage = bill.getOriginEnergyUsage();
    e.callerEnergyUsage = bill.getEnergyUsage();
  }
}
