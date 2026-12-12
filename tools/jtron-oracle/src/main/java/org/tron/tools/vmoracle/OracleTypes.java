package org.tron.tools.vmoracle;

import com.google.gson.annotations.SerializedName;
import java.util.List;
import java.util.Map;

/** DTOs matching go-tron's internal/vmoracle JSON schema. */
final class OracleTypes {

  private OracleTypes() {
  }

  static final class HistoryInput {
    String block;
    java.util.List<String> headers;
  }

  static final class Request {
    HistoryInput historyHash;
    org.tron.core.db.RewardProbe.Input rewards;
    String method;
    org.tron.core.db.CommonAdmissionProbe.Input commonAdmission;
    org.tron.core.db.PermissionProbe.Input permissions;
    org.tron.core.db.TransactionIndexProbe.Input txIndex;
    org.tron.core.db.HeaderAdmissionProbe.Input headers;
    BandwidthOracle.Input wire;
    DelegationOracle.Input delegation;
    StorageOracle.Input storageRow;
    World world;
    Tx tx;
  }

  static final class World {
    int version;
    DynamicProps dynamicProps = new DynamicProps();
    Block block = new Block();
    Map<String, Account> accounts;
    DynamicEnergy dynamicEnergy;
    Map<String, ContractEnergy> contractEnergy;
  }

  static final class DynamicEnergy {
    long currentCycle;
    long threshold;
    long increaseFactor;
    long maxFactor;
  }

  static final class ContractEnergy {
    long energyUsage;
    long energyFactor;
    long updateCycle;
  }

  static final class DynamicProps {
    long totalEnergyWeight;
    long totalEnergyCurrentLimit;
    boolean supportUnfreezeDelay;
    boolean allowNewReward;
    long energyFee;
  }

  static final class Block {
    long number;
    long timestamp;
    String witness;
    long resourceSlot;
    Long resourceParentTimestamp;
  }

  static final class Account {
    long balance;
    String code;
    Map<String, String> storage;
    long energyStake;
    long frozenV2Energy;
    long acquiredDelegatedEnergy;
    long acquiredDelegatedV2Energy;
    long energyUsage;
    long latestConsumeSlot;
    long energyWindowSize;
    boolean energyWindowOptimized;
    ContractTerms contract;
  }

  static final class ContractTerms {
    String originAddress;
    long consumeUserResourcePercent;
    long originEnergyLimit;
  }

  static final class Tx {
    String type;
    String owner;
    String contract;
    String data;
    String bytecode;
    String signedTransaction;
    long callValue;
    long feeLimit;
    String txID;
  }

  static final class Execution {
    String result;
    String vmError;
    @SerializedName("return")
    String returnData;
    long energyLimit;
    long energyUsed;
    long energyPenaltyTotal;
    Map<String, ContractEnergy> contractEnergy;
    long energyFee;
    long originEnergyUsage;
    long callerEnergyUsage;
    int faultPc;
    String faultOp;
    Map<String, Map<String, String>> storageWrites;
    List<LogEntry> logs;
    String createdAddress;
    String deployedCode;
  }

  static final class LogEntry {
    String address;
    List<String> topics;
    String data;
  }
}
