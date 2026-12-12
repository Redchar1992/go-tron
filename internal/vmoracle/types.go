// Package vmoracle is the go-tron half of the M3.5e differential VM oracle
// (docs/m3.5e-fuzzer-and-signoff-plan.md). It defines the normalized cross-VM execution
// schema that BOTH go-tron and the java-tron `jtron-oracle` harness emit, a local executor
// that runs a fully-specified World+Tx through internal/tvm, and a Diff that classifies the
// two outcomes. Fixing this schema now pins the JSON wire protocol the Java side must match,
// and lets the fuzzer run against both the local engine and the Java oracle.
//
// Addresses, code, slots, values, and payloads are lowercase hex (no 0x); TRON addresses are
// 21-byte 0x41-prefixed, i.e. "41…". Hex at the boundary keeps the schema JSON-clean and
// makes Diff a string comparison.
package vmoracle

import (
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/resource"
)

// HistoryInput carries real headers from the ring predecessor through the parent.
type HistoryInput struct {
	Block   string   `json:"block"`
	Headers []string `json:"headers"`
}

// HeaderInput carries exact protobuf wires for native TAPOS and signature checks.
type HeaderInput struct {
	Rotation  bool     `json:"rotation,omitempty"`
	Block     string   `json:"block"`
	Ancestors []string `json:"ancestors"`
}

// TxIndexInput carries signed block bytes, never expected index rows.
type TxIndexInput struct {
	Blocks []string `json:"blocks"`
}

// CommonAdmissionInput carries the signed block, parent header and separate unsigned
// boundary controls. Padding expands the control wires without bloating the oracle pipe.
type CommonAdmissionInput struct {
	MultiSignFee int64              `json:"multiSignFee"`
	Block        string             `json:"block"`
	Parent       string             `json:"parent"`
	Controls     []AdmissionControl `json:"controls"`
}
type AdmissionControl struct {
	Wire        string `json:"wire"`
	DataBytes   int    `json:"dataBytes"`
	ResultBytes int    `json:"resultBytes"`
}

// PermissionInput supplies signed bytes and controlled parent inputs only.
// No expected identities or permission decisions cross the oracle boundary.
type PermissionInput struct {
	Block    string              `json:"block"`
	Controls []PermissionControl `json:"controls"`
}

type PermissionControl struct {
	Wire       string `json:"wire"`
	Account    string `json:"account"`
	Limit      int    `json:"limit"`
	Stats      string `json:"stats"`
	DefaultOps string `json:"defaultOps"`
	ParentMS   int64  `json:"parentMS"`
	Interval   int64  `json:"interval"`
}

// Request is one NDJSON control or execution request.
type Request struct {
	Permissions     *PermissionInput      `json:"permissions,omitempty"`
	HistoryHash     *HistoryInput         `json:"historyHash,omitempty"`
	Rewards         *RewardInput          `json:"rewards,omitempty"`
	CommonAdmission *CommonAdmissionInput `json:"commonAdmission,omitempty"`
	TxIndex         *TxIndexInput         `json:"txIndex,omitempty"`
	Headers         *HeaderInput          `json:"headers,omitempty"`
	Delegation      *DelegationInput      `json:"delegation,omitempty"`
	StorageRow      *StorageInput         `json:"storageRow,omitempty"`
	Method          string                `json:"method,omitempty"`
	Wire            *WireInput            `json:"wire,omitempty"`
	World           *World                `json:"world,omitempty"`
	Tx              *Tx                   `json:"tx,omitempty"`
}

// StorageInput asks original Storage to resolve a logical slot into a native DB key.
type StorageInput struct {
	Address string `json:"address"`
	Slot    string `json:"slot"`
	TrxHash string `json:"trxHash"`
	Value   string `json:"value"`
	Version int32  `json:"version"`
}

// WireStock supplies an explicit counterfactual RAW account, not a lane label or receipt.
// Repeating a signed bill spends the same in-memory pool (not a second historical inclusion).
type WireStock struct {
	Name        string `json:"name"`
	Payer       string `json:"payer"`
	Issue       string `json:"issue,omitempty"`  // raw capsule, name- or ID-keyed
	Mirror      string `json:"mirror,omitempty"` // separately persisted V2 capsule in name mode
	Issuer      string `json:"issuer,omitempty"` // independent raw AccountStore row
	LegacyAsset bool   `json:"legacyAsset,omitempty"`
	NetLimit    int64  `json:"netLimit"`
	NetWeight   int64  `json:"netWeight"`
	FreeLimit   int64  `json:"freeLimit"`
	PublicLimit int64  `json:"publicLimit"`
	PublicUsage int64  `json:"publicUsage"`
	PublicSlot  int64  `json:"publicSlot"`
	DelayDays   int64  `json:"delayDays"`
	CancelAll   int64  `json:"cancelAll"`
	Repeats     int    `json:"repeats"`
}

// WireInput purposely excludes target receipts and claimed historical stocks.
type WireInput struct {
	Stocks           []WireStock `json:"stocks"`
	GenesisTimestamp int64       `json:"genesisTimestamp"`
	ParentTimestamp  int64       `json:"parentTimestamp"`
	Signed           string      `json:"signed"`
	Creates          bool        `json:"creates"`
	SupportVM        bool        `json:"supportVM"`
	BytePrice        int64       `json:"bytePrice"`
	CreatePrice      int64       `json:"createPrice"`
	CreateRate       int64       `json:"createRate"`
}

// World is the fully-specified pre-state + config one execution runs against — the go-tron
// counterpart of a jtron-oracle request. Both VMs execute an identical World, so the fuzzer
// authors the world (incl. staked-energy globals) and sidesteps the historical-state oracle.
type World struct {
	// Version is the block header version; the executor resolves the TVM fork gates from it
	// (tvm.VMConfigForVersion). Proposal-gated flags default off (see M3.5d).
	Version        int32                                   `json:"version"`
	DynamicProps   DynamicProps                            `json:"dynamicProps"`
	Block          Block                                   `json:"block"`
	Accounts       map[string]Account                      `json:"accounts"` // hex 41-address -> account
	DynamicEnergy  *resource.DynamicEnergyParams           `json:"dynamicEnergy,omitempty"`
	ContractEnergy map[string]resource.ContractEnergyState `json:"contractEnergy,omitempty"`
}

// DynamicProps carries the network-global resource params the energy path reads (java-tron
// DynamicPropertiesStore). The fuzzer sets these directly so the staked-energy derivation is
// exercised with a known, identical world on both sides.
type DynamicProps struct {
	TotalEnergyWeight       int64 `json:"totalEnergyWeight"`
	TotalEnergyCurrentLimit int64 `json:"totalEnergyCurrentLimit"`
	SupportUnfreezeDelay    bool  `json:"supportUnfreezeDelay"`
	AllowNewReward          bool  `json:"allowNewReward"`
	EnergyFee               int64 `json:"energyFee"` // sun per energy (nonpositive -> 100-sun default)
}

// Block is the block context the TVM reads.
type Block struct {
	Number                  int64  `json:"number"`
	Timestamp               int64  `json:"timestamp"`
	ResourceSlot            int64  `json:"resourceSlot,omitempty"`            // normalized slot for synthetic inputs
	ResourceParentTimestamp *int64 `json:"resourceParentTimestamp,omitempty"` // raw mainnet parent ms; do not precompute a slot for the JVM
	Witness                 string `json:"witness"`                           // hex 41-address (COINBASE)
}

// Account is one account's pre-state.
type Account struct {
	Balance                   int64               `json:"balance"`            // sun
	Code                      string              `json:"code"`               // hex runtime code ("" for EOAs)
	Storage                   map[string]string   `json:"storage"`            // hex 32-byte slot -> hex 32-byte value
	Contract                  *replay.PreContract `json:"contract,omitempty"` // nil models caller-only, not proven absence of an on-chain sponsor
	EnergyUsage               int64               `json:"energyUsage,omitempty"`
	LatestConsumeSlot         int64               `json:"latestConsumeSlot,omitempty"`
	EnergyWindowSize          int64               `json:"energyWindowSize,omitempty"`
	EnergyWindowOptimized     bool                `json:"energyWindowOptimized,omitempty"`
	EnergyStake               int64               `json:"energyStake"` // V1 self-frozen SUN (existing synthetic worlds)
	FrozenV2Energy            int64               `json:"frozenV2Energy,omitempty"`
	AcquiredDelegatedEnergy   int64               `json:"acquiredDelegatedEnergy,omitempty"`
	AcquiredDelegatedV2Energy int64               `json:"acquiredDelegatedV2Energy,omitempty"`
}

// Tx is the contract call/creation to execute.
type Tx struct {
	Type              string `json:"type"`     // "TriggerSmartContract" | "CreateSmartContract"
	Owner             string `json:"owner"`    // hex 41-address
	Contract          string `json:"contract"` // hex 41-address (Trigger: callee)
	Data              string `json:"data"`     // hex calldata (Trigger)
	Bytecode          string `json:"bytecode"` // hex init/runtime code (Create)
	CallValue         int64  `json:"callValue"`
	FeeLimit          int64  `json:"feeLimit"`
	SignedTransaction string `json:"signedTransaction,omitempty"` // original protobuf for the pinned JVM creation path
	TxID              string `json:"txID"`                        // hex 32-byte root tx id (Create address derivation)
}

// Execution is the normalized cross-VM outcome — the schema go-tron and jtron-oracle both
// return.
type Execution struct {
	// Result is a coarse normalized outcome: SUCCESS | REVERT | OUT_OF_ENERGY |
	// ILLEGAL_OPERATION | BAD_JUMP_DESTINATION | STACK_TOO_SMALL | STACK_TOO_LARGE |
	// STATE_CHANGE_IN_STATIC | FAULT. The exact code set will be reconciled to java-tron's
	// program-result enum when the Java oracle is wired; VMError carries the raw go-tron error.
	Result             string                                  `json:"result"`
	VMError            string                                  `json:"vmError,omitempty"`
	Return             string                                  `json:"return"` // hex
	EnergyLimit        int64                                   `json:"energyLimit"`
	EnergyUsed         int64                                   `json:"energyUsed"`
	EnergyPenaltyTotal int64                                   `json:"energyPenaltyTotal,omitempty"`
	ContractEnergy     map[string]resource.ContractEnergyState `json:"contractEnergy,omitempty"` // committed updates only
	EnergyFee          int64                                   `json:"energyFee"`
	CallerEnergyUsage  int64                                   `json:"callerEnergyUsage"`
	OriginEnergyUsage  int64                                   `json:"originEnergyUsage"`
	FaultPC            int                                     `json:"faultPc,omitempty"`
	FaultOp            string                                  `json:"faultOp,omitempty"`
	StorageWrites      map[string]map[string]string            `json:"storageWrites"` // 41-addr -> slot -> value (net delta)
	Logs               []LogEntry                              `json:"logs"`
	DeployedCode       string                                  `json:"deployedCode,omitempty"`   // effective stored code of a successful creation, not its return
	CreatedAddress     string                                  `json:"createdAddress,omitempty"` // hex 41-address (Create success)
}

// LogEntry is one emitted event.
type LogEntry struct {
	Address string   `json:"address"` // hex 41-address
	Topics  []string `json:"topics"`  // hex 32-byte topics
	Data    string   `json:"data"`    // hex
}

// Divergence is one field on which two Executions disagree.
type Divergence struct {
	Field string `json:"field"`
	A     string `json:"a"`
	B     string `json:"b"`
	Kind  string `json:"kind"` // "mismatch" (P0) — "out-of-scope" is used by higher layers
}
