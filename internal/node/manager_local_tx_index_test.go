package node

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

type indexEvents struct {
	batches []int64
	fees    []bandwidth.Receipt
	vm      []*actuator.Receipt
}

func indexManager(t *testing.T) (*Manager, []byte, *indexEvents) {
	t.Helper()
	m, parent := activationTestManager(t, 1, 1, 1000)
	for _, a := range []*core.Account{{Address: addrA, Balance: 3_000_000}, {Address: addrC, Balance: 7}} {
		if err := m.state.Accounts.Put(a); err != nil {
			t.Fatal(err)
		}
	}
	r := new(indexEvents)
	m.SetFeeReceiptSink(func(n int64, fees []bandwidth.Receipt) {
		r.batches = append(r.batches, n)
		r.fees = append(r.fees, fees...)
	})
	m.SetReceiptSink(func(_ int64, receipts []*actuator.Receipt) { r.vm = append(r.vm, receipts...) })
	return m, parent, r
}

func indexTransfer(t *testing.T, stamp int64) *core.Transaction {
	t.Helper()
	tx := transfer(t, addrA, addrC, 40)
	tx.RawData.Timestamp, tx.RawData.Expiration = stamp, 60_000
	return tx
}

func indexRaw(t *testing.T, m *Manager, tx *core.Transaction) string {
	t.Helper()
	k, err := state.TransactionIndexKey(actuator.TxID(tx))
	if err != nil {
		t.Fatal(err)
	}
	return trcRaw(t, m, string(k))
}

func indexTrace(t *testing.T, m *Manager, r *indexEvents, txs ...*core.Transaction) string {
	t.Helper()
	var ids, heights, bills []string
	for _, tx := range txs {
		ids = append(ids, fmt.Sprintf("%x", actuator.TxID(tx)))
		heights = append(heights, indexRaw(t, m, tx))
	}
	for _, receipt := range r.fees {
		bills = append(bills, fmt.Sprintf("%x:%d:%d", receipt.TxID, receipt.Fee, receipt.FreeNetUsage))
	}
	view := activationView(t, m)
	return fmt.Sprintf("head=%d tip=%x depth=%d A=%s C=%s stocks=%v public=%d ids=%s index=%s batches=%v bills=%s vm=%d",
		m.Head().Num, m.Head().ID, m.db.Depth(), trcRaw(t, m, "a/"+string(addrA)), trcRaw(t, m, "a/"+string(addrC)),
		view.stocks, view.public.Usage, strings.Join(ids, ","), strings.Join(heights, ","), r.batches, strings.Join(bills, ","), len(r.vm))
}

func TestManagerLocalTxIDMatrix(t *testing.T) {
	for _, tc := range []struct {
		name      string
		next, ret bool
		reject    int
	}{
		{"different", false, false, -1}, {"same_block_again", false, false, -1},
		{"adjacent", false, false, 1}, {"separated", false, false, 2}, {"ret_only", false, true, 1},
		{"next_block", true, false, 0}, {"next_ret_only", true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent, r := indexManager(t)
			x, y := indexTransfer(t, 1), indexTransfer(t, 2)
			other := proto.Clone(x).(*core.Transaction)
			if tc.ret {
				other.Ret = []*core.Transaction_Result{{AssetIssueID: "abc"}}
				if bytes.Equal(enc(t, x), enc(t, other)) {
					t.Fatal("ret control must have different wire bytes")
				}
			}
			if !bytes.Equal(actuator.TxID(x), actuator.TxID(other)) || bytes.Equal(actuator.TxID(x), actuator.TxID(y)) {
				t.Fatal("bad identity controls")
			}
			height := int64(1)
			txs := []*core.Transaction{x, other}
			switch tc.name {
			case "different":
				txs[1] = y
			case "same_block_again":
				txs = txs[:1]
			case "separated":
				txs = []*core.Transaction{x, y, other}
			}
			if tc.next {
				if err := m.PushBlock(mkBlock(t, 1, parent, 1000, x)); err != nil {
					t.Fatal(err)
				}
				height, parent, txs = 2, m.Head().ID, []*core.Transaction{other}
			}
			b := mkBlock(t, height, parent, height*1000, txs...)
			id, err := block.ID(b)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "same_block_again" {
				if err := m.PushBlock(b); err != nil {
					t.Fatal(err)
				}
			}
			before, events, wire := trcState(t, m), indexTrace(t, m, r, x, y), enc(t, b)
			push := m.PushBlock(b)
			same := reflect.DeepEqual(before, trcState(t, m)) && events == indexTrace(t, m, r, x, y)
			t.Logf("matrix=%s same=%t %s error=%v", tc.name, same, indexTrace(t, m, r, x, y), push)
			if !bytes.Equal(wire, enc(t, b)) {
				t.Fatal("transaction or block mutated")
			}
			if tc.reject >= 0 {
				want := fmt.Sprintf("block %d tx %d: duplicate transaction %x", height, tc.reject, actuator.TxID(x))
				if push == nil || !strings.Contains(push.Error(), want) || !same || !bytes.Equal(m.Head().ID, parent) || m.khaos.Contains(id) {
					t.Fatalf("want %q without effects: %v", want, push)
				}
				return
			}
			n := int64(len(txs))
			if push != nil || m.Head().Num != 1 || len(r.batches) != 1 || len(r.fees) != len(txs) || bal(t, m, addrA) != 3_000_000-40*n ||
				bal(t, m, addrC) != 7+40*n || same != (tc.name == "same_block_again") || activationView(t, m).public.Usage != int64(len(enc(t, x))+64)*n {
				t.Fatalf("bad control: %v %+v", push, r)
			}
		})
	}
}
