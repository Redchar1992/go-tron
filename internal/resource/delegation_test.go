package resource

import "testing"

func TestRecallNativeBoundaries(t *testing.T) {
	// For half the receiver's principal the proportional share competes with a
	// 10-unit cap. Below, at, and above the cap must not transfer extra usage.
	for _, tc := range []struct{ usage, want int64 }{{18, 9}, {20, 10}, {22, 10}} {
		if got := RecalledUsage(1_000_000, 2_000_000, tc.usage, 10, 1); got != tc.want {
			t.Fatalf("usage %d -> %d want %d", tc.usage, got, tc.want)
		}
	}
	if RecalledUsage(1_500_000, 4_000_000, 8, 11, 3) != 3 || RecalledUsage(1_000_000, 2_000_000, 30, 1, 0) != 15 || RecalledUsage(1_000_000, 2_000_000, 30, 0, 0) != 0 {
		t.Fatal("fraction or JVM division by zero")
	}
	if DelegationUsedPrincipal(2, 3, 4) != 1_500_000 || DelegationUsedPrincipal(0, 3, 0) != 0 {
		t.Fatal("wrong stake units")
	}
	for _, scaled := range []bool{false, true} {
		o := UsageWindow{Usage: 10, LastSlot: 50, RawSize: 100}
		r := UsageWindow{Usage: 30, LastSlot: 50, RawSize: 40}
		if scaled {
			o.RawSize, o.Optimized = 100000, true
			r.RawSize, r.Optimized = 40001, true
		}
		p := WindowPolicy{Stake2: true, Scaled: scaled}
		if got, err := p.Recall(o, 0, r, 51); err != nil || got != o {
			t.Fatal("zero recall rewrote owner")
		}
		got, err := p.Recall(o, 30, r, 50)
		if err != nil {
			t.Fatal(err)
		}
		sz := int64(55)
		if scaled {
			sz = 55001
		}
		if got.Usage != 40 || got.LastSlot != 50 || got.RawSize != sz || got.Optimized != scaled {
			t.Fatalf("weighted recall: %+v", got)
		}
	}
}
