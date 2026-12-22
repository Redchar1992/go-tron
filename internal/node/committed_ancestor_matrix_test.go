package node

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func ancestorTxKey(t *testing.T, tx *core.Transaction) []byte {
	t.Helper()
	key, err := state.TransactionIndexKey(actuator.TxID(tx))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestCommittedAncestorStartupMatrix(t *testing.T) {
	for _, mode := range []string{
		"healthy", "duplicate", "missing-old", "zero-old", "wrong-old", "short-old", "missing-head", "restored",
	} {
		t.Run(mode, func(t *testing.T) {
			s := db.NewMemKV()
			journalSeed(t, s, 0)
			live, _ := journalOpen(t, s)
			x, y, z := indexTransfer(t, 1), indexTransfer(t, 2), indexTransfer(t, 3)
			one := journalPush(t, live, mkBlock(t, 1, live.manager.Head().ID, 3000, x))
			two := journalPush(t, live, mkBlock(t, 2, one, 6000, y))
			if err := live.checkpointJournal(); err != nil {
				t.Fatal(err)
			}
			k, k2 := ancestorTxKey(t, x), ancestorTxKey(t, y)
			raw, err := s.Get(k)
			if err != nil || !bytes.Equal(raw, binary.BigEndian.AppendUint64(nil, 1)) || bal(t, live.manager, addrC) != 87 {
				t.Fatalf("invalid committed fixture: %x %v", raw, err)
			}
			switch mode {
			case "missing-old":
				journalDel(t, s, k)
			case "zero-old":
				journalSet(t, s, k, make([]byte, 8))
			case "wrong-old":
				journalSet(t, s, k, binary.BigEndian.AppendUint64(nil, 2))
			case "short-old":
				journalSet(t, s, k, raw[:7])
			case "missing-head":
				journalDel(t, s, k2)
			case "restored":
				journalDel(t, s, k)
				journalSet(t, s, k, raw)
			}
			frozen := journalScan(t, s, nil)
			n := unopenedLedger(t, &config.Config{})
			openErr := n.openCommittedLedger(s)
			unchanged := reflect.DeepEqual(frozen, journalScan(t, s, nil))
			t.Logf("matrix=%s phase=open published=%t base=%x oldBlock=%x oldID=%x oldRow=%s headRow=%s coverage=%s A=%s C=%s unchanged=%t err=%v",
				mode, n.Manager() != nil, two, one, actuator.TxID(x), bootstrapRow(t, s, k), bootstrapRow(t, s, k2),
				bootstrapRow(t, s, []byte(localTxIndexTip)), bootstrapRow(t, s, append([]byte("a/"), addrA...)),
				bootstrapRow(t, s, append([]byte("a/"), addrC...)), unchanged, openErr)
			if !unchanged {
				t.Fatal("cold load wrote the checkpoint")
			}
			bad := mode != "healthy" && mode != "duplicate" && mode != "restored"
			if openErr != nil {
				id, tx := one, x
				if mode == "missing-head" {
					id, tx = two, y
				}
				if !bad || n.Manager() != nil || n.committed != nil || n.database != nil ||
					!strings.Contains(openErr.Error(), fmt.Sprintf("%x", id)) ||
					!strings.Contains(openErr.Error(), fmt.Sprintf("%x", actuator.TxID(tx))) {
					t.Fatalf("unexpected readiness or missing diagnostic: %v", openErr)
				}
				return
			}
			m := n.Manager()
			if m == nil || !bytes.Equal(m.Head().ID, two) || bal(t, m, addrC) != 87 {
				t.Fatal("open did not attach at the committed head")
			}
			r := new(indexEvents)
			m.SetFeeReceiptSink(func(h int64, fees []bandwidth.Receipt) {
				r.batches = append(r.batches, h)
				r.fees = append(r.fees, fees...)
			})
			m.SetReceiptSink(func(_ int64, rows []*actuator.Receipt) { r.vm = append(r.vm, rows...) })
			tx := x // only reproduce duplicate admission in this unsigned MemKV fixture
			if mode == "healthy" || mode == "restored" {
				tx = z
			}
			b := mkBlock(t, 3, two, 9000, tx)
			pushErr := m.PushBlock(b)
			t.Logf("matrix=%s phase=push %s balanceC=%d err=%v", mode, indexTrace(t, m, r, x, y, z), bal(t, m, addrC), pushErr)
			if bad {
				t.Fatal("inconsistent retained index was admitted")
			}
			if mode == "duplicate" {
				if pushErr == nil || !strings.Contains(pushErr.Error(), "block 3 tx 0: duplicate transaction") ||
					!bytes.Equal(m.Head().ID, two) || len(r.fees) != 0 || len(r.vm) != 0 ||
					bal(t, m, addrC) != 87 || !reflect.DeepEqual(frozen, journalScan(t, s, nil)) {
					t.Fatalf("healthy store lost the duplicate guard: %v", pushErr)
				}
				return
			}
			if pushErr != nil {
				t.Fatal(pushErr)
			}
			post := trcState(t, m)
			journalPush(t, n, b)
			if !reflect.DeepEqual(post, trcState(t, m)) || len(r.fees) != 1 || len(r.vm) != 0 ||
				m.Head().Num != 3 || bal(t, m, addrC) != 127 || bal(t, m, addrA) != 2_999_880 {
				t.Fatal("valid continuation was lost or executed twice")
			}
			assertLocalIndex(t, m, []*core.Transaction{x, y, z}, 1, 2, 3)
		})
	}
}
