package differential

import (
	"slices"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/replay"
)

// These writes must reach the native checkpoint comparator even while the
// unanchored Manager deliberately refuses to credit the sweep transactions.
func TestMainnetContractBlockSweepCheckpoint(t *testing.T) {
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	vm, cov, bills, err := f.CheckpointOracles()
	if err != nil || cov == nil || len(bills) != 556 || cov.VMResults != 208 || len(vm) != 208 {
		t.Fatalf("incomplete checkpoint input: %v", err)
	}
	const token = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	outside, inside := 0, 0
	for _, tf := range f.Block.Transactions {
		r, ok := vm[tf.TxID]
		if !ok || len(r.StorageWrites) == 0 {
			continue
		}
		if slices.Contains(f.Scope.ContractTxIDs, tf.TxID) {
			inside++
			continue
		}
		if len(r.StorageWrites) != 1 || len(r.StorageWrites[token]) != 2 {
			t.Fatal("not a sweep pair", tf.TxID)
		}
		outside++
	}
	if outside != 62 || inside != 71 || len(f.Scope.ContractTxIDs) != 72 {
		t.Fatalf("strict write checks: %d scoped plus %d sweep; want 71 plus 62", inside, outside)
	}
	t.Logf("strict checkpoint obligations: %d VM receipts, %d ordered sweep writes outside ordinary scope", len(vm), 2*outside)
}

// Ordinary scope must not mask a lost, modified, or wrongly assigned delta
// before opening a multi-terabyte native parent. The raw receipt archive
// alone has no storage column and cannot detect these changes.
func TestMainnetContractBlockSweepObligations(t *testing.T) {
	for _, which := range []string{"missing scoped", "missing sweep", "missing empty", "unknown becomes empty", "same final balance", "changed receiver", "remove cleared slot"} {
		t.Run(which, func(t *testing.T) {
			f, err := replay.LoadContractBlock("testdata/contract_block.json")
			if err != nil {
				t.Fatal(err)
			}
			id := func(n int) string { return f.Block.Transactions[n].TxID }
			const token = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"
			const recipient = "3085622023659dadda306cf8c7af0a8a26925a827b56976122d39fdf74dcc890"
			first := f.Receipts[id(217)].StorageWrites[token]
			second := f.Receipts[id(224)].StorageWrites[token]
			switch which {
			case "missing scoped":
				delete(f.Receipts, id(9))
			case "missing sweep":
				delete(f.Receipts, id(217))
			case "missing empty":
				delete(f.Receipts, id(125))
			case "unknown becomes empty":
				f.Receipts[id(538)] = f.Receipts[id(125)]
			case "same final balance":
				first[recipient], second[recipient] = second[recipient], first[recipient]
			case "changed receiver":
				first[recipient] = strings.Repeat("0", 64)
			case "remove cleared slot":
				for k := range first {
					if k != recipient {
						delete(first, k)
					}
				}
			}
			f.Scope.ContractTxIDs = []string{id(1)}
			if _, _, _, err = f.CheckpointOracles(); err == nil || !strings.Contains(err.Error(), "storage commitment") {
				t.Fatalf("unbound strict storage evidence: %v", err)
			}
		})
	}
}

var sweepIndices = []int{217, 224, 226, 227, 237, 238, 239, 240, 246, 247, 248, 249, 253, 255, 265, 266, 267, 268, 269, 271, 273, 274, 276, 296, 298, 301, 303, 304, 305, 306, 307, 308, 318, 328, 329, 331, 337, 340, 342, 343, 344, 360, 378, 379, 383, 384, 385, 390, 391, 392, 393, 394, 395, 397, 399, 405, 406, 408, 413, 414, 415, 416}
