package differential

import (
	"testing"

	"github.com/Redchar1992/go-tron/internal/node"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// TestMainnetContractBlockSignoff is the first real-mainnet contract-block acceptance
// milestone. The fixture is a complete block (all 556 transactions), but the VM scope is
// intentionally one selected USDT TriggerSmartContract with mixed-provenance inputs.
// Roots and parent linkage are checked over the complete block; result + event log
// are compared to gettransactioninfobyid, and the storage delta is checked against the pinned
// java-tron replay oracle. Base energy is compared to the confirmed receipt, excluding its dynamic
// penalty. Full resource billing and the other transactions remain unverified.
func TestMainnetContractBlockSignoff(t *testing.T) {
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Block.Transactions) != 556 || len(f.Scope.ContractTxIDs) != 1 || !f.Scope.CompareBaseEnergy || !f.Scope.CompareStorage || !f.Scope.CompareReturn || !f.Scope.CompareLogs {
		t.Fatal("pinned transaction coverage or verification scope changed")
	}
	report, err := node.SignoffContractBlock(f)
	if err != nil {
		t.Fatalf("mainnet contract block sign-off: %v", err)
	}
	if !report.RootMatched || !report.ParentLinked {
		t.Fatalf("block root/parent not accepted: %+v", report)
	}
	if len(report.Divergences) != 0 {
		t.Fatalf("mainnet contract block divergences: %+v", report.Divergences)
	}
	if report.BlockTransactions != 556 || report.ContractTxs != 208 || len(report.SkippedContractTxIDs) != 207 || report.Checked != 1 || report.Matched != 1 {
		t.Fatalf("unexpected contract sign-off counts: %+v", report)
	}
	if report.PreStateAnchorMatched || report.Unverified != 2 || len(report.UnverifiedFields) != 2 || report.UnverifiedFields[0] != "block:prestate" || report.UnverifiedFields[1] != f.Scope.ContractTxIDs[0]+":energy" {
		t.Fatalf("unexpected deferred dimensions: %+v", report)
	}
	if len(report.BaseEnergyChecks) != 1 || report.BaseEnergyChecks[0] != (replay.BaseEnergyCheck{
		TxID: f.Scope.ContractTxIDs[0], VM: 14650, ReceiptTotal: 64285, ReceiptPenalty: 49635,
	}) {
		t.Fatalf("unexpected VM measurement or chain receipt: %+v", report.BaseEnergyChecks)
	}
	if len(report.StorageReads) == 0 {
		t.Fatal("empty historical storage read set")
	}
	var missing []string
	for _, r := range report.StorageReads {
		if !r.Provided {
			missing = append(missing, r.Slot)
		}
	}
	t.Logf("observed %d distinct archive storage inputs; %d missing from the mixed fixture: %v", len(report.StorageReads), len(missing), missing)
	t.Logf("accepted mainnet block %d (%s): %d contract txs, %d scoped receipt/log/storage/base-energy checks; deferred=%v",
		report.BlockNumber, report.BlockID, report.ContractTxs, report.Checked, report.UnverifiedFields)
}
