package tvm

// Fork presets. On a real network the active gates are derived from committee-proposal
// state by the node; these named configs are for tests and for running the VM in a known
// era. The zero VMConfig is "pre-everything" (only the original TRON opcode set).

// LatestVMConfig enables the version-based diagnostic presets through Shanghai.
// Osaka and strict ECDSA validation require independent proposal state even at v40.
func LatestVMConfig() VMConfig {
	return VMConfig{
		Forward6364:         true,
		AllowTransferTrc10:  true,
		AllowMultiSign:      true,
		AllowConstantinople: true,
		AllowSolidity059:    true,
		AllowIstanbul:       true,
		AllowLondon:         true,
		AllowShanghai:       true,
	}
}

// ConstantinopleVMConfig enables up to and including Constantinople (SHL/SHR/SAR,
// CREATE2, EXTCODEHASH) but not Solidity059/Istanbul/London.
func ConstantinopleVMConfig() VMConfig {
	return VMConfig{AllowTransferTrc10: true, AllowMultiSign: true, AllowConstantinople: true}
}

// Mainnet TVM fork activation versions.
//
// These version presets approximate committee activation for a diagnostic
// run without native state. ProposalUtil's minimum version permits a proposal;
// it does not prove the proposal passed. In particular, the actuator reads
// ALLOW_TVM_SHANGHAI from the native state for strict checkpoint execution.
//
// Sources (local java-tron):
//
//	version numbers — common/.../config/Parameter.java ForkBlockVersionEnum
//	feature->version — actuator/.../utils/ProposalUtil.java (forkController.pass(VERSION_X))
const (
	verTransferTrc10  = 6  // VERSION_3_2_2   ProposalUtil.java:135 (ALLOW_TVM_TRANSFER_TRC10)
	verMultiSign      = 7  // VERSION_3_5     ProposalUtil.java:144 (ALLOW_MULTI_SIGN)
	verConstantinople = 8  // VERSION_3_6     ProposalUtil.java:203 (ALLOW_TVM_CONSTANTINOPLE)
	verSolidity059    = 9  // VERSION_3_6_5   ProposalUtil.java:218 (ALLOW_TVM_SOLIDITY_059)
	verIstanbul       = 19 // VERSION_4_1     ProposalUtil.java:337 (ALLOW_TVM_ISTANBUL)
	verLondon         = 23 // VERSION_4_4     ProposalUtil.java:528 (ALLOW_TVM_LONDON)
	verCompatibleEvm  = 23 // VERSION_4_4     ProposalUtil.java:539 (ALLOW_TVM_COMPATIBLE_EVM -> Forward6364)
	verShanghai       = 28 // VERSION_4_7_2: minimum proposal version, NOT a proof of activation
	verHigherCPULimit = 24 // VERSION_4_5     ProposalUtil.java:550 (ALLOW_HIGHER_LIMIT... -> !LegacyMemCost)

	// Parameter.ForkBlockVersionEnum. These are protocol versions, not
	// proposal activation heights. 4.8.2.1 shares version 36.
	ver482  = 36
	ver4822 = 37
	ver4823 = 38
	ver4824 = 39
	ver483  = 40

	// LatestForkVersion matches Parameter.ChainConstant.BLOCK_VERSION in v4.8.3.
	LatestForkVersion = ver483
)

// VMConfigForVersion returns a version preset, not a property snapshot.
// Version 0 yields only the original TRON opcode set.
func VMConfigForVersion(version int32) VMConfig {
	on := func(v int) bool { return int(version) >= v }
	return VMConfig{
		AllowTransferTrc10:  on(verTransferTrc10),
		AllowMultiSign:      on(verMultiSign),
		AllowConstantinople: on(verConstantinople),
		AllowSolidity059:    on(verSolidity059),
		AllowIstanbul:       on(verIstanbul),
		AllowLondon:         on(verLondon),
		AllowShanghai:       on(verShanghai),
		Forward6364:         on(verCompatibleEvm),
		// LegacyMemCost is the PRE-HigherLimit memory cost; the surcharge turns on with it.
		LegacyMemCost: !on(verHigherCPULimit),
	}
}
