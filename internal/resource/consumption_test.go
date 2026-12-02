package resource

import (
	"math"
	"testing"
)

// Cases from ResourceProcessor.increase/increaseV2 and AccountCapsule.getWindowSize[V2].
// All times below are slots; old and new usage use DIFFERENT averaging windows.
func TestStoredResourceWindowTransitions(t *testing.T) {
	const now int64 = 596_719_316
	for _, c := range []struct {
		name                             string
		policy                           WindowPolicy
		raw                              int64
		optimized                        bool
		age, old, add, wantUsed, wantRaw int64
		wantOpt                          bool
	}{
		{"legacy ignores raw window", WindowPolicy{}, 10, false, 14_400, 100, 50, 100, 10, false},
		{"unscaled merge truncates", WindowPolicy{Stake2: true}, 10, false, 5, 100, 50, 100, 14_402, false},
		{"upgrade scales existing whole window", WindowPolicy{Stake2: true, Scaled: true}, 10, false, 5, 100, 50, 100, 14_402_500, true},
		{"optimized retains raw millislots", WindowPolicy{Stake2: true, Scaled: true}, 10_777, true, 5, 100, 50, 100, 14_402_889, true},
		{"zero add still recovers energy stake", WindowPolicy{Stake2: true, Scaled: true}, 10_777, true, 5, 100, 0, 50, 5_777, true},
		{"one before expiry", WindowPolicy{Stake2: true, Scaled: true}, 100, false, 99, 100, 0, 1, 1000, true},
		{"exact expiry", WindowPolicy{Stake2: true, Scaled: true}, 100, false, 100, 100, 0, 0, 28_800_000, true},
		{"past expiry", WindowPolicy{Stake2: true, Scaled: true}, 100, false, 101, 100, 0, 0, 28_800_000, true},
		{"capped to one day", WindowPolicy{Stake2: true, Scaled: true}, 30_000_000, true, 0, 100, 100, 200, 28_800_000, true},
		{"subprecision raw window uses day for usage only", WindowPolicy{Stake2: true, Scaled: true}, 999, true, 0, 100, 0, 100, 999, true},
		{"at precision", WindowPolicy{Stake2: true, Scaled: true}, 1000, true, 1, 100, 0, 0, 28_800_000, true},
		{"above precision", WindowPolicy{Stake2: true, Scaled: true}, 1001, true, 1, 100, 0, 0, 28_800_000, true},
		{"empty fresh scaled window", WindowPolicy{Stake2: true, Scaled: true}, 0, false, 0, 0, 5, 5, 28_800_000, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := UsageWindow{Usage: c.old, LastSlot: now - c.age, RawSize: c.raw, Optimized: c.optimized}
			got := in.Consume(c.add, now, c.policy)
			want := UsageWindow{Usage: c.wantUsed, LastSlot: now, RawSize: c.wantRaw, Optimized: c.wantOpt}
			if got != want {
				t.Fatalf("%+v + %d @ %d: got %+v want %+v", in, c.add, now, got, want)
			}
		})
	}
}

func TestJavaRoundAtRepresentableHalf(t *testing.T) {
	for _, c := range []struct {
		x    float64
		want int64
	}{
		{math.Nextafter(0.5, 0), 0}, {0.5, 1}, {math.Nextafter(0.5, 1), 1},
		{(1 << 52) + 1, (1 << 52) + 1},
	} {
		if got := roundHalfUp(c.x); got != c.want {
			t.Fatalf("round(%g)=%d want %d", c.x, got, c.want)
		}
	}
}
