package replay

import (
	"maps"
	"reflect"
	"slices"
	"testing"
)

type checkpointSnapshot124 struct {
	resolved, checkpoint billingSnapshot118
}

func readCheckpointSnapshot124(f *ContractBlockFixture) (checkpointSnapshot124, error, error) {
	vm, cov, err := f.ResolvedReceipts()
	checkpointVM, checkpointCov, bills, checkpointErr := f.CheckpointOracles()
	return checkpointSnapshot124{billingSnapshot118{vm, cov, nil}, billingSnapshot118{checkpointVM, checkpointCov, bills}}, err, checkpointErr
}

// The comparison snapshots must not retain references into either the
// returned projection or the fixture, including an empty (but known) write map.
func copySnapshotReceipts124(src map[string]Receipt) map[string]Receipt {
	if src == nil {
		return nil
	}
	dst := make(map[string]Receipt, len(src))
	for id, r := range src {
		r.EnergyPenaltyTotal = cloneBillingValue118(r.EnergyPenaltyTotal)
		r.ContractResult = slices.Clone(r.ContractResult)
		r.Logs = slices.Clone(r.Logs)
		for i := range r.Logs {
			r.Logs[i].Topics = slices.Clone(r.Logs[i].Topics)
		}
		if r.StorageWrites != nil {
			writes := make(map[string]map[string]string, len(r.StorageWrites))
			for contract, slots := range r.StorageWrites {
				writes[contract] = maps.Clone(slots)
			}
			r.StorageWrites = writes
		}
		dst[id] = r
	}
	return dst
}

func copySnapshotView124(src billingSnapshot118) billingSnapshot118 {
	dst := billingSnapshot118{vm: copySnapshotReceipts124(src.vm), bills: slices.Clone(src.bills)}
	for i := range dst.bills {
		dst.bills[i].EnergyTotal = cloneBillingValue118(dst.bills[i].EnergyTotal)
	}
	if src.cov != nil {
		cov := *src.cov
		cov.Outcomes = maps.Clone(cov.Outcomes)
		if cov.Storage != nil {
			s := *cov.Storage
			cov.Storage = &s
		}
		dst.cov = &cov
	}
	return dst
}

func originalSnapshot124(t *testing.T) *ContractBlockFixture {
	t.Helper()
	f, err := LoadContractBlock(targetBase + ".json")
	if err != nil || f.Block.Number != 86495208 || len(f.blockInfos) != 556 ||
		f.ReceiptArchiveSHA256 != "ed9119f9a3be29ea55a61ef96629ad944c09a4258e67deb22f81aedae86758a6" {
		t.Fatal("could not load the pinned 556-row receipt archive")
	}
	return f
}

func requireSnapshotShape124(t *testing.T, f *ContractBlockFixture, s checkpointSnapshot124) {
	t.Helper()
	r, c := s.resolved, s.checkpoint
	if len(r.vm) != 208 || len(c.bills) != 556 || !reflect.DeepEqual(r.vm, c.vm) || r.cov == nil || c.cov == nil {
		t.Fatal("original resolved and checkpoint projections disagree")
	}
	if r.cov.Transactions != 556 || r.cov.VMResults != 208 || len(r.cov.Outcomes) != 2 ||
		r.cov.Outcomes["SUCCESS"] != 201 || r.cov.Outcomes["OUT_OF_ENERGY"] != 7 ||
		c.cov.Transactions != 556 || c.cov.VMResults != 208 || !reflect.DeepEqual(r.cov.Outcomes, c.cov.Outcomes) ||
		r.cov.Storage != nil || c.cov.Storage == nil || *c.cov.Storage != (StorageCoverage{
		SHA256:     "f3f737a6aeaac241e39435b78298699ec4b02f76e34e2833186fe664aeb74058",
		WithWrites: 133, Empty: 1, Unknown: 74, Words: 265,
	}) {
		t.Fatal("original receipt and storage coverage disagrees with the frozen archive")
	}
	var missing []int
	for i, bill := range c.bills {
		if bill.ID != f.Block.Transactions[i].TxID {
			t.Fatalf("bill out of order at position %d", i)
		}
		if _, ok := r.vm[bill.ID]; ok && bill.EnergyTotal == nil {
			missing = append(missing, i)
		}
	}
	if !slices.Equal(missing, []int{105, 125, 170, 299, 352, 447, 530}) {
		t.Fatalf("wrong missing VM totals: %v", missing)
	}
	bill := c.bills[231]
	row := r.vm[bill.ID]
	unknown, empty := r.vm[c.bills[105].ID], r.vm[c.bills[125].ID]
	words := 0
	for _, slots := range r.vm[c.bills[1].ID].StorageWrites {
		words += len(slots)
	}
	if bill.EnergyTotal == nil || *bill.EnergyTotal != 130285 || row.EnergyPenaltyTotal == nil || *row.EnergyPenaltyTotal != 100635 ||
		len(row.ContractResult) != 1 || len(row.Logs) != 1 || len(row.Logs[0].Topics) != 3 ||
		unknown.EnergyPenaltyTotal != nil || unknown.Logs == nil || len(unknown.Logs) != 0 || unknown.StorageWrites != nil ||
		empty.EnergyPenaltyTotal != nil || empty.StorageWrites == nil || len(empty.StorageWrites) != 0 || words != 2 {
		t.Fatal("pinned row values or nil/empty semantics changed")
	}
}

func TestCheckpointSnapshot124(t *testing.T) {
	type edit struct {
		name  string
		apply func(*checkpointSnapshot124)
	}
	for _, tc := range []edit{
		{"bill-231", func(s *checkpointSnapshot124) { *s.checkpoint.bills[231].EnergyTotal = 130286 }},
		{"topic-231", func(s *checkpointSnapshot124) {
			s.resolved.vm[s.checkpoint.bills[231].ID].Logs[0].Topics[0] = "edited-topic"
		}},
		{"penalty-231", func(s *checkpointSnapshot124) {
			*s.checkpoint.vm[s.checkpoint.bills[231].ID].EnergyPenaltyTotal = 100636
		}},
		{"contract-result-231", func(s *checkpointSnapshot124) {
			s.resolved.vm[s.checkpoint.bills[231].ID].ContractResult[0] = "edited-result"
		}},
		{"log-record-231", func(s *checkpointSnapshot124) {
			s.checkpoint.vm[s.checkpoint.bills[231].ID].Logs[0].Data = "edited-log-data"
		}},
		{"inner-storage-1", func(s *checkpointSnapshot124) {
			writes := s.checkpoint.vm[s.checkpoint.bills[1].ID].StorageWrites
			slots := writes[slices.Sorted(maps.Keys(writes))[0]]
			slots[slices.Sorted(maps.Keys(slots))[0]] = "edited-storage-word"
		}},
		{"outer-storage-1", func(s *checkpointSnapshot124) {
			writes := s.resolved.vm[s.checkpoint.bills[1].ID].StorageWrites
			delete(writes, slices.Sorted(maps.Keys(writes))[0])
		}},
		{"known-empty-125", func(s *checkpointSnapshot124) {
			s.checkpoint.vm[s.checkpoint.bills[125].ID].StorageWrites["synthetic"] = map[string]string{"word": "edit"}
		}},
		{"result-map", func(s *checkpointSnapshot124) {
			delete(s.resolved.vm, s.checkpoint.bills[231].ID)
		}},
		{"coverage-outcomes", func(s *checkpointSnapshot124) { s.resolved.cov.Outcomes["SUCCESS"]++ }},
		{"coverage-storage", func(s *checkpointSnapshot124) { s.checkpoint.cov.Storage.Words++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Load exactly once. Two independent callers already have their
			// results when the first edits its own copy.
			f := originalSnapshot124(t)
			beforeRows := cloneBillingFixture118(f).blockInfos
			beforeOverlays := copySnapshotReceipts124(f.Receipts)
			first, a, b := readCheckpointSnapshot124(f)
			second, c, d := readCheckpointSnapshot124(f)
			if a != nil || b != nil || c != nil || d != nil || !reflect.DeepEqual(first, second) {
				t.Fatal("both callers must get the same original receipt and checkpoint values")
			}
			requireSnapshotShape124(t, f, second)
			want := checkpointSnapshot124{copySnapshotView124(second.resolved), copySnapshotView124(second.checkpoint)}

			tc.apply(&first)
			if reflect.DeepEqual(first, want) {
				t.Fatal("the requested edit did not reach the first result")
			}
			again, resolvedErr, checkpointErr := readCheckpointSnapshot124(f)
			sameSecondResolved := reflect.DeepEqual(second.resolved, want.resolved)
			sameSecondCheckpoint := reflect.DeepEqual(second.checkpoint, want.checkpoint)
			sameRows := reflect.DeepEqual(f.blockInfos, beforeRows)
			sameOverlays := reflect.DeepEqual(f.Receipts, beforeOverlays)
			sameAgainResolved := resolvedErr == nil && reflect.DeepEqual(again.resolved, want.resolved)
			sameAgainCheckpoint := checkpointErr == nil && reflect.DeepEqual(again.checkpoint, want.checkpoint)
			t.Logf("unchanged second ResolvedReceipts=%t CheckpointOracles=%t archive_rows=%t overlays=%t; same-instance repeat original ResolvedReceipts=%t CheckpointOracles=%t (errors=%t/%t)",
				sameSecondResolved, sameSecondCheckpoint, sameRows, sameOverlays, sameAgainResolved, sameAgainCheckpoint, resolvedErr != nil, checkpointErr != nil)
			switch tc.name {
			case "bill-231":
				id := want.checkpoint.bills[231].ID
				const split = "checkpoint energy split: energy split does not match energy_usage_total at block 86495208 transaction 231"
				t.Logf("row 231 energy_total: before=%d edited=%d second=%d archived=%d repeat_resolved=%d; repeat_checkpoint_split_error=%t checkpoint_partial=%t",
					*want.checkpoint.bills[231].EnergyTotal, *first.checkpoint.bills[231].EnergyTotal, *second.checkpoint.bills[231].EnergyTotal,
					*f.blockInfos[231].Resource.EnergyUsageTotal, again.resolved.vm[id].EnergyUsageTotal,
					checkpointErr != nil && checkpointErr.Error() == split, checkpointErr != nil && (again.checkpoint.vm != nil || again.checkpoint.cov != nil || again.checkpoint.bills != nil))
			case "topic-231":
				id := want.checkpoint.bills[231].ID
				isOriginalTopic := func(view billingSnapshot118) bool {
					logs := view.vm[id].Logs
					return len(logs) == 1 && len(logs[0].Topics) == 3 && logs[0].Topics[0] == want.resolved.vm[id].Logs[0].Topics[0]
				}
				t.Logf("row 231 first topic matches original: edited=%t second_resolved=%t second_checkpoint=%t archived=%t repeat_resolved=%t repeat_checkpoint=%t",
					isOriginalTopic(first.resolved), isOriginalTopic(second.resolved), isOriginalTopic(second.checkpoint),
					f.blockInfos[231].Logs[0].Topics[0] == beforeRows[231].Logs[0].Topics[0], isOriginalTopic(again.resolved), isOriginalTopic(again.checkpoint))
			}
			if !sameSecondResolved || !sameSecondCheckpoint || !sameRows || !sameOverlays || !sameAgainResolved || !sameAgainCheckpoint {
				t.Error("editing the first result must not change original data, another caller, or later results")
			}
		})
	}
	t.Run("original-error-no-partial", func(t *testing.T) {
		f := originalSnapshot124(t)
		before, a, b := readCheckpointSnapshot124(f)
		if a != nil || b != nil {
			t.Fatal("original receipt and checkpoint must be readable")
		}
		want := checkpointSnapshot124{copySnapshotView124(before.resolved), copySnapshotView124(before.checkpoint)}
		bad := cloneBillingFixture118(f)
		bad.blockInfos[0].Fee = -1
		got, a, b := readCheckpointSnapshot124(bad)
		const negative = "replay: negative receipt fee at block 86495208 transaction 0"
		if a == nil || b == nil || a.Error() != negative || b.Error() != negative || !reflect.DeepEqual(got, checkpointSnapshot124{}) {
			t.Fatal("first negative-fee error must still return no partial results")
		}
		again, a, b := readCheckpointSnapshot124(f)
		if a != nil || b != nil || !reflect.DeepEqual(again, want) {
			t.Fatal("original fixture must still be usable without reloading")
		}
		t.Log("negative row 0 still rejects both views without partial results; original recovered in memory")
	})
}
