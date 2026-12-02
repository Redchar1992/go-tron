package actuator

import (
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/resource"
)

func TestDynamicEnergyActuatorRollbackAndUnknownContext(t *testing.T) {
	owner, contract := addr21(0x11), addr21(0x22)
	const balance int64 = 500_000_000
	st, d := newState(t, owner, balance)
	if err := st.Contracts.PutCode(contract, []byte{0x60, 0, 0x60, 0, 0x01, 0x00}); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.SaveDynamicEnergy(resource.DynamicEnergyParams{CurrentCycle: 7, Threshold: 100, IncreaseFactor: 2000, MaxFactor: 34000}); err != nil {
		t.Fatal(err)
	}
	provider, err := replay.NewMapProvider(&replay.PreState{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := BlockContext{Number: 20, Timestamp: 60000, Version: 35, Provider: provider}
	tx := triggerTx(t, owner, contract, nil)
	d.BuildSession()
	if _, err = Apply(st, tx, ctx); err == nil || !strings.Contains(err.Error(), "missing historical dynamic energy state") {
		t.Fatalf("unknown parent context did not fail closed: %v", err)
	}
	d.Revoke()
	initial := resource.ContractEnergyState{EnergyUsage: 10, EnergyFactor: 34000, UpdateCycle: 7}
	if err := st.Contracts.PutEnergyState(contract, initial); err != nil {
		t.Fatal(err)
	}
	d.BuildSession()
	result, err := Apply(st, tx, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Receipts) != 1 {
		t.Fatalf("receipts=%d", len(result.Receipts))
	}
	r := result.Receipts[0]
	// Three PUSH/ADD costs of 3 each: 3*floor(3*3.4)=30 penalty. No stake.
	if r.Result != "SUCCESS" || r.BaseEnergy != 9 || r.Energy.EnergyUsageTotal != 39 || r.Energy.EnergyPenaltyTotal != 30 || r.Energy.EnergyFee != 3900 {
		t.Fatalf("unexpected bill: %+v", r)
	}
	after, err := st.Contracts.GetEnergyState(contract)
	if err != nil || after.EnergyUsage != 19 {
		t.Fatalf("committed usage=%+v err=%v", after, err)
	}
	a, err := st.Accounts.Get(owner)
	if err != nil || a.GetBalance() != balance-3900 {
		t.Fatalf("owner balance=%d err=%v", a.GetBalance(), err)
	}
	if !d.Revoke() {
		t.Fatal("no block session to roll back")
	}
	restored, err := st.Contracts.GetEnergyState(contract)
	if err != nil || restored != initial {
		t.Fatalf("reorg left usage=%+v err=%v", restored, err)
	}
	a, err = st.Accounts.Get(owner)
	if err != nil || a.GetBalance() != balance {
		t.Fatal("reorg did not restore payer balance")
	}
}

func TestCommittedZeroAndTransactionLocalZeroDiffer(t *testing.T) {
	owner := addr21(0x11)
	st, _ := newState(t, owner, 1)
	contract := addr21(0x22)
	var empty, one [32]byte
	one[31] = 1
	var provider StateProvider
	// A known zero returned by the archive is a missing committed row; a
	// known nonzero detects accidental resurrection of a cleared overlay.
	for _, withProvider := range []bool{false, true} {
		if withProvider {
			provider = storageSource{empty: empty, one: one}
		}
		s := newVMStateDB(st, provider)
		if _, ok := s.GetStorage(contract, empty); ok {
			t.Fatal("committed zero charged as a present row")
		}
		if withProvider {
			if v, ok := s.GetStorage(contract, one); !ok || v != one {
				t.Fatal("nonzero history lost")
			}
		}
		s.SetStorage(contract, one, empty)
		if v, ok := s.GetStorage(contract, one); !ok || v != empty {
			t.Fatal("in-transaction zero must remain present")
		}
		if err := s.Flush(); err != nil {
			t.Fatal(err)
		}
		next := newVMStateDB(st, provider)
		if v, ok := next.GetStorage(contract, one); ok || v != empty {
			t.Fatal("committed zero treated as present or restored from history")
		}
	}
}

type storageSource struct{ empty, one [32]byte }

func (s storageSource) Balance([]byte) (int64, bool) { return 0, false }
func (s storageSource) Code([]byte) ([]byte, bool)   { return nil, false }
func (s storageSource) Storage(_ []byte, k [32]byte) ([32]byte, bool) {
	if k == s.one {
		return s.one, true
	}
	return s.empty, true
}
