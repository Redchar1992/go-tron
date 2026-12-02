package resource

import (
	"math"
	"testing"
)

func TestVMAdmissionBudget(t *testing.T) {
	const fork = 4_727_890
	for _, c := range []struct {
		block int64
		fixed bool
	}{{fork - 1, false}, {fork, false}, {fork + 1, true}} {
		if FixedEnergyRatio(c.block) != c.fixed {
			t.Fatal(c)
		}
	}
	base := EnergyBudget{Fixed: true, Balance: 10_000, FeeLimit: 10_000, Price: 100, Percent: 30, OriginLeft: 1000, RawOriginLimit: 1000}
	// At 100 caller energy and 30% caller share, origin allowance=floor(7000/30)=233.
	for _, c := range []struct {
		name string
		edit func(*EnergyBudget)
		want int64
	}{
		{"ratio floor", func(*EnergyBudget) {}, 333},
		{"origin stake below ratio", func(b *EnergyBudget) { b.OriginLeft = 232 }, 332},
		{"origin stake at ratio", func(b *EnergyBudget) { b.OriginLeft = 233 }, 333},
		{"origin stake above ratio", func(b *EnergyBudget) { b.OriginLeft = 234 }, 333},
		{"cap below ratio", func(b *EnergyBudget) { b.RawOriginLimit = 232 }, 332},
		{"cap at ratio", func(b *EnergyBudget) { b.RawOriginLimit = 233 }, 333},
		{"cap above ratio", func(b *EnergyBudget) { b.RawOriginLimit = 234 }, 333},
		{"no caller resources nonzero percent", func(b *EnergyBudget) { b.Balance = 0 }, 0},
		{"zero percent with no fee", func(b *EnergyBudget) { b.FeeLimit = 0; b.Percent = 0 }, 1000},
		{"one percent", func(b *EnergyBudget) { b.Percent = 1 }, 1100},
		{"ninety-nine percent", func(b *EnergyBudget) { b.Percent = 99 }, 101},
		{"one hundred percent", func(b *EnergyBudget) { b.Percent = 100 }, 100},
		{"self invocation", func(b *EnergyBudget) { b.SamePayer = true; b.Percent = 0 }, 100},
		{"protobuf zero limit", func(b *EnergyBudget) { b.RawOriginLimit = 0; b.Percent = 0; b.OriginLeft = 10_000_001 }, 10_000_100},
		{"value cannot purchase energy", func(b *EnergyBudget) { b.CallValue = 9_901 }, 0},
		// Prior to the parent-height fork the 10 SUN of proportional remaining
		// collateral exactly spans feeLimit (frozen=100, total quota=50, left=5).
		{"float collateral one below", func(b *EnergyBudget) {
			*b = EnergyBudget{SamePayer: true, CallerFrozenSun: 100, CallerGlobal: 50, CallerLeft: 5, FeeLimit: 9, Price: 1, Balance: 100}
		}, 4},
		{"float collateral exact", func(b *EnergyBudget) {
			*b = EnergyBudget{SamePayer: true, CallerFrozenSun: 100, CallerGlobal: 50, CallerLeft: 5, FeeLimit: 10, Price: 1, Balance: 100}
		}, 5},
		{"float collateral one above", func(b *EnergyBudget) {
			*b = EnergyBudget{SamePayer: true, CallerFrozenSun: 100, CallerGlobal: 50, CallerLeft: 5, FeeLimit: 11, Price: 1, Balance: 100}
		}, 6},
		{"float ignores origin cap", func(b *EnergyBudget) { b.Fixed = false; b.RawOriginLimit = 1 }, 333},
		{"float zero percent available", func(b *EnergyBudget) { b.Fixed = false; b.Percent = 0; b.RawOriginLimit = 1; b.Balance = 0 }, 1000},
		{"wide multiply with in-range result", func(b *EnergyBudget) {
			b.Percent = 50
			b.OriginLeft = 10
			b.Price = 1
			b.FeeLimit = math.MaxInt64 / 4
			b.Balance = b.FeeLimit
		}, math.MaxInt64/4 + 10},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := base
			c.edit(&b)
			v, e := b.Limit()
			if e != nil || v != c.want {
				t.Fatalf("got %d/%v want %d", v, e, c.want)
			}
		})
	}
	for _, tc := range []func(*EnergyBudget){
		func(b *EnergyBudget) { b.RawOriginLimit = -1 },
		func(b *EnergyBudget) { b.CallValue = -1 },
		func(b *EnergyBudget) { b.CallerLeft = math.MaxInt64; b.Balance = 100 },
		func(b *EnergyBudget) {
			b.Percent = 1
			b.Price = 1
			b.FeeLimit = math.MaxInt64
			b.Balance = math.MaxInt64
		},
		func(b *EnergyBudget) {
			b.Percent = 0
			b.Price = 1
			b.FeeLimit = math.MaxInt64
			b.Balance = math.MaxInt64
		},
	} {
		b := base
		tc(&b)
		if _, e := b.Limit(); e == nil {
			t.Fatalf("accepted invalid/overflowing budget: %+v", b)
		}
	}
}
