package replay

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
)

// ContractBlockFixture is the offline, auditable input for the first real-mainnet
// contract-block sign-off.  Block contains the complete serialized transaction list (so the
// txTrieRoot and block id are recomputed, never trusted). A pinned block-receipt companion
// provides all VM oracles; Receipts may add historical storage deltas or standalone RPC receipts.
//
// PreState can be partial for scoped execution. Full energy comparison also requires
// parent-anchored account and resource snapshots. A passing comparison is not proof that
// all state reads in a partial fixture came from the historical chain.
type ContractBlockFixture struct {
	EnergyActivitySHA256     string `json:"energyActivitySHA256,omitempty"`    // Optional signed activity reference; never seeds accounts.
	CheckpointStorageSHA256  string `json:"checkpointStorageSHA256,omitempty"` // optional pin for all VM storage annotations, outside Scope
	HashHistorySHA256        string `json:"hashHistorySHA256,omitempty"`
	hashHistory              *hashHistoryEvidence
	HeaderEvidenceSHA256     string `json:"headerEvidenceSHA256,omitempty"`
	WitnessSignature         string `json:"witnessSignature,omitempty"` // standalone checkpoints without the two-source companion
	headers                  *headerEvidence
	FaultPrincipalSHA256     string `json:"faultPrincipalSHA256,omitempty"`
	principal                *principalHistory
	DelegationEvidenceSHA256 string `json:"delegationEvidenceSHA256,omitempty"`
	delegations              *recallHistory
	SchemaVersion            int    `json:"schemaVersion"`
	ReceiptArchiveSHA256     string `json:"receiptArchiveSHA256,omitempty"`
	BandwidthEvidenceSHA256  string `json:"bandwidthEvidenceSHA256,omitempty"`
	AssetBandwidthSHA256     string `json:"assetBandwidthSHA256,omitempty"`
	assetEvidence            *assetHistory
	wire                     *wireEvidence
	blockInfos               []blockInfo              // loaded only from the pinned companion; never a source of VM state
	Network                  string                   `json:"network"`
	CapturedAt               string                   `json:"capturedAt,omitempty"`
	ParentHeader             *BlockFixture            `json:"parentHeader"` // captured independently; no parent transactions needed
	Block                    BlockFixture             `json:"block"`
	Receipts                 map[string]Receipt       `json:"receipts"`
	PreState                 *PreState                `json:"prestate,omitempty"`
	DynamicEnergy            *DynamicEnergyCheckpoint `json:"dynamicEnergy,omitempty"`
	ChainState               *ChainState              `json:"chainstate,omitempty"`
	Scope                    ContractBlockScope       `json:"scope"`
}

// ContractBlockScope controls which execution dimensions are asserted.  Result/return/log
// checks are safe with a transaction-info fixture; energy requires historical resource state
// and is therefore opt-in until ChainState has been captured. StorageWrites likewise needs a
// state-delta/archive capture because TronGrid does not include storage diffs in receipts.
type ContractBlockScope struct {
	ContractTxIDs       []string `json:"contractTxIDs,omitempty"`
	CompareBaseEnergy   bool     `json:"compareBaseEnergy,omitempty"` // VM cost excluding the dynamic penalty; not a bill
	CompareVMEnergy     bool     `json:"compareVMEnergy,omitempty"`   // total + penalty; deliberately independent of who pays
	CompareEnergy       bool     `json:"compareEnergy"`
	CompareReturn       bool     `json:"compareReturn"`
	CompareLogs         bool     `json:"compareLogs"`
	CompareStorage      bool     `json:"compareStorage"`
	RequireKnownStorage bool     `json:"requireKnownStorage,omitempty"` // reject missing reads even for a reconstructed (unanchored) prestate
}

// BaseEnergyCheck keeps the independent VM measurement and both on-chain
// operands in the report even when the comparison passes.
type BaseEnergyCheck struct {
	TxID           string `json:"txID"`
	VM             int64  `json:"vm"`
	ReceiptTotal   int64  `json:"receiptTotal"`
	ReceiptPenalty int64  `json:"receiptPenalty"`
}

// VMEnergyCheck compares measured total and surcharge independently of the payer split.
type VMEnergyCheck struct {
	TxID           string `json:"txID"`
	Total          int64  `json:"vmTotal"`
	Penalty        int64  `json:"vmPenalty"`
	ReceiptTotal   int64  `json:"receiptTotal"`
	ReceiptPenalty int64  `json:"receiptPenalty"`
}

// ContractDivergence is a field-level mismatch in a selected contract transaction.
type ContractDivergence struct {
	TxID  string `json:"txID"`
	Field string `json:"field"`
	Got   string `json:"got"`
	Want  string `json:"want"`
}

// ContractBlockReport records the verifiable result of a contract-block sign-off.  A report
// can be green while Unverified is non-zero: those are dimensions deliberately deferred by
// Scope (for example energy before the chainstate fixture exists), not silently passed.
type ContractBlockReport struct {
	HeaderAdmission       *HeaderAdmission     `json:"headerAdmission,omitempty"`
	ZeroBudgetFault       *ZeroBudgetBound     `json:"zeroBudgetFault,omitempty"`
	DelegationAudit       *DelegationAudit     `json:"delegationAudit,omitempty"`
	BlockNumber           int64                `json:"blockNumber"`
	BlockID               string               `json:"blockID"`
	RootMatched           bool                 `json:"rootMatched"`
	ParentLinked          bool                 `json:"parentLinked"`
	PreStateAnchorMatched bool                 `json:"preStateAnchorMatched"`
	StorageReads          []StorageRead        `json:"storageReads,omitempty"`
	BlockTransactions     int                  `json:"blockTransactions"`
	ReceiptOracle         *ReceiptCoverage     `json:"receiptOracle,omitempty"`
	BandwidthAudit        *BandwidthAudit      `json:"bandwidthAudit,omitempty"`
	ContractTxs           int                  `json:"contractTxs"`
	SkippedContractTxIDs  []string             `json:"skippedContractTxIDs,omitempty"` // part of the root, not executed
	Checked               int                  `json:"checked"`
	Matched               int                  `json:"matched"`
	Unverified            int                  `json:"unverified"`
	UnverifiedFields      []string             `json:"unverifiedFields,omitempty"`
	Divergences           []ContractDivergence `json:"divergences,omitempty"`
	VMEnergyChecks        []VMEnergyCheck      `json:"vmEnergyChecks,omitempty"`
	BaseEnergyChecks      []BaseEnergyCheck    `json:"baseEnergyChecks,omitempty"`
}

// LoadContractBlock reads a signed-off contract-block fixture.  Validation that depends on
// protobuf reconstruction (root/id) is performed by SignoffContractBlock, not by the JSON
// loader, so callers can inspect malformed fixtures and report the precise failure.
func LoadContractBlock(path string) (*ContractBlockFixture, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f ContractBlockFixture
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("replay: parse contract block %s: %w", path, err)
	}
	if f.SchemaVersion != 1 {
		return nil, fmt.Errorf("replay: unsupported contract fixture schema %d", f.SchemaVersion)
	}
	if f.Network != "mainnet" {
		return nil, fmt.Errorf("replay: contract fixture network %q is not mainnet", f.Network)
	}
	if len(f.Block.Transactions) == 0 {
		return nil, fmt.Errorf("replay: contract fixture block %d has no transactions", f.Block.Number)
	}
	if f.Receipts == nil {
		f.Receipts = map[string]Receipt{}
	}
	if f.HashHistorySHA256 != "" {
		if f.HeaderEvidenceSHA256 == "" || f.BandwidthEvidenceSHA256 == "" {
			return nil, fmt.Errorf("history window requires both signed ancestry and policy")
		}
		f.hashHistory = new(hashHistoryEvidence)
		if err := readBoundEvidence(path, ".hash-history.json.gz", f.HashHistorySHA256, f.hashHistory); err != nil {
			return nil, err
		}
	}
	if f.HeaderEvidenceSHA256 != "" {
		f.headers = new(headerEvidence)
		if err := readBoundEvidence(path, ".headers.json.gz", f.HeaderEvidenceSHA256, f.headers); err != nil {
			return nil, err
		}
	}
	if f.ReceiptArchiveSHA256 != "" {
		if err := validateBulkOverlays(raw); err != nil {
			return nil, err
		}
		f.blockInfos, err = loadReceiptArchive(path, f.ReceiptArchiveSHA256)
		if err != nil {
			return nil, err
		}
	}
	if f.BandwidthEvidenceSHA256 != "" {
		if len(f.blockInfos) == 0 {
			return nil, fmt.Errorf("replay: bandwidth evidence requires the raw receipt archive")
		}
		f.wire, err = readWireEvidence(path, f.BandwidthEvidenceSHA256)
		if err != nil {
			return nil, err
		}
	}
	if f.AssetBandwidthSHA256 != "" {
		if f.wire == nil {
			return nil, fmt.Errorf("replay: asset evidence requires bound fee policy and receipt archive")
		}
		f.assetEvidence = new(assetHistory)
		if err = readBoundEvidence(path, ".assets.json.gz", f.AssetBandwidthSHA256, f.assetEvidence); err != nil {
			return nil, err
		}
	}
	if f.DelegationEvidenceSHA256 != "" {
		f.delegations = new(recallHistory)
		if err := readBoundEvidence(path, ".delegation.json.gz", f.DelegationEvidenceSHA256, f.delegations); err != nil {
			return nil, err
		}
	}
	if f.FaultPrincipalSHA256 != "" {
		f.principal = new(principalHistory)
		if err := readBoundEvidence(path, ".principal.json.gz", f.FaultPrincipalSHA256, f.principal); err != nil {
			return nil, err
		}
	}
	return &f, nil
}

// HexBytes is a small normalization helper shared by contract sign-off comparisons and
// fixture capture.  The API returns both bare hex and 0x-prefixed values depending on the
// endpoint; the protocol value is compared case-insensitively without the prefix.
func HexBytes(value []byte) string { return hex.EncodeToString(value) }
