package node

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func localBlockID(t *testing.T, b *core.Block) []byte {
	t.Helper()
	id, err := block.ID(b)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func assertLocalIndex(t *testing.T, m *Manager, txs []*core.Transaction, heights ...int64) {
	t.Helper()
	if len(txs) != len(heights) {
		t.Fatal("missing height")
	}
	for i, tx := range txs {
		want := "-"
		if heights[i] > 0 {
			want = fmt.Sprintf("%016x", heights[i])
		}
		if got := indexRaw(t, m, tx); got != want {
			t.Fatalf("ID %x height %s want %s", actuator.TxID(tx), got, want)
		}
	}
	if m.Head().Num > 0 && trcRaw(t, m, localTxIndexTip) != fmt.Sprintf("%x", m.Head().ID) {
		t.Fatal("index not bound to canonical head")
	}
	if rows, err := m.db.Scan([]byte("rti/")); err != nil || len(rows) != 0 {
		t.Fatal("local execution wrote native recent ring")
	}
}

func TestManagerLocalTxIDRollbackAndRetry(t *testing.T) {
	m, root, r := indexManager(t)
	putMemoTestProperty(t, m.state.Properties, "MEMO_FEE", 17)
	x, y := indexTransfer(t, 1), indexTransfer(t, 2)
	x.RawData.Data, y.RawData.Data = []byte("m"), []byte("m")
	id := string(actuator.TxID(x))
	before := trcState(t, m)
	for range 2 {
		if err := m.preExecuteTransaction(x, actuator.BlockContext{Number: 1, Timestamp: 1000}); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(before, trcState(t, m)) || len(r.fees) != 0 {
		t.Fatal("simulation wrote inclusion or fee")
	}
	// Queue membership only. No signature generation or signed submission.
	m.pending[id] = x
	bad := mkBlock(t, 1, root, 1000, x, x)
	err := m.PushBlock(bad)
	if err == nil || !strings.Contains(err.Error(), "block 1 tx 1: duplicate transaction") || m.pending[id] == nil ||
		!reflect.DeepEqual(before, trcState(t, m)) || len(r.fees) != 0 || m.db.Depth() != 0 || m.Head().Num != 0 {
		t.Fatalf("rollback: %v", err)
	}
	t.Logf("retry=revoked %s error=%v", indexTrace(t, m, r, x, y), err)
	early := timedTransfer(t, addrA, addrC, 4_000_000)
	if err := m.PushBlock(mkBlock(t, 1, root, 1000, early)); !errors.Is(err, actuator.ErrInsufficientBalance) ||
		!reflect.DeepEqual(before, trcState(t, m)) || len(r.fees) != 0 || indexRaw(t, m, early) != "-" {
		t.Fatalf("early failure: %v", err)
	}
	fixed := mkBlock(t, 1, root, 1000, x, y)
	if err := m.PushBlock(fixed); err != nil {
		t.Fatal(err)
	}
	assertLocalIndex(t, m, []*core.Transaction{x, y}, 1, 1)
	after := trcState(t, m)
	if err := m.PushBlock(fixed); err != nil || !reflect.DeepEqual(after, trcState(t, m)) || len(m.pending) != 0 ||
		len(r.fees) != 2 || len(r.batches) != 1 || r.fees[0].MemoFee != 17 || r.fees[1].MemoFee != 17 ||
		bal(t, m, addrA) != 2_999_886 || bal(t, m, addrC) != 87 || memoFeeStocks(t, m) != [3]int64{54, 40, 60} {
		t.Fatalf("repeat kept fees or lost the pending transaction: %v %+v", err, r)
	}
	if err := m.preExecuteTransaction(x, actuator.BlockContext{Number: 2, Timestamp: 2000}); err == nil ||
		!strings.Contains(err.Error(), "duplicate transaction") || !reflect.DeepEqual(after, trcState(t, m)) {
		t.Fatalf("simulation missed ancestor: %v", err)
	}
	t.Logf("retry=corrected %s", indexTrace(t, m, r, x, y))
}

func TestManagerLocalTxIDBranchReplacement(t *testing.T) {
	m, root, r := indexManager(t)
	for k, v := range map[string]int64{"MEMO_FEE": 17, "FREE_NET_LIMIT": 5000, "PUBLIC_NET_LIMIT": 5000} {
		putMemoTestProperty(t, m.state.Properties, k, v)
	}
	txs := make([]*core.Transaction, 5)
	for i := range txs {
		txs[i] = indexTransfer(t, int64(i+1))
		txs[i].RawData.Data = []byte("m")
	}
	common, move, abandoned, sideOnly, retry := txs[0], txs[1], txs[2], txs[3], txs[4]
	push := func(b *core.Block) []byte {
		t.Helper()
		if err := m.PushBlock(b); err != nil {
			t.Fatal(err)
		}
		return localBlockID(t, b)
	}
	one := push(mkBlock(t, 1, root, 100, common))
	two := push(mkBlock(t, 2, one, 200, move))
	old := mkBlock(t, 3, two, 300, abandoned)
	push(old)
	assertLocalIndex(t, m, txs, 1, 2, 3, 0, 0)
	// A seen, queued candidate remains unclaimed until it is canonical.
	key := string(actuator.TxID(sideOnly))
	m.pending[key] = sideOnly
	before, events := trcState(t, m), indexTrace(t, m, r, txs...)
	side2 := push(mkBlock(t, 2, one, 210, sideOnly))
	side3 := push(mkBlock(t, 3, side2, 310, move))
	if !reflect.DeepEqual(before, trcState(t, m)) || events != indexTrace(t, m, r, txs...) || m.pending[key] == nil {
		t.Fatal("side branch claimed ID")
	}
	t.Logf("branch=side %s", events)
	// Candidate 2 and 3 both execute before 4 hits a common-ancestor ID.
	// Neither candidate callbacks nor replayed old callbacks may escape.
	for _, dup := range []*core.Transaction{common, sideOnly} {
		bad := mkBlock(t, 4, side3, 410, dup)
		err := m.PushBlock(bad)
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("block 4 tx 0: duplicate transaction %x", actuator.TxID(dup))) ||
			!reflect.DeepEqual(before, trcState(t, m)) || indexTrace(t, m, r, txs...) != events || m.pending[key] == nil ||
			m.khaos.Contains(localBlockID(t, bad)) || len(m.applied) != 3 {
			t.Fatalf("failed switch: %v", err)
		}
		push(old)
		if events != indexTrace(t, m, r, txs...) {
			t.Fatal("mutated old branch after retry")
		}
		t.Logf("branch=reject%d %s error=%v", dup.RawData.Timestamp, indexTrace(t, m, r, txs...), err)
	}
	good := mkBlock(t, 4, side3, 410, retry)
	push(good)
	push(good)
	assertLocalIndex(t, m, txs, 1, 3, 0, 2, 4)
	if !slices.Equal(r.batches, []int64{1, 2, 3, 2, 3, 4}) || len(r.fees) != 6 || len(m.pending) != 0 ||
		m.db.Depth() != 4 || len(m.applied) != 4 || bal(t, m, addrA) != 3_000_000-4*57 || bal(t, m, addrC) != 167 ||
		memoFeeStocks(t, m) != [3]int64{88, 40, 60} {
		t.Fatalf("replacement: %s", indexTrace(t, m, r, txs...))
	}
	for i, tx := range []*core.Transaction{common, move, abandoned, sideOnly, move, retry} {
		if !bytes.Equal(r.fees[i].TxID, actuator.TxID(tx)) || r.fees[i].Fee != 17 {
			t.Fatalf("published wrong receipt %d", i)
		}
	}
	t.Logf("branch=accepted %s", indexTrace(t, m, r, txs...))
	// A transaction only in the abandoned suffix can enter again later.
	push(mkBlock(t, 5, m.Head().ID, 500, abandoned))
	assertLocalIndex(t, m, txs, 1, 3, 5, 2, 4)
	if m.db.Depth() != 5 || len(r.fees) != 7 || bal(t, m, addrA) != 3_000_000-5*57 || bal(t, m, addrC) != 207 ||
		memoFeeStocks(t, m) != [3]int64{105, 40, 60} || activationView(t, m).public.Usage != 5*int64(len(enc(t, common))+64) {
		t.Fatalf("reentry: %s", indexTrace(t, m, r, txs...))
	}
	t.Logf("branch=reentered %s", indexTrace(t, m, r, txs...))
}

func TestManagerLocalTxIDVMReceipt(t *testing.T) {
	m, root, r := indexManager(t)
	putMemoTestProperty(t, m.state.Properties, "ENERGY_FEE", 100)
	if err := m.state.Accounts.Put(&core.Account{Address: addrB, Type: core.AccountType_Contract}); err != nil {
		t.Fatal(err)
	}
	if err := m.state.Contracts.PutCode(addrB, []byte{0x60, 0, 0}); err != nil {
		t.Fatal(err)
	}
	tx := activationContract(t, core.Transaction_Contract_TriggerSmartContract, &core.TriggerSmartContract{OwnerAddress: addrA, ContractAddress: addrB})
	tx.RawData.FeeLimit = 100
	timedFixture(tx)
	x := indexTransfer(t, 1)
	main := mkBlock(t, 1, root, 1000, x)
	branch := mkBlock(t, 1, root, 1100, tx)
	if err := m.PushBlock(main); err != nil {
		t.Fatal(err)
	}
	if err := m.PushBlock(branch); err != nil {
		t.Fatal(err)
	}
	before := trcState(t, m)
	side := localBlockID(t, branch)
	err := m.PushBlock(mkBlock(t, 2, side, 2000, tx))
	if err == nil || !strings.Contains(err.Error(), "block 2 tx 0: duplicate transaction") || len(r.vm) != 0 || len(r.fees) != 1 ||
		!reflect.DeepEqual(before, trcState(t, m)) || indexRaw(t, m, tx) != "-" {
		t.Fatalf("VM escaped failed switch: %v", err)
	}
	if err := m.PushBlock(mkBlock(t, 2, side, 2000, x)); err != nil {
		t.Fatal(err)
	}
	assertLocalIndex(t, m, []*core.Transaction{tx, x}, 1, 2)
	if len(r.vm) != 1 || r.vm[0].Result != "OUT_OF_ENERGY" || r.vm[0].Energy.EnergyFee != 100 || len(r.fees) != 3 ||
		bal(t, m, addrA) != 2_999_860 || memoFeeStocks(t, m) != [3]int64{120, 40, 60} {
		t.Fatalf("included VM fault missing: %+v", r)
	}
	t.Logf("vmFault=retained %s", indexTrace(t, m, r, tx, x))
}
