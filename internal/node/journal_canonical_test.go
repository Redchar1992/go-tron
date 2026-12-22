package node

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Prepare a committed genesis and a fresh instance of only the logic methods:
// no Node.Start/Stop, no storage engine, networking, or signing.
func journalOpen(t *testing.T, store db.KV) (*Node, *indexEvents) {
	t.Helper()
	database := db.NewDatabase(store)
	n := &Node{cfg: &config.Config{}, committed: store, database: database, manager: NewManager(database, 0),
		log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := n.bootstrapChain(); err != nil {
		t.Fatal(err)
	}
	n.manager.SetBlockJournalSink(func(prev []byte, accepted []*core.Block) error {
		return persistJournalSuffix(store, prev, accepted)
	})
	r := new(indexEvents)
	n.manager.SetFeeReceiptSink(func(h int64, rows []bandwidth.Receipt) {
		r.batches = append(r.batches, h)
		r.fees = append(r.fees, rows...)
	})
	n.manager.SetReceiptSink(func(_ int64, rows []*actuator.Receipt) { r.vm = append(r.vm, rows...) })
	return n, r
}

func journalSeed(t *testing.T, store db.KV, memo int64) {
	t.Helper()
	m, _, _ := indexManager(t)
	putMemoTestProperty(t, m.state.Properties, "MEMO_FEE", memo)
	for _, row := range trcState(t, m) {
		if err := store.Put(row.Key, row.Value); err != nil {
			t.Fatal(err)
		}
	}
	b := m.Head().Block
	if err := persistChainRoot(store, b); err != nil {
		t.Fatal(err)
	}
	if err := persistChainHead(store, b); err != nil {
		t.Fatal(err)
	}
}

func journalScan(t *testing.T, store db.KV, prefix []byte) []db.KVPair {
	t.Helper()
	rows, err := store.Scan(prefix)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func journalTrace(t *testing.T, n *Node, r *indexEvents, txs ...*core.Transaction) string {
	t.Helper()
	return fmt.Sprintf("%s coverage=%s retained=%d legacy=%d",
		indexTrace(t, n.manager, r, txs...), trcRaw(t, n.manager, localTxIndexTip),
		len(journalScan(t, n.committed, chainBlockPrefix)), len(journalScan(t, n.committed, []byte("meta/chain/journal/"))))
}

func TestJournalCanonicalMatrix(t *testing.T) {
	for _, mode := range []string{"linear", "repush", "duplicate_inside", "duplicate_next", "retry", "reverse_order_tie"} {
		t.Run(mode, func(t *testing.T) {
			store := db.NewMemKV()
			journalSeed(t, store, 0)
			n, r := journalOpen(t, store)
			gen := n.manager.Head().ID
			x, y := indexTransfer(t, 1), indexTransfer(t, 2)
			b1 := mkBlock(t, 1, gen, 1000, x)
			other1 := mkBlock(t, 1, gen, 1020, y)
			id1 := localBlockID(t, b1)
			b2 := mkBlock(t, 2, id1, 2000, y)
			bad := mkBlock(t, 2, id1, 2000, x)
			// Ensure the earlier implementation's height+ID sorting visits the
			// rejected sibling first, independently of the observed exec order.
			if bytes.Compare(localBlockID(t, b2), localBlockID(t, bad)) < 0 {
				// Keep the good/bad raw identities, with a separate valid
				// timestamp selecting the intended collision-free branch.
				b2, bad = mkBlock(t, 2, id1, 2100, y), mkBlock(t, 2, id1, 2100, x)
			}
			want := b1
			wantTx := 1
			push := func(b *core.Block) {
				t.Helper()
				if err := n.manager.PushBlock(b); err != nil {
					t.Fatal(err)
				}
			}
			var rejection error
			switch mode {
			case "linear":
				push(b1)
				push(b2)
				want, wantTx = b2, 2
			case "repush":
				push(b1)
				push(b1)
			case "duplicate_inside":
				rejection = n.manager.PushBlock(mkBlock(t, 1, gen, 1000, x, x))
				want, wantTx = n.manager.Head().Block, 0
				if n.manager.Head().Num != 0 {
					t.Fatal("duplicate advanced head")
				}
			case "duplicate_next", "retry":
				push(b1)
				rejection = n.manager.PushBlock(bad)
				if mode == "retry" {
					push(b2)
					want, wantTx = b2, 2
				}
			case "reverse_order_tie":
				if bytes.Compare(id1, localBlockID(t, other1)) < 0 {
					b1, other1 = other1, b1
				}
				push(b1)
				push(other1)
				want = b1
			}
			if mode == "duplicate_inside" || mode == "duplicate_next" || mode == "retry" {
				if rejection == nil || !strings.Contains(rejection.Error(), "duplicate transaction") {
					t.Fatalf("fixture did not reject duplicate: %v", rejection)
				}
			}
			wantID := localBlockID(t, want)
			if !bytes.Equal(n.manager.Head().ID, wantID) || bal(t, n.manager, addrC) != 7+int64(40*wantTx) ||
				len(r.fees) != wantTx {
				t.Fatal("bad live fixture")
			}
			liveRows, committed := trcState(t, n.manager), journalScan(t, store, nil)
			t.Logf("matrix=%s phase=live %s rejection=%v", mode, journalTrace(t, n, r, x, y), rejection)
			cold, rr := journalOpen(t, store)
			err := cold.recoverJournal()
			unchanged := reflect.DeepEqual(committed, journalScan(t, store, nil))
			t.Logf("matrix=%s phase=recovered %s unchanged=%t recovery=%v", mode, journalTrace(t, cold, rr, x, y), unchanged, err)
			if err != nil || !unchanged || !bytes.Equal(cold.manager.Head().ID, wantID) || !reflect.DeepEqual(liveRows, trcState(t, cold.manager)) ||
				!reflect.DeepEqual(r, rr) || len(journalScan(t, store, chainBlockPrefix)) != 1+int(want.GetBlockHeader().GetRawData().GetNumber()) {
				t.Fatalf("recovery did not preserve accepted chain at %x: %v", wantID, err)
			}
		})
	}
}
