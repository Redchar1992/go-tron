package node

import (
	"bytes"
	"reflect"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Return the child's word followed by the parent's balance AFTER the
// call. A REVERT payload is observable even when its credits disappear.
func selfCallCode(op byte, value byte, halt byte) []byte {
	c := priceCall(op)
	if op == 0xf1 {
		c[9] = value
	}
	return append(c[:len(c)-5], 0x47, 0x60, 32, 0x52, 0x60, 64, 0x60, 0, halt)
}

func selfValueBlock(t *testing.T, m *Manager, value int64) *core.Block {
	t.Helper()
	b := chainIDTrigger(t, m, 37)
	p, err := anypb.New(&core.TriggerSmartContract{OwnerAddress: addrA, ContractAddress: addrC, CallValue: value})
	if err != nil {
		t.Fatal(err)
	}
	b.Transactions[0].RawData.Contract[0].Parameter = p
	h := b.BlockHeader.RawData
	return historyBlock(t, h.Number, h.ParentHash, h.Timestamp, b.Transactions...)
}

// Read raw account rows independently of the TVM dirty balance cache.
func selfRows(t *testing.T, m *Manager) [3]int64 {
	t.Helper()
	var rows [3]int64
	for i, addr := range [][]byte{addrA, addrC, addrB} {
		raw, err := m.db.Get(append([]byte("a/"), addr...))
		if err != nil {
			t.Fatal(err)
		}
		var a core.Account
		if err := proto.Unmarshal(raw, &a); err != nil || !bytes.Equal(a.Address, addr) {
			t.Fatalf("invalid row %x: %v", addr, err)
		}
		rows[i] = a.Balance
	}
	return rows
}

func TestManagerSelfBalanceValue(t *testing.T) {
	const (
		initial  = 1_234_567
		incoming = 345
		credit   = initial + incoming
		sent     = 111
	)
	words := func(x, y int64) []byte { return append(priceWord(x), priceWord(y)...) }
	// CALL: 7 PUSH + 40 + 3 expansion + POP + SELF/store 12 + RETURN
	// operands 6 + child 18 = 102. With value: +9000 -2300 stipend.
	// DELEGATECALL/STATICCALL have one less PUSH. A real REVERT refunds
	// unused energy; a disabled top-level opcode instead costs the limit.
	for _, tc := range []struct {
		name        string
		code        []byte
		childRevert bool
		result      string
		want        []byte
		used, c, b  int64
	}{
		{"top", priceCode(0x47), false, "SUCCESS", priceWord(credit), 18, credit, 500},
		{"disabled", priceCode(0x47), false, "ILLEGAL_OPERATION", nil, 100_000, initial, 500},
		{"call", selfCallCode(0xf1, 0, 0xf3), false, "SUCCESS", words(500, credit), 102, credit, 500},
		{"call-value", selfCallCode(0xf1, sent, 0xf3), false, "SUCCESS", words(500+sent, credit-sent), 6802, credit - sent, 500 + sent},
		{"delegate", selfCallCode(0xf4, 0, 0xf3), false, "SUCCESS", words(credit, credit), 99, credit, 500},
		{"callcode", selfCallCode(0xf2, 0, 0xf3), false, "SUCCESS", words(credit, credit), 102, credit, 500},
		{"static", selfCallCode(0xfa, 0, 0xf3), false, "SUCCESS", words(500, credit), 99, credit, 500},
		{"child-revert", selfCallCode(0xf1, sent, 0xf3), true, "SUCCESS", words(500+sent, credit), 6802, credit, 500},
		{"parent-revert", selfCallCode(0xf1, sent, 0xfd), false, "REVERT", words(500+sent, credit-sent), 6802, initial, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := priceManager(t, "nile", db.NewMemKV(), tc.code)
			selfBalanceSeed(t, m, addrC, initial)
			selfBalanceSeed(t, m, addrB, 500)
			child := priceCode(0x47)
			if tc.childRevert {
				child[len(child)-1] = 0xfd
			}
			if err := m.state.Contracts.PutCode(addrB, child); err != nil {
				t.Fatal(err)
			}
			on, pc, fault := int64(1), -1, byte(0)
			if tc.result == "ILLEGAL_OPERATION" {
				on, pc, fault = 0, 0, 0x47
			}
			for key, n := range map[string]int64{
				selfIstanbul: on, "ENERGY_FEE": 100, "ALLOW_TRANSACTION_FEE_POOL": 0, "ALLOW_BLACKHOLE_OPTIMIZATION": 1,
				burnStock: 20, ordinaryNetStock: 40, createNetStock: 60,
			} {
				putMemoTestProperty(t, m.state.Properties, key, n)
			}
			b := selfValueBlock(t, m, incoming)
			var vm []*actuator.Receipt
			var fees []bandwidth.Receipt
			m.SetReceiptSink(func(_ int64, r []*actuator.Receipt) { vm = append(vm, r...) })
			m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = append(fees, r...) })
			rows, head, depth := trcState(t, m), m.Head().ID, m.db.Depth()
			before := selfRows(t, m)
			pre, err := m.simulateTransaction(b.Transactions[0], chainIDPending(m))
			if err != nil || len(pre) != 1 || len(vm)+len(fees) != 0 || m.db.Depth() != depth || !bytes.Equal(head, m.Head().ID) || !reflect.DeepEqual(rows, trcState(t, m)) {
				t.Fatalf("simulation changed state, published, or failed: %v", err)
			}
			if err := m.PushBlock(b); err != nil {
				t.Fatal(err)
			}
			if len(vm) != 1 || len(fees) != 1 || fees[0].Fee != 0 || !bytes.Equal(m.Head().ID, historyOracle(t, b)) {
				t.Fatal("unexpected delivery, net fee or head")
			}
			after, stocks := selfRows(t, m), memoFeeStocks(t, m)
			fee := tc.used * 100
			paid := int64(0)
			if tc.result == "SUCCESS" {
				paid = incoming
			}
			t.Logf("value=%s pre=%s:%x used=%d fee=%d block=%s:%x fault=%d/%02x used=%d fee=%d A,C,B=%v->%v stocks=%v",
				tc.name, pre[0].Result, pre[0].Return, pre[0].BaseEnergy, pre[0].Energy.EnergyFee, vm[0].Result, vm[0].Return, vm[0].FaultPC, vm[0].FaultOp, vm[0].BaseEnergy, vm[0].Energy.EnergyFee, before, after, stocks)
			if before != [3]int64{1_000_000_000, initial, 500} || after != [3]int64{before[0] - paid - fee, tc.c, tc.b} || stocks != [3]int64{20 + fee, 40, 60} {
				t.Fatal("value rollback or fee disposition mismatch")
			}
			for _, r := range []*actuator.Receipt{pre[0], vm[0]} {
				if r.Result != tc.result || !bytes.Equal(r.Return, tc.want) || r.FaultPC != pc || r.FaultOp != fault || r.Reverted != (tc.result != "SUCCESS") ||
					r.BaseEnergy != tc.used || r.Energy.EnergyUsageTotal != tc.used || r.Energy.EnergyFee != fee || r.Energy.EnergyPenaltyTotal != 0 {
					t.Fatalf("want %s:%x energy=%d fee=%d", tc.result, tc.want, tc.used, fee)
				}
			}
		})
	}
}
