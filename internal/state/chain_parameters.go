package state

import (
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
)

// Wallet.getChainParameters (GreatVoyage-v4.8.3), in wire order. The public
// spelling is not derivable from the property key (e.g. OptimizeBlackHole).
// Defaults apply only to missing properties, never an explicit zero.
var chainParameters = [...]struct {
	name, property string
	fallback       int64
}{
	{"getMaintenanceTimeInterval", "MAINTENANCE_TIME_INTERVAL", DefaultMaintenanceInterval},
	{"getAccountUpgradeCost", "ACCOUNT_UPGRADE_COST", 9_999_000_000},
	{"getCreateAccountFee", "CREATE_ACCOUNT_FEE", DefaultCreateAccountFee},
	{"getTransactionFee", "TRANSACTION_FEE", DefaultTransactionFee},
	{"getAssetIssueFee", "ASSET_ISSUE_FEE", 1_024_000_000},
	{"getWitnessPayPerBlock", "WITNESS_PAY_PER_BLOCK", DefaultWitnessPayPerBlock},
	{"getWitnessStandbyAllowance", "WITNESS_STANDBY_ALLOWANCE", 115_200_000_000},
	{"getCreateNewAccountFeeInSystemContract", "CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT", 0},
	{"getCreateNewAccountBandwidthRate", "CREATE_NEW_ACCOUNT_BANDWIDTH_RATE", 1},
	{"getAllowCreationOfContracts", "ALLOW_CREATION_OF_CONTRACTS", 0},
	{"getRemoveThePowerOfTheGr", "REMOVE_THE_POWER_OF_THE_GR", 0},
	{"getEnergyFee", "ENERGY_FEE", resource.DefaultSunPerEnergy},
	{"getExchangeCreateFee", "EXCHANGE_CREATE_FEE", DefaultExchangeCreateFee},
	{"getMaxCpuTimeOfOneTx", "MAX_CPU_TIME_OF_ONE_TX", 50},
	{"getAllowUpdateAccountName", "ALLOW_UPDATE_ACCOUNT_NAME", 0},
	{"getAllowSameTokenName", "ALLOW_SAME_TOKEN_NAME", 0},
	{"getAllowDelegateResource", "ALLOW_DELEGATE_RESOURCE", 0},
	{"getTotalEnergyLimit", "TOTAL_ENERGY_LIMIT", DefaultTotalEnergyLimit},
	{"getAllowTvmTransferTrc10", "ALLOW_TVM_TRANSFER_TRC10", 0},
	{"getTotalEnergyCurrentLimit", "TOTAL_ENERGY_CURRENT_LIMIT", 0}, // derived below
	{"getAllowMultiSign", "ALLOW_MULTI_SIGN", 0},
	{"getAllowAdaptiveEnergy", "ALLOW_ADAPTIVE_ENERGY", 0},
	{"getTotalEnergyTargetLimit", "TOTAL_ENERGY_TARGET_LIMIT", 0}, // derived below
	{"getTotalEnergyAverageUsage", "TOTAL_ENERGY_AVERAGE_USAGE", 0},
	{"getUpdateAccountPermissionFee", "UPDATE_ACCOUNT_PERMISSION_FEE", DefaultUpdateAccountPermissionFee},
	{"getMultiSignFee", "MULTI_SIGN_FEE", DefaultMultiSignFee},
	{"getAllowAccountStateRoot", "ALLOW_ACCOUNT_STATE_ROOT", 0},
	{"getAllowProtoFilterNum", "ALLOW_PROTO_FILTER_NUM", 0},
	{"getAllowTvmConstantinople", "ALLOW_TVM_CONSTANTINOPLE", 0},
	{"getAllowTvmSolidity059", "ALLOW_TVM_SOLIDITY_059", 0},
	{"getAllowTvmIstanbul", "ALLOW_TVM_ISTANBUL", 0},
	{"getAllowShieldedTRC20Transaction", "ALLOW_SHIELDED_TRC20_TRANSACTION", 0},
	{"getForbidTransferToContract", "FORBID_TRANSFER_TO_CONTRACT", 0},
	{"getAdaptiveResourceLimitTargetRatio", "ADAPTIVE_RESOURCE_LIMIT_TARGET_RATIO", 14_400},
	{"getAdaptiveResourceLimitMultiplier", "ADAPTIVE_RESOURCE_LIMIT_MULTIPLIER", 1000},
	{"getChangeDelegation", "CHANGE_DELEGATION", 0},
	{"getWitness127PayPerBlock", "WITNESS_127_PAY_PER_BLOCK", 16_000_000},
	{"getAllowMarketTransaction", "ALLOW_MARKET_TRANSACTION", 0},
	{"getMarketSellFee", "MARKET_SELL_FEE", 0},
	{"getMarketCancelFee", "MARKET_CANCEL_FEE", 0},
	{"getAllowPBFT", "ALLOW_PBFT", 0},
	{"getAllowTransactionFeePool", "ALLOW_TRANSACTION_FEE_POOL", 0},
	{"getMaxFeeLimit", "MAX_FEE_LIMIT", 1_000_000_000},
	{"getAllowOptimizeBlackHole", "ALLOW_BLACKHOLE_OPTIMIZATION", 0},
	{"getAllowNewResourceModel", "ALLOW_NEW_RESOURCE_MODEL", 0},
	{"getAllowTvmFreeze", "ALLOW_TVM_FREEZE", 0},
	{"getAllowTvmVote", "ALLOW_TVM_VOTE", 0},
	{"getAllowTvmLondon", "ALLOW_TVM_LONDON", 0},
	{"getAllowTvmCompatibleEvm", "ALLOW_TVM_COMPATIBLE_EVM", 0},
	{"getAllowAccountAssetOptimization", "ALLOW_ACCOUNT_ASSET_OPTIMIZATION", 0},
	{"getFreeNetLimit", "FREE_NET_LIMIT", DefaultFreeNetLimit},
	{"getTotalNetLimit", "TOTAL_NET_LIMIT", DefaultTotalNetLimit},
	{"getAllowHigherLimitForMaxCpuTimeOfOneTx", "ALLOW_HIGHER_LIMIT_FOR_MAX_CPU_TIME_OF_ONE_TX", 0},
	{"getAllowAssetOptimization", "ALLOW_ASSET_OPTIMIZATION", 0},
	{"getAllowNewReward", "ALLOW_NEW_REWARD", 0},
	{"getMemoFee", "MEMO_FEE", 0},
	{"getAllowDelegateOptimization", "ALLOW_DELEGATE_OPTIMIZATION", 0},
	{"getUnfreezeDelayDays", "UNFREEZE_DELAY_DAYS", 0},
	{"getAllowOptimizedReturnValueOfChainId", "ALLOW_OPTIMIZED_RETURN_VALUE_OF_CHAIN_ID", 0},
	{"getAllowDynamicEnergy", "ALLOW_DYNAMIC_ENERGY", 0},
	{"getDynamicEnergyThreshold", "DYNAMIC_ENERGY_THRESHOLD", 0},
	{"getDynamicEnergyIncreaseFactor", "DYNAMIC_ENERGY_INCREASE_FACTOR", 0},
	{"getDynamicEnergyMaxFactor", "DYNAMIC_ENERGY_MAX_FACTOR", 0},
	{"getAllowTvmShangHai", "ALLOW_TVM_SHANGHAI", 0},
	{"getAllowCancelAllUnfreezeV2", "ALLOW_CANCEL_ALL_UNFREEZE_V2", 0},
	{"getMaxDelegateLockPeriod", "MAX_DELEGATE_LOCK_PERIOD", 86_400},
	{"getAllowOldRewardOpt", "ALLOW_OLD_REWARD_OPT", 0},
	{"getAllowEnergyAdjustment", "ALLOW_ENERGY_ADJUSTMENT", 0},
	{"getMaxCreateAccountTxSize", "MAX_CREATE_ACCOUNT_TX_SIZE", 1000},
	{"getAllowStrictMath", "ALLOW_STRICT_MATH", 0},
	{"getConsensusLogicOptimization", "CONSENSUS_LOGIC_OPTIMIZATION", 0},
	{"getAllowTvmCancun", "ALLOW_TVM_CANCUN", 0},
	{"getAllowTvmBlob", "ALLOW_TVM_BLOB", 0},
	{"getAllowTvmSelfdestructRestriction", "ALLOW_TVM_SELFDESTRUCT_RESTRICTION", 0},
	{"getProposalExpireTime", "PROPOSAL_EXPIRE_TIME", DefaultProposalExpireTime},
	{"getAllowTvmOsaka", "ALLOW_TVM_OSAKA", 0},
	{"getAllowTvmPrague", "ALLOW_TVM_PRAGUE", 0},
	{"getAllowHardenResourceCalculation", "ALLOW_HARDEN_RESOURCE_CALCULATION", 0},
	{"getAllowHardenExchangeCalculation", "ALLOW_HARDEN_EXCHANGE_CALCULATION", 0},
	{"getAllowOptimizeTvmStorage", "ALLOW_OPTIMIZE_TVM_STORAGE", 0},
	{"getAllowStrictEcdsaValidation", "ALLOW_STRICT_ECDSA_VALIDATION", 0},
	{"getCloseExchange", "CLOSE_EXCHANGE", 0},
	{"getAllowOptimizeTvmStorageKey", "ALLOW_OPTIMIZE_TVM_STORAGE_KEY", 0},
	{"getAllowTvmVotePowerOptimization", "ALLOW_TVM_VOTE_POWER_OPTIMIZATION", 0},
	{"getAllowTvmResourceOptimization", "ALLOW_TVM_RESOURCE_OPTIMIZATION", 0},
}

func (s *PropertyStore) ChainParameters() (*core.ChainParameters, error) {
	result := &core.ChainParameters{ChainParameter: make([]*core.ChainParameters_ChainParameter, 0, len(chainParameters))}
	// In wire order the total precedes both limits initialized from it by
	// DynamicPropertiesStore. Only use these defaults for absent properties.
	var totalEnergyLimit int64
	for _, param := range chainParameters {
		switch param.property {
		case "TOTAL_ENERGY_CURRENT_LIMIT":
			param.fallback = totalEnergyLimit
		case "TOTAL_ENERGY_TARGET_LIMIT":
			param.fallback = totalEnergyLimit / 14_400
		}
		v, err := s.getOr([]byte(param.property), param.fallback)
		if err != nil {
			return nil, err
		}
		switch param.property {
		case "TOTAL_ENERGY_LIMIT":
			totalEnergyLimit = v
		case "ADAPTIVE_RESOURCE_LIMIT_TARGET_RATIO":
			v /= 24 * 60
		case "PROPOSAL_EXPIRE_TIME":
			if v <= 0 || v >= 31_536_003_000 {
				v = DefaultProposalExpireTime
			}
		}
		result.ChainParameter = append(result.ChainParameter, &core.ChainParameters_ChainParameter{Key: param.name, Value: v})
	}
	return result, nil
}
