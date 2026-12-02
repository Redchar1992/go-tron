package differential

import (
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/node"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// Receipt coverage, scoped Manager execution and historical state coverage are
// separate assertions. A verified block root never implies fee or VM parity.
func TestMainnetContractBlockSignoff(t *testing.T) {
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Block.Transactions) != 556 || len(f.Scope.ContractTxIDs) != 4 || !f.Scope.CompareBaseEnergy || !f.Scope.CompareStorage || !f.Scope.CompareReturn || !f.Scope.CompareLogs {
		t.Fatal("pinned transaction coverage or scope changed")
	}
	r, err := node.SignoffContractBlock(f)
	if err != nil {
		t.Fatal(err)
	}
	if !r.RootMatched || !r.ParentLinked || len(r.Divergences) != 0 {
		t.Fatalf("block, parent, or execution failed: %+v", r)
	}
	c := r.ReceiptOracle
	if c == nil || c.Transactions != 556 || c.VMResults != 208 || c.Outcomes["SUCCESS"] != 201 || c.Outcomes["OUT_OF_ENERGY"] != 7 || len(c.Outcomes) != 2 {
		t.Fatalf("unexpected bulk receipt coverage: %+v", c)
	}
	if r.BlockTransactions != 556 || r.ContractTxs != 208 || len(r.SkippedContractTxIDs) != 204 || r.Checked != 4 || r.Matched != 4 {
		t.Fatalf("unexpected execution coverage: %+v", r)
	}
	deferFields := []string{"block:prestate"}
	var checks []replay.BaseEnergyCheck
	for i, id := range f.Scope.ContractTxIDs {
		deferFields = append(deferFields, id+":energy")
		tc := []int64{64285, 64285, 130285, 99764}[i]
		pc := []int64{49635, 49635, 100635, 77076}[i]
		checks = append(checks, replay.BaseEnergyCheck{TxID: id, VM: tc - pc, ReceiptTotal: tc, ReceiptPenalty: pc})
	}
	if r.PreStateAnchorMatched || r.Unverified != len(deferFields) || !slices.Equal(r.UnverifiedFields, deferFields) || !slices.Equal(r.BaseEnergyChecks, checks) {
		t.Fatalf("incorrect scope or metering: %+v", r)
	}
	var missing []string
	for _, read := range r.StorageReads {
		if !read.Provided {
			missing = append(missing, read.Slot)
		}
	}
	if len(r.StorageReads) != 10 || len(missing) != 0 {
		t.Fatalf("archive inputs changed: %+v", r.StorageReads)
	}
	t.Logf("block %d: 556 receipt identities; VM results %v; Manager executed %d/%d, matched=%d; %d/%d storage inputs missing; full fees unverified", r.BlockNumber, c.Outcomes, r.Checked, r.ContractTxs, r.Matched, len(missing), len(r.StorageReads))
}

func TestMainnetContractBlockNeedsEarlierSenderWrites(t *testing.T) {
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	// Deleting the first transfer but keeping the same parent must break both
	// subsequent post-balances. The independent user's approve must still match.
	f.Scope.ContractTxIDs = f.Scope.ContractTxIDs[1:]
	r, err := node.SignoffContractBlock(f)
	if err != nil {
		t.Fatal(err)
	}
	if r.Checked != 3 || r.Matched != 1 || len(r.Divergences) != 2 {
		t.Fatalf("dropped predecessor falsely signed off: %+v", r)
	}
	for i, d := range r.Divergences {
		if d.TxID != f.Scope.ContractTxIDs[i] || d.Field != "storageWrites" {
			t.Fatalf("want a sender-state mismatch, got %+v", d)
		}
	}
}
