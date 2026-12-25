package node

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/resource"
)

// Unstaked caller, free bandwidth, optimized burn. Check both the receipt
// and independent raw balances/fee stocks, including billable exhaustion.
func memoryBill(t *testing.T, m *Manager, limit, base, penalty int64, word []byte, pc int, op byte) {
	t.Helper()
	for k, v := range map[string]int64{
		"ENERGY_FEE": 100, "ALLOW_TRANSACTION_FEE_POOL": 0, "ALLOW_BLACKHOLE_OPTIMIZATION": 1,
		burnStock: 20, ordinaryNetStock: 40, createNetStock: 60,
	} {
		putMemoTestProperty(t, m.state.Properties, k, v)
	}
	selfBalanceSeed(t, m, addrB, 0)
	tx := chainIDTrigger(t, m, 37).Transactions[0]
	tx.RawData.FeeLimit = limit
	parent := m.Head()
	b := historyBlock(t, parent.Num+1, parent.ID, parent.Block.BlockHeader.RawData.Timestamp+3000, tx)
	var got []*actuator.Receipt
	var fees []bandwidth.Receipt
	m.SetReceiptSink(func(_ int64, v []*actuator.Receipt) { got = append(got, v...) })
	m.SetFeeReceiptSink(func(_ int64, v []bandwidth.Receipt) { fees = append(fees, v...) })
	rows, depth, balances := trcState(t, m), m.db.Depth(), selfRows(t, m)
	dry, err := m.simulateTransaction(tx, chainIDPending(m))
	if err != nil || len(dry) != 1 || len(fees)+len(got) != 0 || !bytes.Equal(m.Head().ID, parent.ID) || depth != m.db.Depth() || !reflect.DeepEqual(rows, trcState(t, m)) {
		t.Fatalf("simulation leaked writes or failed: %v", err)
	}
	if err := m.PushBlock(b); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(fees) != 1 || fees[0].Fee != 0 || !bytes.Equal(m.Head().ID, historyOracle(t, b)) {
		t.Fatal("bad delivery, fee or tip")
	}
	result := "SUCCESS"
	if pc >= 0 {
		result = "OUT_OF_ENERGY"
	}
	total := base + penalty
	for i, r := range []*actuator.Receipt{dry[0], got[0]} {
		t.Logf("bill stage=%d capSUN=%d limit=%d result=%s word=%x fault=%d/%02x base=%d penalty=%d used=%d fee=%d", i, limit, r.EnergyLimit, r.Result, r.Return, r.FaultPC, r.FaultOp, r.BaseEnergy, r.Energy.EnergyPenaltyTotal, r.Energy.EnergyUsageTotal, r.Energy.EnergyFee)
		if r.EnergyLimit != limit/100 || r.Result != result || r.Reverted != (pc >= 0) || !bytes.Equal(r.Return, word) || r.FaultPC != pc || r.FaultOp != op ||
			r.BaseEnergy != base || r.Energy.EnergyPenaltyTotal != penalty || r.Energy.EnergyUsageTotal != total || r.Energy.EnergyFee != 100*total {
			t.Fatalf("want %s %x fault=%d/%02x base=%d penalty=%d", result, word, pc, op, base, penalty)
		}
	}
	after, stocks := selfRows(t, m), memoFeeStocks(t, m)
	t.Logf("ledger A,C,B=%v->%v stocks=%v", balances, after, stocks)
	balances[0] -= 100 * total
	if balances != after || stocks != [3]int64{20 + 100*total, 40, 60} {
		t.Fatal("unexpected net debit or stocks")
	}
}

func TestManagerMemoryTierBudget(t *testing.T) {
	// No other instruction follows the memory op except a zero-cost STOP.
	// One SUN below the exact cost lowers the energy limit by one unit.
	for _, tc := range []struct {
		name string
		code []byte
		base int64
	}{
		{"mload", []byte{0x60, 0, 0x51, 0}, 6},
		{"mstore", []byte{0x60, 42, 0x60, 0, 0x52, 0}, 9},
		{"mstore8", []byte{0x60, 42, 0x60, 31, 0x53, 0}, 9},
	} {
		for _, on := range []int64{0, 1} {
			for _, delta := range []int64{-1, 0, 1} {
				t.Run(fmt.Sprintf("%s-%d-%+d", tc.name, on, delta), func(t *testing.T) {
					m := priceManager(t, "nile", db.NewMemKV(), tc.code)
					putMemoTestProperty(t, m.state.Properties, memoryProposal, on)
					need := tc.base + on
					limit := 100*need + delta
					if delta < 0 {
						pc := len(tc.code) - 2
						memoryBill(t, m, limit, need-1, 0, nil, pc, tc.code[pc])
					} else {
						memoryBill(t, m, limit, need, 0, nil, -1, 0)
					}
				})
			}
		}
	}
}

func TestManagerMemoryTierDynamic(t *testing.T) {
	for _, on := range []int64{0, 1} {
		t.Run(fmt.Sprintf("tier%d", on), func(t *testing.T) {
			m := priceManager(t, "mainnet", db.NewMemKV(), memoryProgram())
			putMemoTestProperty(t, m.state.Properties, memoryProposal, on)
			params := resource.DynamicEnergyParams{CurrentCycle: 7, Threshold: 100, IncreaseFactor: 2000, MaxFactor: 34000}
			if err := m.state.Properties.SaveDynamicEnergy(params); err != nil {
				t.Fatal(err)
			}
			initial := resource.ContractEnergyState{EnergyUsage: 10, EnergyFactor: 5000, UpdateCycle: 7}
			if err := m.state.Contracts.PutEnergyState(addrC, initial); err != nil {
				t.Fatal(err)
			}
			// floor per opcode at 50%: seven pushes and POP add 8,
			// MSTORE adds floor((3+on)/2), MSTORE8 and MLOAD each add 0.
			base, penalty := 26+3*on, 8+(3+on)/2
			memoryBill(t, m, 100*(base+penalty), base, penalty, priceWord(42), -1, 0)
			want := initial
			want.EnergyUsage += base
			got, err := m.state.Contracts.GetEnergyState(addrC)
			t.Logf("committed usage=%d factor=%d", got.EnergyUsage, got.EnergyFactor)
			if err != nil || got != want {
				t.Fatalf("context got=%v want=%v err=%v", got, want, err)
			}
		})
	}
}
