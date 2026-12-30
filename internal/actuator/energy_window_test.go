package actuator

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
	"github.com/Redchar1992/go-tron/internal/state"
	"google.golang.org/protobuf/proto"
)

// Exercise post-execution billing without a provisional charge (revert path).
func chargeCallerEnergy(ctx *Context, addr []byte, usage, nowSlot, nowMs int64) error {
	p, err := energyDynamicPropsFromState(ctx.State)
	if err != nil {
		return err
	}
	return p.settleEnergy(ctx.State, addr, nil, usage, max(usage, 1), nowSlot, nowMs, false)
}

// A STOP-only call leaves both provisional charges on legacy networks.
// Once optimized, the zero bill must persist the recovered windows instead.
// Two PUSH1 instructions charge three energy to each payer after the reset.
func TestVMEnergyReservationSettlement(t *testing.T) {
	const slot = int64(600_000_000)
	caller, origin, contract := addr21(0x51), addr21(0x52), addr21(0x53)
	for _, tc := range []struct {
		name                                           string
		optimize, share                                int64
		callerUsed, callerSize, originUsed, originSize int64
	}{
		{"legacy zero bill", 0, 0, 25_000, 24_040_067, 6_000, 24_166_797},
		{"optimized zero bill", 1, 0, 5_000, 5_000_333, 1_000, 1_000_777},
		{"optimized split bill", 1, 3, 5_003, 5_014_605, 1_003, 1_083_926},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, d := newChainState(t, caller, 0, slot*3000)
			setWindowProperties(t, st, map[string]int64{
				"UNFREEZE_DELAY_DAYS": 14, "ALLOW_CANCEL_ALL_UNFREEZE_V2": 1,
				"ALLOW_TVM_RESOURCE_OPTIMIZATION": tc.optimize, "ALLOW_HARDEN_RESOURCE_CALCULATION": 1,
				"TOTAL_ENERGY_CURRENT_LIMIT": 200_000, "TOTAL_ENERGY_WEIGHT": 2,
			})
			seed := func(addr []byte, usage, size, age int64) {
				t.Helper()
				a := &core.Account{Address: addr, FrozenV2: []*core.Account_FreezeV2{{Type: core.ResourceCode_ENERGY, Amount: 1_000_000}}}
				saveDelegationWindow(a, core.ResourceCode_ENERGY, resource.UsageWindow{Usage: usage, RawSize: size, LastSlot: slot - age, Optimized: true})
				if err := st.Accounts.Put(a); err != nil {
					t.Fatal(err)
				}
			}
			seed(caller, 10_000, 10_000_333, 5_000)
			seed(origin, 2_000, 2_000_777, 1_000)
			code := []byte{0}
			if tc.share != 0 {
				code = []byte{0x60, 0, 0x60, 0, 0}
			}
			if err := st.Contracts.PutCode(contract, code); err != nil {
				t.Fatal(err)
			}
			if err := st.Contracts.PutMetadata(&core.SmartContract{
				ContractAddress: contract, OriginAddress: origin, ConsumeUserResourcePercent: 50, OriginEnergyLimit: 5_000,
			}); err != nil {
				t.Fatal(err)
			}
			tx := triggerTx(t, caller, contract, nil)
			tx.RawData.FeeLimit = 2_000_000 // caller cap 20,000, creator cap 5,000
			r := applyInSession(t, st, d, tx, 89_308_507).Receipts[0]
			if r.Reverted || r.EnergyLimit != 25_000 || r.Energy.EnergyUsageTotal != 2*tc.share ||
				r.Energy.EnergyUsage != tc.share || r.Energy.OriginEnergyUsage != tc.share || d.Depth() != 0 {
				t.Fatalf("unexpected VM settlement: %+v, depth=%d", r, d.Depth())
			}
			check := func(addr []byte, usage, size int64) {
				t.Helper()
				a, err := st.Accounts.Get(addr)
				if err != nil {
					t.Fatal(err)
				}
				want := resource.UsageWindow{Usage: usage, RawSize: size, LastSlot: slot, Optimized: true}
				if w := delegationWindow(a, core.ResourceCode_ENERGY); w != want {
					t.Fatalf("payer %x window = %+v, want %+v", addr, w, want)
				}
			}
			check(caller, tc.callerUsed, tc.callerSize)
			check(origin, tc.originUsed, tc.originSize)
		})
	}
}

func TestVMResetFailureRevokesExecution(t *testing.T) {
	caller, contract := addr21(0x41), addr21(0x42)
	st, d := newChainState(t, caller, 1_000_000_000, 3000)
	setWindowProperties(t, st, map[string]int64{
		"UNFREEZE_DELAY_DAYS": 14, "ALLOW_CANCEL_ALL_UNFREEZE_V2": 1,
		"ALLOW_TVM_RESOURCE_OPTIMIZATION": 1, "ALLOW_HARDEN_RESOURCE_CALCULATION": 1,
		"TOTAL_ENERGY_CURRENT_LIMIT": 5_000,
	})
	before := &core.Account{Address: caller, Balance: 1_000_000_000,
		AccountResource: &core.Account_AccountResource{EnergyUsage: 5_001, LatestConsumeTimeForEnergy: 1}}
	if err := st.Accounts.Put(before); err != nil {
		t.Fatal(err)
	}
	// SSTORE completes before the optimized reset detects the invalid debt.
	if err := st.Contracts.PutCode(contract, []byte{0x60, 1, 0x60, 0, 0x55, 0}); err != nil {
		t.Fatal(err)
	}
	d.BuildSession()
	defer d.Revoke()
	_, err := Apply(st, triggerTx(t, caller, contract, nil), BlockContext{Number: 89_308_507, Version: 35})
	if err == nil || !strings.Contains(err.Error(), "reset energy usage exceeds") || d.Depth() != 1 {
		t.Fatalf("reset rejection: %v, depth=%d", err, d.Depth())
	}
	if after, err := st.Accounts.Get(caller); err != nil || !proto.Equal(after, before) {
		t.Fatalf("rejected settlement changed payer: %v, %v", after, err)
	}
	if _, present, err := st.Storage.Get(contract, slot0); err != nil || present {
		t.Fatalf("rejected settlement retained storage: present=%t, %v", present, err)
	}
}

func TestMainnetContractBlockEnergyWriteBack(t *testing.T) {
	const slot int64 = 596719316
	const ms = slot * 3000
	for _, c := range []struct {
		name                          string
		delay, scaled, age, old, size int64
		optimized                     bool
		add, used, window             int64
		scaledOut                     bool
	}{
		// Half of 10,000 remains, combined with a fresh 5,000 over 28,800.
		{"legacy ignores scaled flag", 0, 1, 5000, 10000, 10000, false, 5000, 13263, 10000, false},
		{"weighted", 1, 0, 5000, 10000, 10000, false, 5000, 10000, 16900, false},
		{"upgrade", 1, 1, 5000, 10000, 10000, false, 5000, 10000, 16900000, true},
		{"round remaining millislot up", 1, 1, 5000, 10000, 10000333, true, 5000, 10000, 16900167, true},
		{"fresh", 1, 1, 0, 0, 0, false, 1, 1, 28800000, true},
		{"zero share in nonzero bill", 1, 1, 28799, 28800, 0, false, 0, 1, 1000, true},
		{"expiry", 1, 1, 28800, 28800, 0, false, 0, 0, 28800000, true},
		{"expired", 1, 1, 28801, 28800, 0, false, 1, 1, 28800000, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := state.New(db.NewDatabase(db.NewMemKV()))
			for k, v := range map[string]int64{"UNFREEZE_DELAY_DAYS": c.delay, "ALLOW_CANCEL_ALL_UNFREEZE_V2": c.scaled} {
				if err := st.Properties.PutInt64([]byte(k), v); err != nil {
					t.Fatal(err)
				}
			}
			addr := bytes.Repeat([]byte{0x41}, 21)
			a := &core.Account{Address: addr, Balance: 100, NetUsage: 15, AccountResource: &core.Account_AccountResource{AcquiredDelegatedFrozenV2BalanceForEnergy: 8000000, EnergyUsage: c.old, LatestConsumeTimeForEnergy: slot - c.age, EnergyWindowSize: c.size, EnergyWindowOptimized: c.optimized}}
			if err := st.Accounts.Put(a); err != nil {
				t.Fatal(err)
			}
			if err := chargeCallerEnergy(&Context{State: st}, addr, c.add, slot, ms); err != nil {
				t.Fatal(err)
			}
			got, err := st.Accounts.Get(addr)
			if err != nil {
				t.Fatal(err)
			}
			a.LatestOprationTime = ms
			r := a.AccountResource
			r.EnergyUsage, r.LatestConsumeTimeForEnergy, r.EnergyWindowSize, r.EnergyWindowOptimized = c.used, slot, c.window, c.scaledOut
			if !proto.Equal(a, got) {
				t.Fatalf("after bill: got %v want %v", got.AccountResource, r)
			}
		})
	}
}

func TestMainnetContractBlockEnergyWriteBackErrors(t *testing.T) {
	kv := db.NewDatabase(db.NewMemKV())
	st := state.New(kv)
	ctx := &Context{State: st}
	addr := bytes.Repeat([]byte{0x41}, 21)
	if err := chargeCallerEnergy(ctx, addr, 0, 1, 3000); err != nil {
		t.Fatal(err)
	}
	if exists, err := st.Accounts.Has(addr); err != nil || exists {
		t.Fatalf("missing payer materialized: %t %v", exists, err)
	}
	if err := kv.Put(append([]byte("a/"), addr...), []byte{0xff}); err != nil {
		t.Fatal(err)
	}
	if err := chargeCallerEnergy(ctx, addr, 1, 1, 3000); err == nil {
		t.Error("ignored corrupt payer")
	}
	a := &core.Account{Address: addr}
	if err := st.Accounts.Put(a); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.PutInt64([]byte("UNFREEZE_DELAY_DAYS"), 1); err != nil {
		t.Fatal(err)
	}
	if err := kv.Put([]byte("p/ALLOW_CANCEL_ALL_UNFREEZE_V2"), []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := chargeCallerEnergy(ctx, addr, 1, 1, 3000); err == nil {
		t.Error("ignored malformed proposal")
	}
	if got, err := st.Accounts.Get(addr); err != nil || !proto.Equal(a, got) {
		t.Errorf("failed settlement mutated account: %v err %v", got, err)
	}
}
