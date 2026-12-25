package replay

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func cloneFailedStorageFixture131(f *ContractBlockFixture) *ContractBlockFixture {
	g := cloneBillingFixture118(f)
	g.Receipts = copySnapshotReceipts124(f.Receipts)
	return g
}

func detachedFailedStorageSnapshot131(s checkpointSnapshot124) checkpointSnapshot124 {
	return checkpointSnapshot124{copySnapshotView124(s.resolved), copySnapshotView124(s.checkpoint)}
}

func storageSnapshotData131(s billingSnapshot118) bool {
	return s.vm != nil || s.cov != nil || s.bills != nil
}

func oneSyntheticStorageWord131() map[string]map[string]string {
	return map[string]map[string]string{
		"41" + strings.Repeat("a", 40): {strings.Repeat("1", 64): strings.Repeat("2", 64)},
	}
}

func replaceFailedStorageOverlay131(f *ContractBlockFixture, i int, writes map[string]map[string]string) func() {
	id := f.Block.Transactions[i].TxID
	before, exists := f.Receipts[id]
	edited := before
	edited.StorageWrites = writes
	f.Receipts[id] = edited
	return func() {
		if exists {
			f.Receipts[id] = before
		} else {
			delete(f.Receipts, id)
		}
	}
}

func expectFailedStorageRestored131(t *testing.T, g *ContractBlockFixture, want checkpointSnapshot124) {
	t.Helper()
	got, a, b := readCheckpointSnapshot124(g)
	if a != nil || b != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("original projections did not restore on the same fixture object")
	}
}

func failedStorageError131(f *ContractBlockFixture, i int) string {
	return fmt.Sprintf("replay: nonempty committed storage contradicts failed VM result %s at block %d transaction %d",
		f.blockInfos[i].Resource.Result, f.Block.Number, i)
}

func requireBothFailedStorageErrors131(t *testing.T, s checkpointSnapshot124, a, b error, diagnostic string) {
	t.Helper()
	if a == nil || b == nil || a.Error() != diagnostic || b.Error() != diagnostic ||
		storageSnapshotData131(s.resolved) || storageSnapshotData131(s.checkpoint) {
		t.Error("both archive entrypoints must return the expected rejection with no map, coverage or bills")
	}
}

// Before the change, this must demonstrate a full projection leaking from
// ResolvedReceipts and a later rejection by the original checkpoint pin.
// After it, both archive readers must reject at the same receipt position.
func probeFailedStorage131(t *testing.T, g *ContractBlockFixture, want checkpointSnapshot124, i int, writes map[string]map[string]string) {
	t.Helper()
	id := g.Block.Transactions[i].TxID
	expectedBad := copySnapshotReceipts124(want.resolved.vm)
	out := expectedBad[id]
	out.StorageWrites = writes
	expectedBad[id] = out
	got, a, b := readCheckpointSnapshot124(g)
	exposed := a == nil && reflect.DeepEqual(got.resolved.vm, expectedBad) && reflect.DeepEqual(got.resolved.cov, want.resolved.cov)
	outerPin := b != nil && strings.HasPrefix(b.Error(), "checkpoint storage commitment mismatch: have ") &&
		strings.HasSuffix(b.Error(), ", want "+g.CheckpointStorageSHA256)
	wantErr := failedStorageError131(g, i)
	resolvedRejected := a != nil && a.Error() == wantErr
	checkpointRejected := b != nil && b.Error() == wantErr
	t.Logf("position=%d status=%s overall=%s resolved_exposed_full=%t resolved_partial=%t checkpoint_original_pin_error=%t checkpoint_partial=%t resolved_failed_storage_error=%t checkpoint_failed_storage_error=%t",
		i, g.blockInfos[i].Resource.Result, g.blockInfos[i].Overall, exposed, storageSnapshotData131(got.resolved),
		outerPin, storageSnapshotData131(got.checkpoint), resolvedRejected, checkpointRejected)
	if resolvedRejected && checkpointRejected {
		t.Log(wantErr)
	}
	requireBothFailedStorageErrors131(t, got, a, b, wantErr)
}

func TestReceiptFailedStorage131(t *testing.T) {
	f := originalSnapshot124(t)
	got, a, b := readCheckpointSnapshot124(f)
	if a != nil || b != nil {
		t.Fatal("the unchanged archive must resolve at both entrypoints")
	}
	requireSnapshotShape124(t, f, got)
	baseline := detachedFailedStorageSnapshot131(got)
	pin := f.CheckpointStorageSHA256

	for _, c := range []struct {
		name    string
		pos     int
		wantNil bool
	}{
		{"unknown-105", 105, true},
		{"empty-125", 125, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := cloneFailedStorageFixture131(f)
			expectFailedStorageRestored131(t, g, baseline)
			id := g.Block.Transactions[c.pos].TxID
			entry := g.blockInfos[c.pos]
			r := baseline.resolved.vm[id]
			_, hasInline := g.Receipts[id]
			if entry.Overall != "FAILED" || entry.Resource.Result != "OUT_OF_ENERGY" || r.Result != "OUT_OF_ENERGY" ||
				entry.Resource.EnergyUsageTotal != nil || entry.Resource.EnergyPenaltyTotal != nil ||
				(r.StorageWrites == nil) != c.wantNil || len(r.StorageWrites) != 0 || hasInline == c.wantNil {
				t.Fatalf("the pinned failure state at position %d is not the intended control", c.pos)
			}
			t.Logf("original position=%d status=%s overall=%s unknown_storage=%t known_empty=%t; both entrypoints match",
				c.pos, r.Result, entry.Overall, c.wantNil, !c.wantNil)
			writes := oneSyntheticStorageWord131()
			restore := replaceFailedStorageOverlay131(g, c.pos, writes)
			defer func() {
				restore()
				if g.CheckpointStorageSHA256 != pin || g.ReceiptArchiveSHA256 != f.ReceiptArchiveSHA256 ||
					!reflect.DeepEqual(g.Receipts, f.Receipts) || !reflect.DeepEqual(g.blockInfos, f.blockInfos) {
					t.Fatal("only the independent inline map entry may have been edited")
				}
				expectFailedStorageRestored131(t, g, baseline)
				expectFailedStorageRestored131(t, f, baseline)
				t.Logf("position=%d recovery: original nil/empty state, both snapshots and commitments match in the same process", c.pos)
			}()
			if g.CheckpointStorageSHA256 != pin || reflect.DeepEqual(g.Receipts, f.Receipts) {
				t.Fatal("the variant must have a separate changed map and the original commitment")
			}
			probeFailedStorage131(t, g, baseline, c.pos, writes)
		})
	}

	t.Run("first-conflict-in-block-order", func(t *testing.T) {
		g := cloneFailedStorageFixture131(f)
		// Install the later violation first. The reporting position must be
		// the earliest in the block, not the first visited map entry.
		later := replaceFailedStorageOverlay131(g, 125, oneSyntheticStorageWord131())
		first := replaceFailedStorageOverlay131(g, 105, oneSyntheticStorageWord131())
		defer func() {
			first()
			later()
			expectFailedStorageRestored131(t, g, baseline)
		}()
		current, a, b := readCheckpointSnapshot124(g)
		requireBothFailedStorageErrors131(t, current, a, b, failedStorageError131(g, 105))
		t.Log("two nonempty failed supplements: position 105 wins over 125")
	})

	t.Run("other-failed-vm-result", func(t *testing.T) {
		// Independent in-memory status control, not a new binding or a
		// claim that the archived row actually reverted.
		g := cloneFailedStorageFixture131(f)
		const pos = 105
		g.Block.Transactions = slices.Clone(g.Block.Transactions)
		tx := &g.Block.Transactions[pos]
		tx.Ret = slices.Clone(tx.Ret)
		tx.Ret[0].ContractRet = "REVERT"
		g.blockInfos[pos].Resource.Result = "REVERT"
		alt, a, b := readCheckpointSnapshot124(g)
		if a != nil || b != nil || alt.checkpoint.cov == nil || alt.checkpoint.cov.Outcomes["REVERT"] != 1 ||
			alt.resolved.vm[tx.TxID].StorageWrites != nil || g.CheckpointStorageSHA256 != pin {
			t.Fatal("the separate REVERT control with unknown storage must resolve")
		}
		restore := replaceFailedStorageOverlay131(g, pos, oneSyntheticStorageWord131())
		defer func() {
			restore()
			expectFailedStorageRestored131(t, g, alt)
			expectFailedStorageRestored131(t, f, baseline)
		}()
		current, a, b := readCheckpointSnapshot124(g)
		requireBothFailedStorageErrors131(t, current, a, b, failedStorageError131(g, pos))
		t.Log("synthetic REVERT also rejects nonempty committed writes")
	})

	t.Run("success-write-and-unknown-controls", func(t *testing.T) {
		for _, view := range []billingSnapshot118{baseline.resolved, baseline.checkpoint} {
			written := view.vm[f.Block.Transactions[1].TxID]
			unknown := view.vm[f.Block.Transactions[3].TxID]
			if written.Result != "SUCCESS" || unknown.Result != "SUCCESS" || unknown.StorageWrites != nil {
				t.Fatal("original successful writer or unknown storage disappeared")
			}
			words := 0
			for _, slots := range written.StorageWrites {
				words += len(slots)
			}
			if words != 2 {
				t.Fatal("original successful writer must retain both words")
			}
			if _, ok := view.vm[f.Block.Transactions[0].TxID]; ok {
				t.Fatal("native transaction must not turn into a VM result")
			}
		}
		t.Log("both entrypoints preserve successful writes, successful unknown storage, and the native denominator")
	})

	t.Run("success-explicit-empty-is-allowed", func(t *testing.T) {
		g := cloneFailedStorageFixture131(f)
		restore := replaceFailedStorageOverlay131(g, 3, map[string]map[string]string{})
		defer func() {
			restore()
			expectFailedStorageRestored131(t, g, baseline)
		}()
		current, a, b := readCheckpointSnapshot124(g)
		id := f.Block.Transactions[3].TxID
		if a != nil || current.resolved.cov == nil || current.resolved.vm[id].StorageWrites == nil ||
			len(current.resolved.vm[id].StorageWrites) != 0 || current.resolved.vm[id].Result != "SUCCESS" ||
			b == nil || !strings.HasPrefix(b.Error(), "checkpoint storage commitment mismatch:") ||
			storageSnapshotData131(current.checkpoint) {
			t.Fatal("success can resolve known-empty writes but must not change the original checkpoint pin")
		}
		t.Log("successful known-empty control resolves; the unchanged outer commitment still rejects the edit")
	})

	t.Run("native-supplement-stays-rejected", func(t *testing.T) {
		g := cloneFailedStorageFixture131(f)
		restore := replaceFailedStorageOverlay131(g, 0, oneSyntheticStorageWord131())
		defer func() {
			restore()
			expectFailedStorageRestored131(t, g, baseline)
		}()
		current, a, b := readCheckpointSnapshot124(g)
		requireBothFailedStorageErrors131(t, current, a, b,
			fmt.Sprintf("replay: inline receipt %s absent from bulk VM set", g.Block.Transactions[0].TxID))
		t.Log("native supplement still fails the VM-set check")
	})

	t.Run("inline-oracle-conflict-keeps-priority", func(t *testing.T) {
		g := cloneFailedStorageFixture131(f)
		const pos = 125
		restore := replaceFailedStorageOverlay131(g, pos, oneSyntheticStorageWord131())
		defer func() {
			restore()
			expectFailedStorageRestored131(t, g, baseline)
		}()
		id := g.Block.Transactions[pos].TxID
		extra := g.Receipts[id]
		extra.Fee++
		g.Receipts[id] = extra
		current, a, b := readCheckpointSnapshot124(g)
		requireBothFailedStorageErrors131(t, current, a, b,
			fmt.Sprintf("replay: inline receipt contradicts bulk oracle for %s", id))
		t.Log("an inconsistent inline oracle still fails before the committed-storage rule for that row")
	})
}
