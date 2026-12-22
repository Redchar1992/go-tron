package replay

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// The old archive cannot be relabelled as a fresh sample to avoid its
// additional historical obligations. Its pin covers the entire JSON fixture,
// including the pins of its independently captured companions.
const (
	archivedHeight  = 86495208
	archivedFixture = "26f53cd4b49d3def960040d73a93b50bbcc5bad035b6bbde7397a6c77e9a2815"
)

// CheckpointSelection binds an independently recorded scan to a new sample.
// The scan itself and its provenance must still be reviewed separately.
type CheckpointSelection struct {
	SourceHeight    int64  `json:"sourceHeight"`
	FromHeight      int64  `json:"fromHeight"`
	ThroughHeight   int64  `json:"throughHeight"`
	SolidThrough    int64  `json:"solidThrough"`
	FirstEligibleID string `json:"firstEligibleID"`
	ScanSHA256      string `json:"scanSHA256"`
}

type targetRule struct {
	Selection       string   `json:"selection"`
	MinTransactions int      `json:"minTransactions"`
	MinVM           int      `json:"minVM"`
	RequiredTypes   []string `json:"requiredTypes"`
	MinMultisigned  int      `json:"minMultisigned"`
	MinSuccess      int      `json:"minSuccess"`
	MinFailure      int      `json:"minFailure"`
}

func mainnetRule() targetRule {
	return targetRule{
		Selection: "first-eligible-solid-mainnet-v1", MinTransactions: 556, MinVM: 208,
		RequiredTypes: []string{"TransferContract", "TransferAssetContract", "DelegateResourceContract",
			"UnDelegateResourceContract", "TriggerSmartContract"},
		MinMultisigned: 1, MinSuccess: 1, MinFailure: 1,
	}
}

func (r targetRule) digest() (string, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	return targetDigest(raw), nil
}

// Scanning and target registration use the same wire requirements.
// Checking permissions is a separate operation that needs native state.
func checkTargetTransaction(tx *core.Transaction, i int) error {
	raw := tx.GetRawData()
	if len(raw.GetContract()) != 1 || len(tx.Signature) == 0 || len(raw.RefBlockBytes) != 2 ||
		len(raw.RefBlockHash) != 8 || len(tx.Ret) != 1 {
		return fmt.Errorf("missing target transaction data at index %d", i)
	}
	// Transaction signatures can carry a suffix (#162 in the original).
	// The full wire bytes, including that suffix, enter the Merkle root.
	for _, sig := range tx.Signature {
		if len(sig) < 65 {
			return fmt.Errorf("bad signature length at index %d", i)
		}
	}
	c := raw.Contract[0]
	if _, ok := core.Transaction_Contract_ContractType_name[int32(c.Type)]; !ok || c.Parameter == nil {
		return fmt.Errorf("unknown or missing contract at index %d", i)
	}
	return nil
}

type targetPermissions struct {
	Transactions int `json:"transactions"`
	Signatures   int `json:"signatures"`
	Active       int `json:"active"`
	Multisigned  int `json:"multisigned"`
}

// checkpointTarget has no input paths, scope switches or caller-supplied
// counts. Its exact pretty-printed bytes, including the LF, form the pin.
type checkpointTarget struct {
	SchemaVersion        int                  `json:"schemaVersion"`
	Profile              string               `json:"profile"`
	Network              string               `json:"network"`
	GenesisID            string               `json:"genesisID"`
	RuleSHA256           string               `json:"ruleSHA256"`
	Selection            *CheckpointSelection `json:"selection,omitempty"`
	Parent               checkpoint.Anchor    `json:"parent"`
	Child                checkpoint.Anchor    `json:"child"`
	TxTrieRoot           string               `json:"txTrieRoot"`
	FixtureSHA256        string               `json:"fixtureSHA256"`
	ReceiptArchiveSHA256 string               `json:"receiptArchiveSHA256"`
	Oracle               *ReceiptCoverage     `json:"receiptOracle"`
	Types                map[string]int       `json:"contractTypes"`
	Permissions          targetPermissions    `json:"transactionPermissions"`
	DistinctReferences   int                  `json:"distinctReferences"`
	RecentSHA256         string               `json:"recentSHA256"`
	TxIDs                []string             `json:"txIDs"`
}

func targetDigest(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

// DescribeCheckpointTarget does not open a database or execute transactions.
// Generating a candidate is deliberately separate from trusting its digest.
func DescribeCheckpointTarget(path string) ([]byte, error) {
	_, _, raw, err := describeTarget(path)
	return raw, err
}

// LoadPinnedCheckpoint returns exactly the objects used to recompute the
// manifest. Never check a path and then reload a different fixture to execute.
func LoadPinnedCheckpoint(path, pin string) (*ContractBlockFixture, *core.Block, error) {
	f, b, raw, err := describeTarget(path)
	if err != nil {
		return nil, nil, err
	}
	if targetDigest(raw) != pin {
		return nil, nil, errors.New("checkpoint target SHA-256 mismatch")
	}
	return f, b, nil
}

func describeTarget(path string) (*ContractBlockFixture, *core.Block, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, nil, err
	}
	f, err := loadContractBlock(path, raw)
	if err != nil {
		return nil, nil, nil, err
	}
	b, err := f.SignedBlock()
	if err != nil {
		return nil, nil, nil, err
	}
	if err = f.Block.Check(b); err != nil {
		return nil, nil, nil, err
	}
	t, err := f.describeTarget(b, targetDigest(raw))
	if err != nil {
		return nil, nil, nil, err
	}
	wire, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return nil, nil, nil, err
	}
	return f, b, append(wire, '\n'), nil
}

func (f *ContractBlockFixture) describeTarget(b *core.Block, fixtureSHA string) (*checkpointTarget, error) {
	p, h := f.ParentHeader, &f.Block
	if p == nil || p.Number < 1 || p.Number != h.Number-1 || p.Timestamp <= 0 || p.Timestamp >= h.Timestamp ||
		p.BlockID != h.ParentHash || len(b.BlockHeader.WitnessSignature) != 65 {
		return nil, errors.New("target requires a signed block and its immediate parent")
	}
	header, err := p.CapturedHeader()
	if err != nil {
		return nil, err
	}
	previous := checkpoint.Anchor{Number: p.Number - 1, ID: p.ParentHash}
	if previous.Validate() != nil || (previous.Number == 0 && previous.ID != checkpoint.MainnetGenesis) {
		return nil, errors.New("target parent header has invalid ancestry")
	}
	for _, addr := range [][]byte{header.RawData.WitnessAddress, b.BlockHeader.RawData.WitnessAddress} {
		if len(addr) != 21 || addr[0] != 0x41 {
			return nil, errors.New("invalid checkpoint producer address")
		}
	}
	pid, err := block.IDFromHeaderRaw(header.RawData)
	if err != nil || hex.EncodeToString(pid) != p.BlockID {
		return nil, errors.New("target parent header ID mismatch")
	}
	_, cov, _, err := f.CheckpointOracles()
	if err != nil {
		return nil, err
	}
	if cov.Storage == nil {
		return nil, errors.New("target requires a storage commitment for every VM position")
	}
	rule := mainnetRule()
	ruleSHA, err := rule.digest()
	if err != nil {
		return nil, err
	}
	t := &checkpointTarget{
		SchemaVersion: 1, Profile: "mainnet-v1", Network: f.Network, GenesisID: checkpoint.MainnetGenesis,
		RuleSHA256: ruleSHA, Selection: f.Selection,
		Parent:     checkpoint.Anchor{Number: p.Number, ID: p.BlockID, Timestamp: p.Timestamp},
		Child:      checkpoint.Anchor{Number: h.Number, ID: h.BlockID, Timestamp: h.Timestamp},
		TxTrieRoot: h.TxTrieRoot, FixtureSHA256: fixtureSHA, ReceiptArchiveSHA256: f.ReceiptArchiveSHA256,
		Oracle: cov, Types: make(map[string]int),
	}
	if h.Number == archivedHeight {
		if fixtureSHA != archivedFixture || f.Selection != nil {
			return nil, errors.New("original historical target is immutable")
		}
		t.Profile = "archive-86495208"
	} else {
		s := f.Selection
		if s == nil || s.SourceHeight <= 0 || s.FromHeight <= s.SourceHeight ||
			s.FromHeight > h.Number || s.ThroughHeight < h.Number || s.SolidThrough < s.ThroughHeight ||
			s.FirstEligibleID != h.BlockID {
			return nil, errors.New("missing or inconsistent first eligible solid target selection")
		}
		scan, err := hex.DecodeString(s.ScanSHA256)
		if err != nil || len(scan) != sha256.Size || hex.EncodeToString(scan) != s.ScanSHA256 {
			return nil, errors.New("invalid selection scan digest")
		}
	}
	refs := make(map[string]bool)
	ids := make([][]byte, len(b.Transactions))
	for i, tx := range b.Transactions {
		if err := checkTargetTransaction(tx, i); err != nil {
			return nil, err
		}
		raw := tx.GetRawData()
		// CheckpointOracles already bound the hash of raw_data and receipt
		// identity at every position, rejecting duplicate transaction IDs.
		txid := h.Transactions[i].TxID
		body, err := proto.MarshalOptions{Deterministic: true}.Marshal(raw)
		if err != nil || targetDigest(body) != txid {
			return nil, fmt.Errorf("reconstructed txID mismatch at index %d", i)
		}
		ids[i], _ = hex.DecodeString(txid)
		t.TxIDs = append(t.TxIDs, txid)
		c := raw.Contract[0]
		if f.blockInfos[i].Resource.Result != "" && len(f.blockInfos[i].ContractResult) != 1 {
			return nil, fmt.Errorf("missing or ambiguous VM return at index %d", i)
		}
		t.Types[c.Type.String()]++
		refs[string(raw.RefBlockBytes)] = true
		t.Permissions.Transactions++
		t.Permissions.Signatures += len(tx.Signature)
		if len(tx.Signature) > 1 {
			t.Permissions.Multisigned++
		}
		if c.PermissionId != 0 {
			t.Permissions.Active++
		}
	}
	t.DistinctReferences = len(refs)
	_, recent, err := state.RecentTransactionRow(h.Number, ids)
	if err != nil {
		return nil, err
	}
	t.RecentSHA256 = targetDigest(recent)
	if err := rule.check(t); err != nil {
		return nil, err
	}
	return t, nil
}

func (r targetRule) check(t *checkpointTarget) error {
	cov := t.Oracle
	success := cov.Outcomes["SUCCESS"]
	if cov.Transactions < r.MinTransactions || cov.VMResults < r.MinVM ||
		t.Permissions.Multisigned < r.MinMultisigned || success < r.MinSuccess || cov.VMResults-success < r.MinFailure {
		return errors.New("target is below the mainnet selection floor")
	}
	for _, required := range r.RequiredTypes {
		if t.Types[required] == 0 {
			return fmt.Errorf("target lacks required type %s", required)
		}
	}
	return nil
}
