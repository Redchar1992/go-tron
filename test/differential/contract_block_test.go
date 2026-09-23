package differential

import (
	"testing"

	"github.com/Redchar1992/go-tron/internal/node"
)

// TestMainnetContractBlockSignoff is the first real-mainnet contract-block acceptance
// milestone. The fixture is a complete block (all 556 transactions), but the VM scope is
// intentionally one selected USDT TriggerSmartContract whose historical code/storage was
// captured. Roots and parent linkage are checked over the complete block; result + event log
// are compared to gettransactioninfobyid. Energy and storage deltas remain explicit follow-up
// dimensions until an archive chainstate/state-delta capture is available.
func TestMainnetContractBlockSignoff(t *testing.T) {
	report, err := node.SignoffContractBlockFile("testdata/contract_block.json")
	if err != nil {
		t.Fatalf("mainnet contract block sign-off: %v", err)
	}
	if !report.RootMatched || !report.ParentLinked {
		t.Fatalf("block root/parent not accepted: %+v", report)
	}
	if report.ContractTxs == 0 || report.Checked != 1 || report.Matched != 1 {
		t.Fatalf("unexpected contract sign-off counts: %+v", report)
	}
	if len(report.Divergences) != 0 {
		t.Fatalf("mainnet contract block divergences: %+v", report.Divergences)
	}
	if report.Unverified != 2 || len(report.UnverifiedFields) != 2 {
		t.Fatalf("unexpected deferred dimensions: %+v", report)
	}
	t.Logf("accepted mainnet block %d (%s): %d contract txs, %d scoped receipt/log checks; energy/storage deferred=%v",
		report.BlockNumber, report.BlockID, report.ContractTxs, report.Checked, report.UnverifiedFields)
}
