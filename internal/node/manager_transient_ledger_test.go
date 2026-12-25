package node

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
)

func transientLedger(t *testing.T, code []byte) *Manager {
	t.Helper()
	m := priceManager(t, "nile", db.NewMemKV(), code)
	selfBalanceSeed(t, m, addrC, 300)
	selfBalanceSeed(t, m, addrB, 500)
	for k, v := range map[string]int64{
		mcopyProposal: 1, memoryProposal: 1, "ENERGY_FEE": 100,
		"ALLOW_TRANSACTION_FEE_POOL": 0, "ALLOW_BLACKHOLE_OPTIMIZATION": 1,
		burnStock: 20, ordinaryNetStock: 40, createNetStock: 60,
	} {
		putMemoTestProperty(t, m.state.Properties, k, v)
	}
	// The same slot in persistent storage must neither supply TLOAD nor
	// receive TSTORE. Preserve the sentinel across every scenario.
	if err := m.state.Storage.Put(addrC, [32]byte{}, [32]byte{31: 99}); err != nil {
		t.Fatal(err)
	}
	return m
}

type transientOutput struct {
	data  []byte
	units int64
}

// Check each input independently on the parent, then the entire candidate
// in order. Only A's energy bill can move SUN in these no-value fixtures.
func checkTransientBlock(t *testing.T, m *Manager, b *core.Block, want ...transientOutput) {
	t.Helper()
	if len(b.Transactions) != len(want) {
		t.Fatal("wrong number of expectations")
	}
	var got []*actuator.Receipt
	var fees []bandwidth.Receipt
	m.SetReceiptSink(func(_ int64, r []*actuator.Receipt) { got = append(got, r...) })
	m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = append(fees, r...) })
	defer m.SetReceiptSink(nil)
	defer m.SetFeeReceiptSink(nil)
	before, head, depth := trcState(t, m), m.Head().ID, m.db.Depth()
	balances, stocks := selfRows(t, m), memoFeeStocks(t, m)
	unchanged := func() []db.KVPair {
		var out []db.KVPair
		for _, prefix := range [][]byte{[]byte("s/"), append([]byte("a/"), addrC...), append([]byte("a/"), addrB...)} {
			rows, err := m.db.Scan(prefix)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, rows...)
		}
		return out
	}
	raw := unchanged()
	check := func(stage string, i int, r *actuator.Receipt) {
		t.Helper()
		w := want[i]
		t.Logf("stage=%s tx=%d result=%s word=%x used=%d fee=%d writes=%d changes=%d", stage, i, r.Result, r.Return, r.Energy.EnergyUsageTotal, r.Energy.EnergyFee, len(r.StorageWrites), len(r.StorageChanges))
		if r.Result != "SUCCESS" || r.Reverted || r.FaultPC != -1 || r.FaultOp != 0 || !bytes.Equal(r.Return, w.data) ||
			r.BaseEnergy != w.units || r.Energy.EnergyUsageTotal != w.units || r.Energy.EnergyFee != 100*w.units ||
			r.Energy.EnergyPenaltyTotal != 0 || len(r.StorageWrites)+len(r.StorageChanges) != 0 {
			t.Fatalf("want tx %d return %x energy %d, no persistent changes", i, w.data, w.units)
		}
	}
	for i, tx := range b.Transactions {
		pre, err := m.simulateTransaction(tx, chainIDPending(m))
		if err != nil || len(pre) != 1 || len(got)+len(fees) != 0 || depth != m.db.Depth() ||
			!bytes.Equal(head, m.Head().ID) || !reflect.DeepEqual(before, trcState(t, m)) {
			t.Fatalf("simulation failed or leaked: %v", err)
		}
		check("pre", i, pre[0])
	}
	if err := m.PushBlock(b); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) || len(fees) != len(want) || !bytes.Equal(m.Head().ID, historyOracle(t, b)) {
		t.Fatal("wrong receipt count or head")
	}
	var debit int64
	for i, r := range got {
		check("block", i, r)
		if fees[i].Fee != 0 || !bytes.Equal(r.TxID, actuator.TxID(b.Transactions[i])) {
			t.Fatal("unexpected bandwidth fee or transaction identity")
		}
		debit += want[i].units * 100
	}
	after, newStocks := selfRows(t, m), memoFeeStocks(t, m)
	t.Logf("height=%d balances=%v->%v stocks=%v->%v", m.Head().Num, balances, after, stocks, newStocks)
	balances[0] -= debit
	stocks[0] += debit
	if balances != after || stocks != newStocks || !reflect.DeepEqual(raw, unchanged()) {
		t.Fatal("account, stock or persistent storage mismatch")
	}
}

// Empty calldata reads slot 0. Nonempty calldata jumps to a write then read.
func transientBranch() []byte {
	code := append([]byte{0x36, 0x60, 15, 0x57}, transientProgram(false)...)
	return append(append(code, 0x5b), transientProgram(true)...)
}

func TestManagerTransientLifetime(t *testing.T) {
	m := transientLedger(t, transientBranch())
	b := chainIDTrigger(t, m, 37)
	write := b.Transactions[0]
	msg, err := anypb.New(&core.TriggerSmartContract{OwnerAddress: addrA, ContractAddress: addrC, Data: []byte{1}})
	if err != nil {
		t.Fatal(err)
	}
	write.RawData.Contract[0].Parameter = msg
	read := chainIDTrigger(t, m, 37).Transactions[0]
	h := b.BlockHeader.RawData
	b = historyBlock(t, h.Number, h.ParentHash, h.Timestamp, write, read)
	// CALLDATASIZE + PUSH + JUMPI = 15. Writer also pays JUMPDEST.
	checkTransientBlock(t, m, b, transientOutput{priceWord(42), 15 + 1 + 222}, transientOutput{priceWord(0), 15 + 116})
	checkTransientBlock(t, m, chainIDTrigger(t, m, 37), transientOutput{priceWord(0), 15 + 116})
}

func TestManagerTransientWords(t *testing.T) {
	// Distinct keys with identical low 248 bits and a full-width value.
	high := priceWord(1)
	high[0] = 0x80
	value := make([]byte, 32)
	for i := range value {
		value[i] = byte(255 - i)
	}
	code := append([]byte{0x7f}, value...)
	code = append(code, 0x60, 1, 0x5d, 0x60, 43, 0x7f)
	code = append(code, high...)
	code = append(code, 0x5d, 0x60, 1, 0x5c, 0x60, 0, 0x52, 0x7f)
	code = append(code, high...)
	code = append(code, 0x5c, 0x60, 32, 0x52, 0x60, 0, 0x60, 1, 0x5d,
		0x60, 1, 0x5c, 0x60, 64, 0x52, 0x60, 96, 0x60, 0, 0xf3)
	m := transientLedger(t, code)
	want := bytes.Join([][]byte{value, priceWord(43), priceWord(0)}, nil)
	checkTransientBlock(t, m, chainIDTrigger(t, m, 18), transientOutput{want, 3*106 + 3*107 + 9 + 6})
}

func TestManagerTransientBudget(t *testing.T) {
	for _, tc := range []struct {
		name string
		code []byte
		need int64
	}{
		{"load", transientProgram(false)[:3], 103},
		{"store", transientProgram(true)[:5], 106},
	} {
		for _, delta := range []int64{-1, 0, 1} {
			t.Run(fmt.Sprintf("%s-%+d", tc.name, delta), func(t *testing.T) {
				m := priceManager(t, "nile", &chainIDPoints{KV: db.NewMemKV()}, tc.code)
				putMemoTestProperty(t, m.state.Properties, mcopyProposal, 1)
				limit := tc.need*100 + delta
				if delta < 0 {
					pc := len(tc.code) - 1
					memoryBill(t, m, limit, tc.need-1, 0, nil, pc, tc.code[pc])
				} else {
					memoryBill(t, m, limit, tc.need, 0, nil, -1, 0)
				}
			})
		}
	}
}

func TestManagerTransientDynamic(t *testing.T) {
	m := priceManager(t, "mainnet", db.NewMemKV(), transientProgram(true))
	putMemoTestProperty(t, m.state.Properties, mcopyProposal, 1)
	putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
	params := resource.DynamicEnergyParams{CurrentCycle: 7, Threshold: 100, IncreaseFactor: 2000, MaxFactor: 34000}
	if err := m.state.Properties.SaveDynamicEnergy(params); err != nil {
		t.Fatal(err)
	}
	initial := resource.ContractEnergyState{EnergyUsage: 10, EnergyFactor: 5000, UpdateCycle: 7}
	if err := m.state.Contracts.PutEnergyState(addrC, initial); err != nil {
		t.Fatal(err)
	}
	// 50% per opcode: two 100s, six pushes and one adjusted store.
	memoryBill(t, m, 33000, 222, 2*50+6+2, priceWord(42), -1, 0)
	got, err := m.state.Contracts.GetEnergyState(addrC)
	initial.EnergyUsage += 222
	if err != nil || got != initial {
		t.Fatalf("dynamic context got=%v want=%v err=%v", got, initial, err)
	}
}
