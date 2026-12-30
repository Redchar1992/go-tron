package bandwidth

import (
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func testPlan(t *testing.T, size int, a *core.Account, ms int64, p Params) Charge {
	t.Helper()
	c, err := Plan(size, a, ms, p, func() (PublicPool, error) { return PublicPool{Limit: DefaultPublicNetLimit}, nil })
	if err != nil {
		t.Fatal(err)
	}
	return c
}
func TestPlanBurnsWholeWhenFreePoolIsShort(t *testing.T) {
	p := DefaultParams()
	a := &core.Account{Address: []byte{0x41, 1}}
	c := testPlan(t, 6_000, a, 1_000, p)
	if c.FreeNetUsed != 0 || c.NetUsed != 0 || c.NetFee != 60_000 {
		t.Fatalf("charge = %+v, want free=0 net=0 fee=60000", c)
	}
	ApplyWithParams(a, c, 1_000, p)
	if a.GetFreeNetUsage() != 0 || a.GetNetUsage() != 0 || a.GetLatestConsumeFreeTime() != 0 {
		t.Fatalf("account usage = free %d/net %d/time %d", a.GetFreeNetUsage(), a.GetNetUsage(), a.GetLatestConsumeFreeTime())
	}
}

func TestPlanDoesNotPoolStakeWithFree(t *testing.T) {
	p := DefaultParams()
	p.TotalNetLimit = 100
	p.TotalNetWeight = 1
	a := &core.Account{
		Address: []byte{0x41, 1},
		Frozen:  []*core.Account_Frozen{{FrozenBalance: 1_000_000}},
	}
	c := testPlan(t, 5_100, a, 10, p)
	if c.FreeNetUsed != 0 || c.NetUsed != 0 || c.NetFee != 51_000 {
		t.Fatalf("charge = %+v, want full 51000 SUN burn", c)
	}
}

func TestPlanRecoversUsageLinearly(t *testing.T) {
	p := DefaultParams()
	p.FreeNetLimit = 100
	a := &core.Account{FreeNetUsage: 80, LatestConsumeFreeTime: 0}
	const halfDayMS = 43_200_000
	c := testPlan(t, 30, a, halfDayMS, p)
	// 80 points decay to 40; 30 are covered and 30 remain.
	if c.FreeNetUsed != 30 || c.NetFee != 0 || c.FreeRemaining != 30 {
		t.Fatalf("charge = %+v, want recovered free window", c)
	}
	ApplyWithParams(a, c, halfDayMS, p)
	if a.GetFreeNetUsage() != 70 || a.GetLatestConsumeFreeTime() != 14_400 {
		t.Fatalf("post-apply usage = %d/time %d, want 70/14400", a.GetFreeNetUsage(), a.GetLatestConsumeFreeTime())
	}
}

func TestPlanCreateAccountRequiresStakedBandwidth(t *testing.T) {
	p := DefaultParams()
	p.TotalNetLimit = 100
	p.TotalNetWeight = 1
	a := &core.Account{Frozen: []*core.Account_Frozen{{FrozenBalance: 1_000_000}}}
	if c, err := ActivationCharge(100, 1, 100000, a, 1, p); err != nil || c.NetUsed != 100 || c.NetFee != 0 {
		t.Fatalf("covered activation: %+v %v", c, err)
	}
	if c, err := ActivationCharge(101, 1, 100000, a, 1, p); err != nil || c.NetUsed != 0 || c.NetFee != 100000 {
		t.Fatalf("uncovered activation: %+v %v", c, err)
	}
}

func TestStakedLimitAvoidsInt64ProductOverflow(t *testing.T) {
	p := Params{TotalNetLimit: 43_200_000_000, TotalNetWeight: 1}
	a := &core.Account{Frozen: []*core.Account_Frozen{{FrozenBalance: 9_000_000_000_000_000_000}}}
	if got, err := StakedLimit(a, p); err != nil || got <= 0 {
		t.Fatalf("staked limit = %d, want positive saturated limit", got)
	}
}
