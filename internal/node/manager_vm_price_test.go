package node

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func priceCode(op byte) []byte {
	code := chainIDProgram()
	code[0] = op // OP; PUSH1 0; MSTORE; PUSH1 32; PUSH1 0; RETURN
	return code
}

func priceMetadata(t *testing.T, m *Manager, addr []byte, version int32) {
	t.Helper()
	if err := m.state.Contracts.PutMetadata(&core.SmartContract{
		ContractAddress: addr, OriginAddress: addrA, ConsumeUserResourcePercent: 100, Version: version,
	}); err != nil {
		t.Fatal(err)
	}
}

func priceParams(t *testing.T, m *Manager, compat, london, fee int64) {
	t.Helper()
	putChainIDFlags(t, m, 1, compat, 0)
	for name, v := range map[string]int64{"ALLOW_TVM_LONDON": london, "ENERGY_FEE": fee} {
		if err := m.state.Properties.PutInt64([]byte(name), v); err != nil {
			t.Fatal(err)
		}
	}
}

// Independent oracle: a DataWord(long) left pads eight bytes, not a decimal
// string, wei value, tx fee limit, or the resource pool's fallback rate.
func priceWord(n int64) []byte {
	out := make([]byte, 32)
	binary.BigEndian.PutUint64(out[24:], uint64(n))
	return out
}

func priceRun(t *testing.T, m *Manager, b *core.Block, want []byte, fault byte, pc int, preUsed, blockUsed, rate int64) *actuator.Receipt {
	t.Helper()
	before, depth, parent := trcState(t, m), m.db.Depth(), m.Head().ID
	balance := bal(t, m, addrA)
	dry, err := m.simulateTransaction(b.Transactions[0], chainIDPending(m))
	if err != nil || len(dry) != 1 {
		t.Fatalf("pre receipts=%d: %v", len(dry), err)
	}
	if !reflect.DeepEqual(before, trcState(t, m)) || !bytes.Equal(parent, m.Head().ID) || m.db.Depth() != depth {
		t.Fatal("simulation changed the ledger")
	}
	r := chainIDReceipt(t, m, b)
	debit := balance - bal(t, m, addrA)
	t.Logf("pre=%s:%x preUsed=%d preBurn=%d block=%s:%x fault=%d/%02x used=%d burn=%d debit=%d want=%x/%d/%d", dry[0].Result, dry[0].Return, dry[0].BaseEnergy, dry[0].Energy.EnergyFee, r.Result, r.Return, r.FaultPC, r.FaultOp, r.Energy.EnergyUsageTotal, r.Energy.EnergyFee, debit, want, blockUsed, blockUsed*rate)
	for i, got := range []*actuator.Receipt{dry[0], r} {
		used := []int64{preUsed, blockUsed}[i]
		burn := used * rate
		result := "SUCCESS"
		if fault != 0 {
			result = "ILLEGAL_OPERATION"
		}
		if got.Result != result || got.Reverted != (fault != 0) || got.FaultOp != fault || got.FaultPC != pc || !bytes.Equal(got.Return, want) || got.BaseEnergy != used || got.Energy.EnergyUsageTotal != used || got.Energy.EnergyFee != burn || got.Energy.EnergyPenaltyTotal != 0 {
			t.Fatalf("want %s:%x fault=%d/%02x used=%d burn=%d, got %s:%x fault=%d/%02x used=%d burn=%d", result, want, pc, fault, used, burn, got.Result, got.Return, got.FaultPC, got.FaultOp, got.BaseEnergy, got.Energy.EnergyFee)
		}
	}
	if debit != blockUsed*rate {
		t.Fatalf("debited %d SUN, want %d", debit, blockUsed*rate)
	}
	return r
}

func TestManagerVMPriceMatrix(t *testing.T) {
	root, _ := chainIDRoot(t, "nile")
	for _, tc := range []struct {
		name                      string
		op                        byte
		cv                        int32
		compat, london, fee, want int64
	}{
		{"gas-v0", 0x3a, 0, 1, 1, 420, 0},
		{"gas-disabled", 0x3a, 1, 0, 1, 420, 0},
		{"gas-v1", 0x3a, 1, 1, 1, 420, 420},
		{"gas-second", 0x3a, 1, 1, 0, 100, 100},
		{"base-disabled", 0x48, 1, 1, 0, 420, -1},
		{"base-v0", 0x48, 0, 0, 1, 420, 420},
		{"base-second", 0x48, 1, 1, 1, 100, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
			if err := m.Start(root); err != nil {
				t.Fatal(err)
			}
			seedChainIDContract(t, m, priceCode(tc.op))
			priceMetadata(t, m, addrC, tc.cv)
			priceParams(t, m, tc.compat, tc.london, tc.fee)
			b := chainIDTrigger(t, m, 37)
			if tc.want < 0 {
				limit := int64(10_000_000) / tc.fee
				priceRun(t, m, b, nil, tc.op, 0, limit, limit, tc.fee)
				return
			}
			// Base 2, three PUSH1 at 3 each, initial word 3, RETURN 0.
			// Pending uses genesis v0; only the v37 child adds MSTORE's +1.
			priceRun(t, m, b, priceWord(tc.want), 0, -1, 14, 15, tc.fee)
		})
	}
}
