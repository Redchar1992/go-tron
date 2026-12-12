package differential

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/address"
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
	if len(f.Block.Transactions) != 556 || len(f.Scope.ContractTxIDs) != 36 || !f.Scope.CompareBaseEnergy || !f.Scope.CompareStorage || !f.Scope.RequireKnownStorage || !f.Scope.CompareReturn || !f.Scope.CompareLogs {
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
	if r.BlockTransactions != 556 || r.ContractTxs != 208 || len(r.SkippedContractTxIDs) != 172 || r.Checked != 36 || r.Matched != 36 {
		t.Fatalf("unexpected execution coverage: %+v", r)
	}
	deferFields := []string{"block:prestate"}
	var checks []replay.BaseEnergyCheck
	indices := append(slices.Clone(orderedTransfers), 1, 5, 6, 54, 97, 110, 125)
	slices.Sort(indices)
	// These are held-out mainnet expectations only. No receipt chooses a
	// transfer, initializes storage, or supplies its execution budget.
	zeroRecipients := []int{5, 97, 254, 272, 295, 316, 317, 354, 356, 357, 359, 361, 377, 380, 396, 401, 402, 410}
	for i, index := range indices {
		id := f.Block.Transactions[index].TxID
		if id != f.Scope.ContractTxIDs[i] {
			t.Fatal("scope is not the expected order of signed transactions")
		}
		if index == 125 {
			if w := r.ZeroBudgetFault; w == nil || w.TxID != id || w.Liquid != 38 || w.Price != 100 || w.Limit != 0 || w.SignedRows != 114 {
				t.Fatalf("missing independent fault match: %+v", w)
			}
			deferFields = append(deferFields, id+":baseEnergy", id+":energy")
			continue
		}
		total, penalty := int64(64285), int64(49635)
		if slices.Contains(zeroRecipients, index) {
			total, penalty = 130285, 100635
		} else if index == 110 {
			total, penalty = 99764, 77076
		}
		deferFields = append(deferFields, id+":energy")
		checks = append(checks, replay.BaseEnergyCheck{TxID: id, VM: total - penalty, ReceiptTotal: total, ReceiptPenalty: penalty})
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
	if len(r.StorageReads) != 45 || len(missing) != 0 {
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
	// subsequent post-balances, not the independent callers.
	f.Scope.ContractTxIDs = f.Scope.ContractTxIDs[1:]
	r, err := node.SignoffContractBlock(f)
	if err != nil {
		t.Fatal(err)
	}
	if r.Checked != 35 || r.Matched != 33 || len(r.Divergences) != 2 {
		t.Fatalf("dropped predecessor falsely signed off: %+v", r)
	}
	for i, d := range r.Divergences {
		if d.TxID != f.Block.Transactions[[]int{54, 97}[i]].TxID || d.Field != "storageWrites" {
			t.Fatalf("want a sender-state mismatch, got %+v", d)
		}
	}
}

// #380 initializes a recipient seen again at #387. Dropping the predecessor
// must break *both* the two written words and the zero/nonzero SSTORE price.
func TestMainnetContractBlockNeedsEarlierRecipientWrites(t *testing.T) {
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	txID := func(i int) string { return f.Block.Transactions[i].TxID }
	f.Scope.ContractTxIDs = slices.DeleteFunc(f.Scope.ContractTxIDs, func(id string) bool { return id == txID(380) })
	r, err := node.SignoffContractBlock(f)
	if err != nil {
		t.Fatal(err)
	}
	var storage, energy bool
	for _, d := range r.Divergences {
		if d.TxID == txID(387) {
			storage = storage || d.Field == "storageWrites"
			energy = energy || d.Field == "baseEnergy" && d.Got == "29650" && d.Want == "14650"
		}
	}
	if !energy || !storage || r.Checked != 35 {
		t.Fatalf("lost recipient dependency: energy=%t storage=%t checked=%d", energy, storage, r.Checked)
	}
}

// The 27 signed debits use every base unit. A one-unit shortage must
// first fail at the last transfer; a surplus preserves success but not
// the independently expected writes. Do not seed a fresh balance per tx.
func TestMainnetContractBlockOrderedDepletion(t *testing.T) {
	const token = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	a, err := address.FromBase58("THkACNWEzcmQKotSkEKYvNETEWeavsjWpK")
	if err != nil {
		t.Fatal(err)
	}
	key := holderSlot(a)
	const initial int64 = 13_058_840_000
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	last := f.Block.Transactions[410].TxID
	words := f.PreState.Accounts[token].Storage
	if words[key] != fmt.Sprintf("%064x", initial) || f.Receipts[last].StorageWrites[token][key] != fmt.Sprintf("%064x", 0) {
		t.Fatal("expected exact exhaustion of the independently reconstructed principal")
	}
	for _, delta := range []int64{-1, 0, 1} {
		words[key] = fmt.Sprintf("%064x", initial+delta)
		r, e := node.SignoffContractBlock(f)
		if e != nil {
			t.Fatal(e)
		}
		var changed, failed bool
		for _, d := range r.Divergences {
			if d.Field == "result" {
				if d.TxID != last {
					t.Fatalf("unexpected earlier failure at %s", d.TxID)
				}
				failed = true
			}
			if d.Field == "storageWrites" && d.TxID == last {
				changed = true
			}
		}
		if r.Checked != 36 || (r.Matched == 36) != (delta == 0) || failed != (delta < 0) || changed != (delta != 0) {
			t.Fatalf("delta=%d checked=%d matched=%d failed=%t changed=%t", delta, r.Checked, r.Matched, failed, changed)
		}
		t.Logf("sender delta %+d: matched %d/%d, final result mismatch=%t, final write mismatch=%t", delta, r.Matched, r.Checked, failed, changed)
	}
}
