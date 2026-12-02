package replay

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestMainnetContractBlockCheckpointNeedsVMReceipt(t *testing.T) {
	f, e := LoadContractBlock(filepath.Join("..", "..", "test", "differential", "testdata", "contract_block.json"))
	if e != nil {
		t.Fatal(e)
	}
	// Keep a real, properly paired native transaction and receipt: its wire
	// checks still pass, but it cannot constitute a contract-block sign-off.
	f.Block.Transactions = f.Block.Transactions[:1]
	f.blockInfos = f.blockInfos[:1]
	f.Receipts = nil
	if _, cov, e := f.ResolvedReceipts(); e != nil || cov.Transactions != 1 || cov.VMResults != 0 {
		t.Fatalf("invalid native control: %+v %v", cov, e)
	}
	if _, _, _, e = f.CheckpointOracles(); e == nil || !strings.Contains(e.Error(), "at least one VM") {
		t.Fatalf("vacuous contract checkpoint accepted: %v", e)
	}
}
