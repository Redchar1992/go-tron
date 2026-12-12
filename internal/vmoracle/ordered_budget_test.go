package vmoracle

import (
	"math"
	"testing"
)

// Each wire burn comes before execution. One owner must not get another
// owner's residual or reset its own balance between calls.
func TestMainnetContractBlockOrderedFunding(t *testing.T) {
	for _, sun := range []int64{344999, 345000, 345001, 345099, 345100, 345101, 345199, 345200, 345201} {
		_, units, e := (transferFunding{size: 345, wirePrice: 1000, energyPrice: 100, cap: 150}).beforeVM(sun)
		if sun < 345100 {
			if e == nil {
				t.Fatalf("unfunded budget %d: %d", sun, units)
			}
		} else if e != nil || units != 1 {
			t.Fatalf("fee cap not applied to %d: %d %v", sun, units, e)
		}
	}
	for _, sun := range []int64{345199, 345200, 345201} {
		_, units, e := (transferFunding{size: 345, wirePrice: 1000, energyPrice: 100, cap: 1000}).beforeVM(sun)
		if e != nil || units != (sun-345000)/100 {
			t.Fatalf("rounding at %d: %d %v", sun, units, e)
		}
	}
	for _, n := range []int64{64284, 64285, 64286} {
		left, e := transferRemainder(6773500-345000, 100, 64285, n)
		if n > 64285 && e == nil || n <= 64285 && (e != nil || left != (64285-n)*100) {
			t.Fatalf("spend at %d: %d %v", n, left, e)
		}
	}
}

func TestMainnetContractBlockDualFunding(t *testing.T) {
	// 412 billable bytes plus the 1 TRX fee. One SUN below
	// 1,412,100 must not buy a whole unit of Energy.
	plan := transferFunding{size: 412, wirePrice: 1000, energyPrice: 100, cap: 201, multiSignFee: 1_000_000}
	for _, delta := range []int64{-1, 0, 1, 99, 100, 101, 199, 200, 201, 299, 300, 301} {
		balance, n, err := plan.beforeVM(1_412_000 + delta)
		if delta < 100 {
			if err == nil || n != 0 {
				t.Fatalf("admitted unfunded delta %d", delta)
			}
			continue
		}
		if err != nil || balance != delta || n != min(delta/100, 2) {
			t.Fatalf("delta %d: balance %d, units %d: %v", delta, balance, n, err)
		}
		left, err := transferRemainder(balance, 100, n, n)
		if err != nil || left != delta-100*n {
			t.Fatalf("lost residual for delta %d", delta)
		}
		if _, err = transferRemainder(balance, 100, n, n+1); err == nil {
			t.Fatal("exceeded budget")
		}
	}
	plan.multiSignFee = -1
	if _, _, err := plan.beforeVM(math.MaxInt64); err == nil {
		t.Fatal("negative levy credited")
	}
	plan.multiSignFee = math.MaxInt64
	if _, _, err := plan.beforeVM(math.MaxInt64); err == nil {
		t.Fatal("levy plus wire overflow")
	}
	plan.size, plan.multiSignFee = math.MaxInt64, 0
	if _, _, err := plan.beforeVM(math.MaxInt64); err == nil {
		t.Fatal("wire overflow")
	}
	if _, err := transferRemainder(math.MaxInt64, 100, math.MaxInt64, math.MaxInt64); err == nil {
		t.Fatal("energy overflow")
	}
}
