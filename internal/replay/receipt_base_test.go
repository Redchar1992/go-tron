package replay

import "testing"

func TestReceiptBaseEnergy(t *testing.T) {
	for _, tc := range []struct {
		penalty, want int64
		valid         bool
	}{
		{-1, 0, false}, {0, 10, true}, {1, 9, true}, {9, 1, true}, {10, 0, true}, {11, 0, false},
	} {
		r := Receipt{EnergyUsageTotal: 10, EnergyPenaltyTotal: &tc.penalty}
		got, err := r.BaseEnergy()
		if (err == nil) != tc.valid || got != tc.want {
			t.Fatalf("penalty=%d: base=%d err=%v", tc.penalty, got, err)
		}
	}
	if _, err := (Receipt{EnergyUsageTotal: 10}).BaseEnergy(); err == nil {
		t.Fatal("treated uncaptured penalty as zero")
	}
}
