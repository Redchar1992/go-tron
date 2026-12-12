package differential

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/node"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// Receipt coverage, scoped Manager execution and historical state coverage are
// separate assertions. A verified block root never implies fee or VM parity.
func TestMainnetContractBlockSignoff(t *testing.T) {
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Block.Transactions) != 556 || len(f.Scope.ContractTxIDs) != 72 || !f.Scope.CompareBaseEnergy || !f.Scope.CompareStorage || !f.Scope.RequireKnownStorage || !f.Scope.CompareReturn || !f.Scope.CompareLogs {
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
	if r.BlockTransactions != 556 || r.ContractTxs != 208 || len(r.SkippedContractTxIDs) != 136 || r.Checked != 72 || r.Matched != 72 {
		t.Fatalf("unexpected execution coverage: %+v", r)
	}
	deferFields := []string{"block:prestate"}
	var checks []replay.BaseEnergyCheck
	indices := append(slices.Clone(orderedTransfers), 1, 5, 6, 54, 97, 110, 125)
	indices = append(indices, activeTransfers...)
	indices = append(indices, dualTransfers...)
	indices = append(indices, singleTransfers...)
	slices.Sort(indices)
	// These are held-out mainnet expectations only. No receipt chooses a
	// transfer, initializes storage, or supplies its execution budget.
	zeroRecipients := []int{5, 10, 40, 41, 77, 97, 213, 225, 254, 260, 272, 295, 316, 317, 347, 354, 356, 357, 359, 361, 377, 380, 396, 401, 402, 410, 424, 444, 461, 468, 472, 523}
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
	if len(r.StorageReads) != 121 || len(missing) != 0 {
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
	for _, tc := range []struct {
		first int
		later []int
	}{
		{1, []int{54, 97}},
		{315, []int{347, 444, 461, 501}},
		{55, []int{114, 156, 232, 400, 499, 555}},
	} {
		t.Run(fmt.Sprintf("omit_%d", tc.first), func(t *testing.T) {
			f, err := replay.LoadContractBlock("testdata/contract_block.json")
			if err != nil {
				t.Fatal(err)
			}
			// Deleting the first transfer but keeping the same parent must break all
			// subsequent post-balances, not the independent callers.
			first := f.Block.Transactions[tc.first].TxID
			f.Scope.ContractTxIDs = slices.DeleteFunc(f.Scope.ContractTxIDs, func(id string) bool { return id == first })
			r, err := node.SignoffContractBlock(f)
			if err != nil {
				t.Fatal(err)
			}
			if r.Checked != 71 || r.Matched != 71-len(tc.later) || len(r.Divergences) != len(tc.later) {
				t.Fatalf("dropped predecessor falsely signed off: %+v", r)
			}
			for i, d := range r.Divergences {
				if d.TxID != f.Block.Transactions[tc.later[i]].TxID || d.Field != "storageWrites" {
					t.Fatalf("want a sender-state mismatch, got %+v", d)
				}
			}
		})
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
	if !energy || !storage || r.Checked != 71 {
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
		if r.Checked != 72 || (r.Matched == 72) != (delta == 0) || failed != (delta < 0) || changed != (delta != 0) {
			t.Fatalf("delta=%d checked=%d matched=%d failed=%t changed=%t", delta, r.Checked, r.Matched, failed, changed)
		}
		t.Logf("sender delta %+d: matched %d/%d, final result mismatch=%t, final write mismatch=%t", delta, r.Matched, r.Checked, failed, changed)
	}
}

// #10 is a first-day destination with a signed 0x41 prefix. The explicit
// zero is required at the 20-byte mapping key, not at a 21-byte pseudo-key.
func TestMainnetContractBlockPrefixedRecipientNeedsKnownZero(t *testing.T) {
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.Block.Transactions[10].BuildTx()
	if err != nil {
		t.Fatal(err)
	}
	var op core.TriggerSmartContract
	if err := tx.RawData.Contract[0].Parameter.UnmarshalTo(&op); err != nil || len(op.Data) != 68 || op.Data[15] != 0x41 {
		t.Fatalf("expected original prefixed address: %v", err)
	}
	recipient, err := address.FromBytes(op.Data[15:36])
	if err != nil {
		t.Fatal(err)
	}
	key := holderSlot(recipient)
	storage := f.PreState.Accounts[fmt.Sprintf("%x", op.ContractAddress)].Storage
	if storage[key] != strings.Repeat("0", 64) {
		t.Fatal("missing explicit parent zero")
	}
	delete(storage, key)
	r, err := node.SignoffContractBlock(f)
	if err == nil || !strings.Contains(err.Error(), key) || r == nil || r.PreStateAnchorMatched || r.Matched != 0 {
		t.Fatalf("unknown recipient slot: result=%v error=%v", r, err)
	}
}
