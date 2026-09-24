package bandwidth

import (
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestPlanConsumesFreeThenBurns(t *testing.T) {
	p := DefaultParams()
	a := &core.Account{Address: []byte{0x41, 1}}
	c := Plan(6_000, a, 1_000, p)
	if c.FreeNetUsed != 5_000 || c.NetUsed != 0 || c.NetFee != 10_000 {
		t.Fatalf("charge = %+v, want free=5000 net=0 fee=10000", c)
	}
	ApplyWithParams(a, c, 1_000, p)
	if a.GetFreeNetUsage() != 5_000 || a.GetNetUsage() != 0 || a.GetLatestConsumeFreeTime() != 1_000 {
		t.Fatalf("account usage = free %d/net %d/time %d", a.GetFreeNetUsage(), a.GetNetUsage(), a.GetLatestConsumeFreeTime())
	}
}

func TestPlanUsesStakedBandwidthAfterFreeWindow(t *testing.T) {
	p := DefaultParams()
	p.TotalNetLimit = 100
	p.TotalNetWeight = 1
	a := &core.Account{
		Address: []byte{0x41, 1},
		Frozen:  []*core.Account_Frozen{{FrozenBalance: 1_000_000}},
	}
	c := Plan(5_100, a, 10, p)
	if c.FreeNetUsed != 5_000 || c.NetUsed != 100 || c.NetFee != 0 {
		t.Fatalf("charge = %+v, want free=5000 net=100 fee=0", c)
	}
}

func TestPlanRecoversUsageLinearly(t *testing.T) {
	p := DefaultParams()
	p.FreeNetLimit = 100
	p.WindowSize = 100
	a := &core.Account{FreeNetUsage: 80, LatestConsumeFreeTime: 0}
	c := Plan(30, a, 50, p)
	// 80 points decay to 40; 30 are covered and 10 remain.
	if c.FreeNetUsed != 30 || c.NetFee != 0 || c.FreeRemaining != 30 {
		t.Fatalf("charge = %+v, want recovered free window", c)
	}
	ApplyWithParams(a, c, 50, p)
	if a.GetFreeNetUsage() != 70 || a.GetLatestConsumeFreeTime() != 50 {
		t.Fatalf("post-apply usage = %d/time %d, want 70/50", a.GetFreeNetUsage(), a.GetLatestConsumeFreeTime())
	}
}

func TestPlanCreateAccountRequiresStakedBandwidth(t *testing.T) {
	p := DefaultParams()
	p.TotalNetLimit = 100
	p.TotalNetWeight = 1
	a := &core.Account{Frozen: []*core.Account_Frozen{{FrozenBalance: 1_000_000}}}
	if c, covered := PlanCreateAccount(100, a, 1, p); !covered || c.NetUsed != 100 || c.NetFee != 0 {
		t.Fatalf("covered creation charge = %+v/covered=%v", c, covered)
	}
	if c, covered := PlanCreateAccount(101, a, 1, p); covered || c.NetUsed != 0 || c.NetFee != 0 {
		t.Fatalf("uncovered creation charge = %+v/covered=%v", c, covered)
	}
}

func TestStakedLimitAvoidsInt64ProductOverflow(t *testing.T) {
	p := Params{TotalNetLimit: 43_200_000_000, TotalNetWeight: 1}
	a := &core.Account{Frozen: []*core.Account_Frozen{{FrozenBalance: 9_000_000_000_000_000_000}}}
	if got := StakedLimit(a, p); got <= 0 {
		t.Fatalf("staked limit = %d, want positive saturated limit", got)
	}
}
