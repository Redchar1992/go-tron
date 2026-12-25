package replay

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const (
	priceRemainder120 = "energy_fee is not divisible by historical energy price"
	splitMismatch120  = "energy split does not match energy_usage_total"
)

func energyInt120(v int64) *int64 { return &v }

func cloneEnergyFixture120(f *ContractBlockFixture) *ContractBlockFixture {
	// The G118 copier detaches every receipt, including raw presence pointers.
	g := cloneBillingFixture118(f)
	if f.wire != nil {
		wire := *f.wire
		wire.Sources = slices.Clone(wire.Sources)
		wire.Proposals = slices.Clone(wire.Proposals)
		for i := range wire.Proposals {
			wire.Proposals[i].Parameters = slices.Clone(wire.Proposals[i].Parameters)
		}
		g.wire = &wire
	}
	return g
}

func editApprovedPrice120(t *testing.T, g *ContractBlockFixture, price int64) {
	t.Helper()
	for p := len(g.wire.Proposals) - 1; p >= 0; p-- {
		prop := &g.wire.Proposals[p]
		if prop.State != "APPROVED" || prop.Expires >= g.ParentHeader.Timestamp {
			continue
		}
		for i := range prop.Parameters {
			if prop.Parameters[i].Key == 11 {
				prop.Parameters[i].Value = price
				return
			}
		}
	}
	t.Fatal("missing original approved energy price")
}

func requireEnergySplitReject120(t *testing.T, g *ContractBlockFixture, i int, price int64, issue string) {
	t.Helper()
	vm, cov, err := g.ResolvedReceipts()
	row := g.blockInfos[i]
	r := row.Resource
	v, ok := vm[row.ID]
	if err != nil || cov == nil || len(vm) != 208 || !ok || r.EnergyUsageTotal == nil ||
		v.EnergyFee != r.EnergyFee || v.EnergyUsage != r.EnergyUsage ||
		v.OriginEnergyUsage != r.OriginEnergyUsage || v.EnergyUsageTotal != *r.EnergyUsageTotal {
		t.Fatalf("row %d did not pass the existing receipt domain and identity checks: %v", i, err)
	}
	t.Logf("ResolvedReceipts row=%d payer=%d origin=%d fee_sun=%d total=%d price=%d fee_remainder=%d vm=%d coverage=%t err=%v",
		i, r.EnergyUsage, r.OriginEnergyUsage, r.EnergyFee, *r.EnergyUsageTotal, price, r.EnergyFee%price, len(vm), cov != nil, err)
	m, c, bills, err := g.CheckpointOracles()
	t.Logf("CheckpointOracles row=%d vm=%d coverage=%t bills=%d err=%v", i, len(m), c != nil, len(bills), err)
	want := fmt.Sprintf("checkpoint energy split: %s at block %d transaction %d", issue, g.Block.Number, i)
	if m != nil || c != nil || bills != nil || err == nil || err.Error() != want {
		t.Errorf("wanted %q with no partial checkpoint result", want)
	}
}

func requireCheckpointEvidenceReject120(t *testing.T, g *ContractBlockFixture, want string) {
	t.Helper()
	vm, cov, bills, err := g.CheckpointOracles()
	if vm != nil || cov != nil || bills != nil || err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("wanted %q with no map, coverage, or bills: %v", want, err)
	}
	t.Logf("rejected before billing: %s", want)
}

func TestCheckpointEnergySplit120(t *testing.T) {
	f, err := LoadContractBlock(targetBase + ".json")
	if err != nil {
		t.Fatal(err)
	}
	if f.Block.Number != 86495208 || f.BandwidthEvidenceSHA256 == "" || f.wire == nil || len(f.blockInfos) != 556 {
		t.Fatal("expected the original pinned checkpoint, receipts and policy catalog")
	}
	p, err := f.wire.policy(f.ParentHeader)
	if err != nil || p.EnergyPrice != 100 {
		t.Fatalf("policy disagrees with the frozen independent price 100: %v", err)
	}
	s := f.blockInfos[231].Resource
	if s.EnergyUsage != 130276 || s.OriginEnergyUsage != 0 || s.EnergyFee != 900 ||
		s.EnergyUsageTotal == nil || *s.EnergyUsageTotal != 130285 ||
		s.EnergyPenaltyTotal == nil || *s.EnergyPenaltyTotal != 100635 {
		t.Fatal("changed mixed-burn vector at row 231")
	}
	price := p.EnergyPrice
	before := cloneEnergyFixture120(f)
	original := checkOrderedBills118(t, f)
	restore := func(t *testing.T) {
		t.Helper()
		if !reflect.DeepEqual(before.blockInfos, f.blockInfos) || !reflect.DeepEqual(before.wire, f.wire) {
			t.Error("a trial changed original rows or policy")
		}
		if got := checkOrderedBills118(t, f); !reflect.DeepEqual(got, original) {
			t.Error("did not recover the original ordered bills, VM results and coverage")
		}
		t.Log("original recovered: 556 ordered bills, 208 VM results and pinned storage coverage")
	}
	for _, c := range []struct {
		name  string
		edit  func(*bulkResource)
		issue string
	}{
		{"fee-remainder-231", func(r *bulkResource) { r.EnergyFee = 901 }, priceRemainder120},
		{"usage-plus-one-231", func(r *bulkResource) { r.EnergyUsage = 130277 }, splitMismatch120},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer restore(t)
			g := cloneEnergyFixture120(f)
			c.edit(g.blockInfos[231].Resource)
			requireEnergySplitReject120(t, g, 231, price, c.issue)
		})
	}
	t.Run("origin-and-pure-burn", func(t *testing.T) {
		defer restore(t)
		for _, i := range []int{1, 76} {
			r := f.blockInfos[i].Resource
			if r.EnergyUsageTotal == nil || r.EnergyUsage+r.OriginEnergyUsage+r.EnergyFee/price != *r.EnergyUsageTotal ||
				r.EnergyFee%price != 0 || (i == 1 && r.OriginEnergyUsage != 1) ||
				(i == 76 && (r.EnergyUsage != 0 || r.OriginEnergyUsage != 0 || r.EnergyFee != 6428500)) {
				t.Fatalf("original split disagrees at row %d", i)
			}
			t.Logf("accepted archived row=%d payer=%d origin=%d fee_sun=%d total=%d",
				i, r.EnergyUsage, r.OriginEnergyUsage, r.EnergyFee, *r.EnergyUsageTotal)
		}
		g := cloneEnergyFixture120(f)
		g.blockInfos[231].Resource.OriginEnergyUsage = 1
		requireEnergySplitReject120(t, g, 231, price, splitMismatch120)
		g = cloneEnergyFixture120(f)
		g.blockInfos[76].Resource.EnergyFee -= price
		requireEnergySplitReject120(t, g, 76, price, splitMismatch120)
	})
	t.Run("first-of-two-rows", func(t *testing.T) {
		defer restore(t)
		g := cloneEnergyFixture120(f)
		g.blockInfos[231].Resource.EnergyUsage++
		g.blockInfos[76].Resource.EnergyFee++
		requireEnergySplitReject120(t, g, 76, price, priceRemainder120)
	})
	t.Run("different-approved-price", func(t *testing.T) {
		defer restore(t)
		g := cloneEnergyFixture120(f)
		editApprovedPrice120(t, g, 50)
		changed, err := g.wire.policy(g.ParentHeader)
		if err != nil || changed.EnergyPrice != 50 {
			t.Fatalf("test price did not resolve through the unchanged proposal rules: %v", err)
		}
		// The receipt amounts did not move; only historical price changed.
		requireEnergySplitReject120(t, g, 76, changed.EnergyPrice, splitMismatch120)
	})
	for _, c := range []struct {
		name string
		edit func(*ContractBlockFixture)
		want string
	}{
		{"promised-companion-missing", func(g *ContractBlockFixture) { g.wire = nil }, "missing companion"},
		{"promised-foreign-parent", func(g *ContractBlockFixture) { g.wire.Parent = g.Block.BlockID }, "foreign or incomplete native evidence"},
		{"promised-foreign-source", func(g *ContractBlockFixture) { g.wire.Sources[0] = g.wire.Sources[1] }, "foreign or incomplete native evidence"},
		{"promised-foreign-trace-height", func(g *ContractBlockFixture) { g.wire.Trace.Block.Number-- }, "foreign or incomplete native evidence"},
		{"promised-foreign-trace-time", func(g *ContractBlockFixture) { g.wire.Trace.Timestamp++ }, "foreign or incomplete native evidence"},
		{"invalid-approved-price", func(g *ContractBlockFixture) { editApprovedPrice120(t, g, 0) }, "unsupported zero-price allocation ambiguity"},
		{"receipt-error-before-policy", func(g *ContractBlockFixture) { g.wire = nil; g.blockInfos[0].Fee = -1 }, "negative receipt fee at block 86495208 transaction 0"},
		{"storage-error-before-policy", func(g *ContractBlockFixture) { g.wire = nil; g.CheckpointStorageSHA256 = strings.Repeat("0", 64) }, "checkpoint storage commitment mismatch"},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer restore(t)
			g := cloneEnergyFixture120(f)
			c.edit(g)
			requireCheckpointEvidenceReject120(t, g, c.want)
		})
	}
	t.Run("legacy-no-policy", func(t *testing.T) {
		defer restore(t)
		g := cloneEnergyFixture120(f)
		g.BandwidthEvidenceSHA256, g.wire = "", nil
		g.blockInfos[231].Resource.EnergyFee = 901
		observed := checkOrderedBills118(t, g)
		if observed.vm[g.blockInfos[231].ID].EnergyFee != 901 {
			t.Fatal("no-policy fixture should keep its receipt values without a historical split assertion")
		}
		t.Log("no-policy fixture retains its independent 556-row/208-VM oracle")
	})
	t.Run("absent-versus-explicit-zero", func(t *testing.T) {
		defer restore(t)
		g := cloneEnergyFixture120(f)
		r := g.blockInfos[105].Resource
		if r.EnergyUsageTotal != nil || r.EnergyPenaltyTotal != nil {
			t.Fatal("row 105 no longer has an unknown total/penalty")
		}
		r.EnergyFee = 1
		if checkOrderedBills118(t, g).bills[105].EnergyTotal != nil {
			t.Fatal("unmeasured total must not become a known value")
		}
		t.Log("row 105 missing total stays unknown; no split condition")
		r.EnergyFee = 0
		r.EnergyUsageTotal = energyInt120(0)
		r.EnergyPenaltyTotal = energyInt120(0)
		if p := checkOrderedBills118(t, g).bills[105].EnergyTotal; p == nil || *p != 0 {
			t.Fatal("explicit all-zero split did not stay a measurement")
		}
		t.Log("row 105 explicit zero total and zero split accepted")
		r.EnergyUsage = 1
		requireEnergySplitReject120(t, g, 105, price, splitMismatch120)
	})
	t.Run("extreme-and-wrapped-sum", func(t *testing.T) {
		defer restore(t)
		g := cloneEnergyFixture120(f)
		r := g.blockInfos[231].Resource
		r.EnergyUsage, r.OriginEnergyUsage, r.EnergyFee = math.MaxInt64, 0, 0
		r.EnergyUsageTotal = energyInt120(math.MaxInt64)
		if got := checkOrderedBills118(t, g).bills[231].EnergyTotal; got == nil || *got != math.MaxInt64 {
			t.Fatal("valid largest-int64 split was not preserved")
		}
		t.Log("row 231 matched total=MaxInt64 accepted")
		// A naive int64 sum would wrap MaxInt64+MaxInt64+3 to 1.
		r.OriginEnergyUsage, r.EnergyFee = math.MaxInt64, 3*price
		r.EnergyUsageTotal, r.EnergyPenaltyTotal = energyInt120(1), energyInt120(0)
		requireEnergySplitReject120(t, g, 231, price, splitMismatch120)
	})
}
