package vmoracle

import "testing"

// Each wire burn comes before execution. One owner must not get another
// owner's residual or reset its own balance between calls.
func TestMainnetContractBlockOrderedFunding(t *testing.T) {
	for _, sun := range []int64{344999, 345000, 345001, 345099, 345100, 345101, 345199, 345200, 345201} {
		units, e := transferBudget(sun, 345, 1000, 100, 150)
		if sun < 345100 {
			if e == nil {
				t.Fatalf("unfunded budget %d: %d", sun, units)
			}
		} else if e != nil || units != 1 {
			t.Fatalf("fee cap not applied to %d: %d %v", sun, units, e)
		}
	}
	for _, sun := range []int64{345199, 345200, 345201} {
		units, e := transferBudget(sun, 345, 1000, 100, 1000)
		if e != nil || units != (sun-345000)/100 {
			t.Fatalf("rounding at %d: %d %v", sun, units, e)
		}
	}
	for _, n := range []int64{64284, 64285, 64286} {
		left, e := transferRemainder(6773500, 345, 1000, 100, 64285, n)
		if n > 64285 && e == nil || n <= 64285 && (e != nil || left != (64285-n)*100) {
			t.Fatalf("spend at %d: %d %v", n, left, e)
		}
	}
}
