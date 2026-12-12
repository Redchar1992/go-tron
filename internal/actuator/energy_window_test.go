package actuator

import (
	"bytes"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"google.golang.org/protobuf/proto"
)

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
