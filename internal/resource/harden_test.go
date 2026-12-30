package resource

import (
	"math"
	"math/big"
	"testing"
)

func TestHardenUsageAndWindows(t *testing.T) {
	h := WindowPolicy{Stake2: true, Scaled: true, Harden: true}
	// ResourceProcessorHardenTest: an overflowing intermediate is fine,
	// an overflowing fixed-point average fails even if already expired.
	got, err := h.IncreaseUsage(10_000_000_000_000, 1, 0, 5, DefaultWindowSlots)
	if err != nil || got != 9_998_263_888_889 {
		t.Fatalf("wide fixed-point usage = %d, %v", got, err)
	}
	if _, err = h.IncreaseUsage(math.MaxInt64/10, 0, 1, 30_000, DefaultWindowSlots); err == nil {
		t.Fatal("accepted overflowing average")
	}
	if _, err = h.IncreaseUsage(0, math.MaxInt64/10, 1, 1, DefaultWindowSlots); err == nil {
		t.Fatal("accepted overflowing increment")
	}
	n := big.NewInt(math.MaxInt64)
	n.Lsh(n, 1).Add(n, big.NewInt(1))
	if _, err := exactQuotient(n, big.NewInt(2), true); err == nil {
		t.Fatal("ceil overflowed after a representable quotient")
	}
	// Neither usage is even close to overflowing, but area exceeds MaxInt64.
	w := UsageWindow{Usage: 400_000_000_000, RawSize: 27_777_777, Optimized: true}
	after, err := h.Consume(w, 985_632, 0)
	if err != nil || after.Usage != 400_000_985_632 || after.RawSize != 27_777_780 {
		t.Fatalf("wide increase = %+v, %v", after, err)
	}
	legacy := h
	legacy.Harden = false
	old, err := legacy.Consume(w, 985_632, 0)
	if err != nil || old.RawSize >= 0 {
		t.Fatalf("pre-fork long product no longer wraps: %+v, %v", old, err)
	}
	o := UsageWindow{Usage: 350_000_000_000, RawSize: 27_345_678, Optimized: true}
	r := UsageWindow{RawSize: 19_876_543, Optimized: true}
	after, err = h.Recall(o, 147_936_629_334, r, 0)
	if err != nil || after.Usage != 497_936_629_334 || after.RawSize != 25_126_604 {
		t.Fatalf("wide recall = %+v, %v", after, err)
	}
	h.Scaled = false
	after, err = h.Recall(UsageWindow{Usage: 400_000_000_000_000, RawSize: 28_000}, 1, UsageWindow{RawSize: 10}, 0)
	if err != nil || after.RawSize != 27_999 {
		t.Fatalf("unscaled recall must truncate: %+v, %v", after, err)
	}
}

func TestHardenQuotaRatios(t *testing.T) {
	for _, c := range []struct {
		sun, limit, weight, v1, v2 int64
	}{
		{500_000, 50_000_000_000, 100_000, 0, 250_000},
		{7_000_000, 61, 7, 61, 61}, // the double path returns 60
		{math.MaxInt64, math.MaxInt64, math.MaxInt64, 9_223_372_036_854, 9_223_372_036_854},
		{1_500_000, 10, 3, 3, 5},
		{1_500_000, 10, 0, 0, 0},
	} {
		for _, scaled := range []bool{false, true} {
			p := WindowPolicy{Stake2: scaled, Harden: true}
			got, err := p.GlobalLimit(c.sun, c.limit, c.weight)
			want := c.v1
			if scaled {
				want = c.v2
			}
			if err != nil || got != want {
				t.Fatalf("global limit %+v, Stake2=%v: got %d, %v", c, scaled, got, err)
			}
		}
	}
	h := WindowPolicy{Stake2: true, Harden: true}
	if _, err := h.GlobalLimit(2_000_000, math.MaxInt64, 1); err == nil {
		t.Fatal("accepted out-of-range global quota")
	}
	if got, err := h.UsageBalance(1_500_000, math.MaxInt64, math.MaxInt64); err != nil || got != 1_500_000_000_000 {
		t.Fatalf("TVM usage balance = %d, %v", got, err)
	}
	if _, err := h.UsageBalance(1, 1, 0); err == nil {
		t.Fatal("TVM exact balance ignored a zero divisor")
	}
	left, global, err := h.VMStake(StakedEnergyInput{FrozenBalanceForEnergy: 7_500_000, TotalEnergyCurrentLimit: 61, TotalEnergyWeight: 7})
	if err != nil || global != 61 || left != 61 {
		t.Fatalf("VM must use whole TRX: %d, %d, %v", left, global, err)
	}
	if _, _, err := h.VMStake(StakedEnergyInput{FrozenBalanceForEnergy: 1_000_000}); err == nil {
		t.Fatal("hardened VM quota ignored a zero divisor")
	}
	if _, global, err := h.VMStake(StakedEnergyInput{FrozenBalanceForEnergy: 999_999}); err != nil || global != 0 {
		t.Fatalf("VM should skip division below one TRX: %d, %v", global, err)
	}
}

func TestResetEnergyArea(t *testing.T) {
	p := WindowPolicy{Stake2: true, Scaled: true, Harden: true}
	// A second merge inside the VM changed only the fractional part.
	r := EnergyReservation{
		Before: UsageWindow{Usage: 1000, RawSize: 5_000_333, Optimized: true},
		Merged: UsageWindow{Usage: 2000, RawSize: 16_900_167, Optimized: true},
	}
	current := UsageWindow{Usage: 3000, RawSize: 16_900_777, Optimized: true}
	old, err := p.ResetEnergy(r, current, false, 1)
	if err != nil || old.RawSize != 5_000_333 || old.Usage != 4380 {
		t.Fatalf("legacy reset = %+v, %v", old, err)
	}
	got, err := p.ResetEnergy(r, current, true, 2000)
	if err != nil || got.RawSize != 16_900_777 || got.Usage != 1295 {
		t.Fatalf("optimized reset = %+v, %v", got, err)
	}
	if _, err := p.ResetEnergy(r, current, true, 1294); err == nil {
		t.Fatal("allowed energy usage above network limit")
	}
	// A second merge can add usage without changing the stored duration.
	current.RawSize = r.Merged.RawSize
	got, err = p.ResetEnergy(r, current, true, 2000)
	if err != nil || got.RawSize != current.RawSize || got.Usage != 1295 {
		t.Fatalf("same-window merge = %+v, %v", got, err)
	}
	// The initial and merged areas both overflow long. Dropping the
	// reservation must still restore the exact pre-charge window.
	w := UsageWindow{Usage: 400_000_000_000, LastSlot: 1, RawSize: 27_777_777, Optimized: true}
	wide, err := p.Reserve(w, 985_632, 1)
	if err != nil {
		t.Fatal(err)
	}
	got, err = p.ResetEnergy(wide, wide.Merged, true, w.Usage)
	if err != nil || got != w {
		t.Fatalf("wide reset = %+v, %v", got, err)
	}
}
