package actuator

import (
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/genesis"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func TestAllFrozenBalanceForEnergy(t *testing.T) {
	a := &core.Account{
		FrozenV2: []*core.Account_FreezeV2{
			{Type: core.ResourceCode_ENERGY, Amount: 6_000_000},
			{Type: core.ResourceCode_BANDWIDTH, Amount: 999_999}, // must be ignored
		},
		AccountResource: &core.Account_AccountResource{
			FrozenBalanceForEnergy:                  &core.Account_Frozen{FrozenBalance: 3_000_000},
			AcquiredDelegatedFrozenBalanceForEnergy: 1_000_000,
			// V2 delegated-in left 0 to keep the sum readable.
		},
	}
	// 3_000_000 V1 self + 1_000_000 V1 delegated-in + 6_000_000 V2 self = 10_000_000 sun.
	if got := allFrozenBalanceForEnergy(a); got != 10_000_000 {
		t.Fatalf("allFrozenBalanceForEnergy = %d, want 10_000_000", got)
	}
}

func TestAvailableStakedEnergy(t *testing.T) {
	// With energy_usage 0 the recovery term is 0 regardless of the block slot, so the
	// available energy equals the global limit: 10 TRX * (50e9 / 100000) = 5_000_000.
	a := &core.Account{
		FrozenV2: []*core.Account_FreezeV2{{Type: core.ResourceCode_ENERGY, Amount: 10_000_000}},
		AccountResource: &core.Account_AccountResource{
			EnergyUsage: 0,
		},
	}
	props := energyDynamicProps{totalEnergyCurrentLimit: 50_000_000_000, totalEnergyWeight: 100_000}
	if got := availableStakedEnergy(a, 1_600_000_000_000, props); got != 5_000_000 {
		t.Fatalf("availableStakedEnergy = %d, want 5_000_000", got)
	}

	// A nil account (never seen on chain) has no stake.
	if got := availableStakedEnergy(nil, 1_600_000_000_000, props); got != 0 {
		t.Fatalf("availableStakedEnergy(nil) = %d, want 0", got)
	}

	// The genesis-seeded PropertyStore (TOTAL_ENERGY_WEIGHT=0) yields 0 — preserving current
	// vm.go behavior (caller burns energy as TRX) until freeze actuators grow the weight.
	st := state.New(db.NewDatabase(db.NewMemKV()))
	if err := st.Properties.SeedGenesisDefaults(); err != nil {
		t.Fatal(err)
	}
	genesisProps, err := energyDynamicPropsFromState(st)
	if err != nil {
		t.Fatalf("energyDynamicPropsFromState: %v", err)
	}
	if genesisProps.totalEnergyWeight != 0 || genesisProps.totalEnergyCurrentLimit != state.DefaultTotalEnergyLimit {
		t.Fatalf("genesis props = %+v, want weight 0 / currentLimit %d", genesisProps, state.DefaultTotalEnergyLimit)
	}
	if got := availableStakedEnergy(a, 1_600_000_000_000, genesisProps); got != 0 {
		t.Fatalf("availableStakedEnergy(genesis props) = %d, want 0", got)
	}

	// Once the weight goes positive (freeze actuators, a later milestone), the SAME path
	// returns real staked energy: 10 TRX * (50e9 / 100000) = 5_000_000.
	if err := st.Properties.PutInt64([]byte("TOTAL_ENERGY_WEIGHT"), 100_000); err != nil {
		t.Fatal(err)
	}
	liveProps, err := energyDynamicPropsFromState(st)
	if err != nil {
		t.Fatal(err)
	}
	if got := availableStakedEnergy(a, 1_600_000_000_000, liveProps); got != 5_000_000 {
		t.Fatalf("availableStakedEnergy(live props) = %d, want 5_000_000", got)
	}
}

func TestEnergyClockUsesConfiguredGenesis(t *testing.T) {
	const epoch int64 = 123_000
	kv := db.NewDatabase(db.NewMemKV())
	st := state.New(kv)
	if err := (&genesis.Config{Timestamp: epoch}).Load(st); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]int64{"TOTAL_ENERGY_WEIGHT": 1, "TOTAL_ENERGY_CURRENT_LIMIT": 100} {
		if err := st.Properties.PutInt64([]byte(k), v); err != nil {
			t.Fatal(err)
		}
	}
	st = state.New(kv)
	props, err := energyDynamicPropsFromState(st)
	if err != nil {
		t.Fatal(err)
	}
	a := &core.Account{AccountResource: &core.Account_AccountResource{FrozenBalanceForEnergy: &core.Account_Frozen{FrozenBalance: 1_000_000}, EnergyUsage: 100, LatestConsumeTimeForEnergy: 10, EnergyWindowSize: 10}}
	for _, c := range []struct{ head, want int64 }{{epoch + 15*3000 + 2999, 50}, {epoch + 16*3000, 60}, {epoch + 20*3000, 100}} {
		if got := availableStakedEnergy(a, c.head, props); got != c.want {
			t.Fatalf("custom genesis head %d: available %d want %d", c.head, got, c.want)
		}
	}
	if err := st.Properties.SaveResourceGenesisTimestamp(epoch); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.SaveResourceGenesisTimestamp(epoch + 1); err == nil {
		t.Fatal("silently replaced resource epoch")
	}
}
