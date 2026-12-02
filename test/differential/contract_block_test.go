package differential

import (
	"slices"
	"strings"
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
	if len(f.Block.Transactions) != 556 || len(f.Scope.ContractTxIDs) != 7 || !f.Scope.CompareBaseEnergy || !f.Scope.CompareStorage || !f.Scope.RequireKnownStorage || !f.Scope.CompareReturn || !f.Scope.CompareLogs {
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
	if r.BlockTransactions != 556 || r.ContractTxs != 208 || len(r.SkippedContractTxIDs) != 201 || r.Checked != 7 || r.Matched != 7 {
		t.Fatalf("unexpected execution coverage: %+v", r)
	}
	deferFields := []string{"block:prestate"}
	var checks []replay.BaseEnergyCheck
	for i, id := range f.Scope.ContractTxIDs[:6] {
		deferFields = append(deferFields, id+":energy")
		if id != f.Block.Transactions[[]int{1, 5, 6, 54, 97, 110}[i]].TxID {
			t.Fatal("scope is not the expected order of signed transactions")
		}
		tc := []int64{64285, 130285, 64285, 64285, 130285, 99764}[i]
		pc := []int64{49635, 100635, 49635, 49635, 100635, 77076}[i]
		checks = append(checks, replay.BaseEnergyCheck{TxID: id, VM: tc - pc, ReceiptTotal: tc, ReceiptPenalty: pc})
	}
	fault := f.Block.Transactions[125].TxID
	if w := r.ZeroBudgetFault; w == nil || w.TxID != fault || f.Scope.ContractTxIDs[6] != fault || w.Liquid != 38 || w.Price != 100 || w.Limit != 0 || w.SignedRows != 114 {
		t.Fatalf("missing independent fault match: %+v", w)
	}
	deferFields = append(deferFields, fault+":baseEnergy", fault+":energy")
	if r.PreStateAnchorMatched || r.Unverified != len(deferFields) || !slices.Equal(r.UnverifiedFields, deferFields) || !slices.Equal(r.BaseEnergyChecks, checks) {
		t.Fatalf("incorrect scope or metering: %+v", r)
	}
	var missing []string
	for _, read := range r.StorageReads {
		if !read.Provided {
			missing = append(missing, read.Slot)
		}
	}
	if len(r.StorageReads) != 16 || len(missing) != 0 {
		t.Fatalf("archive inputs changed: %+v", r.StorageReads)
	}
	t.Logf("block %d: 556 receipt identities; VM results %v; Manager executed %d/%d, matched=%d; %d/%d storage inputs missing; full fees unverified", r.BlockNumber, c.Outcomes, r.Checked, r.ContractTxs, r.Matched, len(missing), len(r.StorageReads))
}

// A missing zero is not a known historical zero, even when it produces exactly
// the right event and storage writes in both VMs.
func TestMainnetContractBlockRejectsUnknownZero(t *testing.T) {
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	const token = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	const feeSlot = "0000000000000000000000000000000000000000000000000000000000000003"
	value, supplied := f.PreState.Accounts[token].Storage[feeSlot]
	if !supplied || strings.Trim(value, "0") != "" {
		t.Fatal("control requires an explicitly supplied zero")
	}
	delete(f.PreState.Accounts[token].Storage, feeSlot)
	r, err := node.SignoffContractBlock(f)
	if err == nil || !strings.Contains(err.Error(), feeSlot) || r == nil || r.PreStateAnchorMatched || r.Matched != 0 {
		t.Fatalf("missing zero accepted or misreported: %+v, %v", r, err)
	}
}

func TestMainnetContractBlockNeedsEarlierSenderWrites(t *testing.T) {
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	// Deleting the first transfer but keeping the same parent must break both
	// subsequent post-balances, not the two independent transfers or approval.
	f.Scope.ContractTxIDs = f.Scope.ContractTxIDs[1:]
	r, err := node.SignoffContractBlock(f)
	if err != nil {
		t.Fatal(err)
	}
	if r.Checked != 6 || r.Matched != 4 || len(r.Divergences) != 2 {
		t.Fatalf("dropped predecessor falsely signed off: %+v", r)
	}
	for i, d := range r.Divergences {
		if d.TxID != f.Block.Transactions[[]int{54, 97}[i]].TxID || d.Field != "storageWrites" {
			t.Fatalf("want a sender-state mismatch, got %+v", d)
		}
	}
}
