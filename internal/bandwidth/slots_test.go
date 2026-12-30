package bandwidth

import (
	"errors"
	"strings"
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
)

func TestPublicBandwidthIsReadOnlyForAnEligiblePayer(t *testing.T) {
	p := DefaultParams()
	p.TotalNetLimit, p.TotalNetWeight, p.FreeNetLimit = 100, 1, 100
	a := &core.Account{Frozen: []*core.Account_Frozen{{FrozenBalance: 1_000_000}}}
	unknown := errors.New("checkpoint point not captured")
	read := func() (PublicPool, error) { return PublicPool{}, unknown }
	if _, err := Plan(100, a, 0, p, read); err != nil {
		t.Fatal("stake must not require public inputs", err)
	}
	if c, err := Plan(101, a, 0, p, read); err != nil || c.NetFee != 1010 {
		t.Fatalf("payer already short: %+v %v", c, err)
	}
	a.Frozen = nil
	if _, err := Plan(100, a, 0, p, nil); err == nil {
		t.Fatal("accepted eligible free candidate without a public store")
	}
	if _, err := Plan(100, a, 0, p, read); !errors.Is(err, unknown) {
		t.Fatalf("eligible free candidate silently treated unknown global pool as zero: %v", err)
	}
}

func TestBandwidthUsesConfiguredClockAndRejectsMillisecondCounters(t *testing.T) {
	const epoch int64 = 1_600_000_000_000
	p := DefaultParams()
	p.GenesisTimestamp = epoch
	p.Window = resource.WindowPolicy{Stake2: true, Scaled: true}
	p.TotalNetLimit, p.TotalNetWeight, p.FreeNetLimit = 100, 1, 0
	a := &core.Account{Frozen: []*core.Account_Frozen{{FrozenBalance: 1_000_000}}, NetUsage: 100, LatestConsumeTime: 10, NetWindowSize: 10}
	for _, c := range []struct{ ms, fee int64 }{{epoch + 15*3000 - 1, 500}, {epoch + 15*3000, 0}, {epoch + 15*3000 + 1, 0}} {
		got := testPlan(t, 50, a, c.ms, p)
		if got.NetFee != c.fee {
			t.Fatalf("timestamp %d: %+v want fee %d", c.ms, got, c.fee)
		}
	}
	a.LatestConsumeTime = epoch + 10*3000
	if _, err := ActivationCharge(50, 1, 100_000, a, epoch+15*3000, p); err == nil || !strings.Contains(err.Error(), "millisecond-format") {
		t.Fatalf("silently accepted incompatible stored usage: %v", err)
	}
}

func TestFractionalBandwidthWeightFork(t *testing.T) {
	p := Params{TotalNetLimit: 2, TotalNetWeight: 1}
	for _, v := range []struct{ sun, legacy, stake2 int64 }{{999_999, 0, 1}, {1_000_000, 2, 2}, {1_000_001, 2, 2}} {
		a := &core.Account{AcquiredDelegatedFrozenV2BalanceForBandwidth: v.sun}
		p.Window.Stake2 = false
		if got, err := StakedLimit(a, p); err != nil || got != v.legacy {
			t.Fatalf("legacy %d sun: %d", v.sun, got)
		}
		p.Window.Stake2 = true
		if got, err := StakedLimit(a, p); err != nil || got != v.stake2 {
			t.Fatalf("Stake2 %d sun: %d", v.sun, got)
		}
	}
}

func TestHardenBandwidthLanes(t *testing.T) {
	a := &core.Account{AcquiredDelegatedFrozenV2BalanceForBandwidth: 7_000_000}
	p := Params{TotalNetLimit: 61, TotalNetWeight: 7}
	p.Window.Stake2 = true
	for _, harden := range []bool{false, true} {
		p.Window.Harden = harden
		charge, err := Plan(61, a, 0, p, nil)
		if err != nil || charge.fromStake != harden {
			t.Fatalf("harden=%t: %+v, %v", harden, charge, err)
		}
	}
	a.FreeNetUsage = 10_000_000_000_000
	p.FreeNetLimit = a.FreeNetUsage + 100
	charge, err := Plan(100, a, 0, p, func() (PublicPool, error) {
		return PublicPool{Limit: p.FreeNetLimit, Usage: a.FreeNetUsage}, nil
	})
	if err != nil || charge.PublicAfter == nil || charge.PublicAfter.Usage != p.FreeNetLimit {
		t.Fatalf("public usage: %+v, %v", charge, err)
	}
	if err := ApplyWithParams(a, charge, 0, p); err != nil || a.FreeNetUsage != p.FreeNetLimit {
		t.Fatalf("free usage %d, %v", a.FreeNetUsage, err)
	}
}
