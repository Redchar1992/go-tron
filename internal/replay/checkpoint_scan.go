package replay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"

	"github.com/Redchar1992/go-tron/internal/checkpoint"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// A scan is a pre-execution record, not a claim of independent finality.
// The selected row is rederived from the signed block and HTTP archive.
// Other rows and the choice of interval still require provenance review.
type checkpointScan struct {
	Version    int       `json:"schemaVersion"`
	Network    string    `json:"network"`
	SourceID   string    `json:"sourceID"`
	RuleSHA256 string    `json:"ruleSHA256"`
	Rows       []scanRow `json:"rows"`
}

type scanRow struct {
	Number      int64          `json:"number"`
	ID          string         `json:"blockID"`
	Parent      string         `json:"parentID"`
	Types       map[string]int `json:"contractTypes"`
	Multisigned int            `json:"multisigned"`
	Outcomes    map[string]int `json:"outcomes"`
}

func (row scanRow) counts() (*checkpointTarget, error) {
	if row.Types == nil || row.Outcomes == nil {
		return nil, errors.New("missing scan counters")
	}
	c := &ReceiptCoverage{Outcomes: row.Outcomes}
	for name, n := range row.Types {
		if _, ok := core.Transaction_Contract_ContractType_value[name]; !ok || n <= 0 || n > math.MaxInt32-c.Transactions {
			return nil, errors.New("invalid contract count")
		}
		c.Transactions += n
	}
	for name, n := range row.Outcomes {
		if core.Transaction_ResultContractResult_value[name] <= 0 || n <= 0 || n > c.Transactions-c.VMResults {
			return nil, errors.New("invalid outcome count")
		}
		c.VMResults += n
	}
	if row.Multisigned < 0 || row.Multisigned > c.Transactions ||
		c.VMResults != row.Types["TriggerSmartContract"]+row.Types["CreateSmartContract"] {
		return nil, errors.New("inconsistent scan counters")
	}
	return &checkpointTarget{Oracle: c, Types: row.Types, Permissions: targetPermissions{Multisigned: row.Multisigned}}, nil
}

// describeTarget has already checked SourceHeight < From <= H <= Through
// <= SolidThrough, the selected ID, and the mainnet floor on the real body.
func (t *checkpointTarget) checkScan(source checkpoint.Anchor, grandparent string, raw []byte) error {
	s := t.Selection
	if s == nil || s.SourceHeight != source.Number || targetDigest(raw) != s.ScanSHA256 {
		return errors.New("selection source or scan digest mismatch")
	}
	var scan checkpointScan
	if err := json.Unmarshal(raw, &scan); err != nil {
		return err
	}
	wire, err := json.MarshalIndent(scan, "", "  ")
	if err != nil || !bytes.Equal(raw, append(wire, '\n')) {
		return errors.New("noncanonical checkpoint scan")
	}
	if scan.Version != 1 || scan.Network != t.Network || scan.SourceID != source.ID ||
		scan.RuleSHA256 != t.RuleSHA256 || int64(len(scan.Rows)) != s.ThroughHeight-s.FromHeight+1 {
		return errors.New("scan does not cover the declared source, rule or interval")
	}
	var prev string
	if s.FromHeight == s.SourceHeight+1 {
		prev = source.ID
	}
	for i, row := range scan.Rows {
		a := checkpoint.Anchor{Number: row.Number, ID: row.ID}
		p := checkpoint.Anchor{Number: row.Number - 1, ID: row.Parent}
		if row.Number != s.FromHeight+int64(i) || a.Validate() != nil || p.Validate() != nil ||
			(prev != "" && prev != row.Parent) || (row.Number == t.Parent.Number && row.Parent != grandparent) {
			return fmt.Errorf("discontinuous scan at index %d", i)
		}
		prev = row.ID
		counts, err := row.counts()
		if err != nil {
			return fmt.Errorf("scan height %d: %w", row.Number, err)
		}
		if row.Number < t.Child.Number && mainnetRule().check(counts) == nil {
			return fmt.Errorf("earlier eligible block at %d", row.Number)
		}
		if row.Number == t.Child.Number && (row.ID != t.Child.ID || row.Parent != t.Parent.ID ||
			!maps.Equal(row.Types, t.Types) || row.Multisigned != t.Permissions.Multisigned ||
			!maps.Equal(row.Outcomes, t.Oracle.Outcomes)) {
			return errors.New("selected scan row differs from signed target")
		}
	}
	return nil
}
