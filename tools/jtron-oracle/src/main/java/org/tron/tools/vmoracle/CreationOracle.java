package org.tron.tools.vmoracle;

import java.lang.reflect.Field;
import java.util.Arrays;
import org.bouncycastle.util.encoders.Hex;
import org.tron.common.runtime.InternalTransaction;
import org.tron.common.runtime.ProgramResult;
import org.tron.common.utils.WalletUtil;
import org.tron.core.actuator.VMActuator;
import org.tron.core.capsule.ContractCapsule;
import org.tron.core.capsule.TransactionCapsule;
import org.tron.core.db.TransactionContext;
import org.tron.core.vm.config.VMConfig;
import org.tron.core.vm.program.Program;
import org.tron.core.vm.program.ProgramPrecompile;
import org.tron.core.vm.repository.Repository;
import org.tron.protos.Protocol.AccountType;
import org.tron.protos.Protocol.Transaction;
import org.tron.protos.contract.SmartContractOuterClass.CreateSmartContract;

/** Pinned VMActuator.execute on an in-memory repository, not a second deposit calculator. */
final class CreationOracle {
  final Transaction signed;
  final CreateSmartContract deployment;
  final byte[] address;
  final byte[] initcode;

  CreationOracle(OracleTypes.Tx tx, byte[] owner) throws Exception {
    signed = Transaction.parseFrom(Hex.decode(tx.signedTransaction));
    deployment = ContractCapsule.getSmartContractFromTransaction(signed);
    if (deployment == null || !Arrays.equals(owner, deployment.getOwnerAddress().toByteArray())
        || !Arrays.equals(owner, deployment.getNewContract().getOriginAddress().toByteArray())
        || !Arrays.equals(Hex.decode(tx.txID), new TransactionCapsule(signed).getTransactionId().getBytes())
        || signed.getRawData().getFeeLimit() != tx.feeLimit
        || deployment.getNewContract().getCallValue() != tx.callValue) {
      throw new IllegalArgumentException("create metadata contradicts the original transaction");
    }
    address = WalletUtil.generateContractAddress(signed);
    initcode = deployment.getNewContract().getBytecode().toByteArray();
    if (!Arrays.equals(initcode, Hex.decode(tx.bytecode))) {
      throw new IllegalArgumentException("initcode contradicts the original transaction");
    }
  }

  void seed(Repository repository) {
    if (repository.getAccount(address) != null) {
      throw new IllegalArgumentException("creation address already exists in the fixture");
    }
    repository.createAccount(address, deployment.getNewContract().getName(),
        AccountType.Contract);
    repository.createContract(address, new ContractCapsule(deployment.getNewContract()));
    if (!VMConfig.allowTvmConstantinople()) {
      repository.saveCode(address, ProgramPrecompile.getCode(initcode));
    }
    long value = deployment.getNewContract().getCallValue();
    if (value > 0) {
      repository.addBalance(deployment.getOwnerAddress().toByteArray(), -value);
      repository.addBalance(address, value);
    }
  }

  ProgramResult execute(Program program, Repository repository) throws Exception {
    VMActuator actuator = new VMActuator(false);
    actuator.setTrxType(InternalTransaction.TrxType.TRX_CONTRACT_CREATION_TYPE);
    // validate() would unconditionally open the on-disk node stores. Supply its
    // two already-initialized inputs instead; execute() does the reference VM
    // play, code charging, exception normalization and repository commit itself.
    setInput(actuator, "program", program);
    setInput(actuator, "rootRepository", repository);
    TransactionContext ctx = new TransactionContext(null, new TransactionCapsule(signed), null, false, false);
    actuator.execute(ctx);
    return ctx.getProgramResult();
  }

  private static void setInput(VMActuator actuator, String name, Object value) throws ReflectiveOperationException {
    Field field = VMActuator.class.getDeclaredField(name);
    field.setAccessible(true);
    field.set(actuator, value);
  }
}
