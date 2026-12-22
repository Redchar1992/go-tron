package node

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/khaos"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func TestManagerLocalTxIDCoverage(t *testing.T) {
	for _, mode := range []string{"legacy", "pruned_index", "wrong_tip", "filtered", "gap"} {
		t.Run(mode, func(t *testing.T) {
			m, root, r := indexManager(t)
			x, y := indexTransfer(t, 1), indexTransfer(t, 2)
			want := "missing coverage"
			switch mode {
			case "legacy":
				m.khaos = khaos.New(0)
				if err := m.Start(mkBlock(t, 7, root, 7000, x)); err != nil {
					t.Fatal(err)
				}
			case "pruned_index", "wrong_tip", "filtered":
				if mode == "filtered" {
					m.SetReplayExecutionFilter(func(*core.Transaction) bool { return false })
				}
				if err := m.PushBlock(mkBlock(t, 1, root, 1000, x)); err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "pruned_index":
					if err := m.db.Delete([]byte(localTxIndexTip)); err != nil {
						t.Fatal(err)
					}
				case "wrong_tip":
					if err := m.db.Put([]byte(localTxIndexTip), localBlockID(t, mkBlock(t, 1, root, 1001, x))); err != nil {
						t.Fatal(err)
					}
					want = "coverage does not match"
				case "filtered":
					m.SetReplayExecutionFilter(nil)
					if indexRaw(t, m, x) != "-" || trcRaw(t, m, localTxIndexTip) != "-" || len(r.fees) != 0 {
						t.Fatal("filter claimed coverage")
					}
				}
			case "gap":
				want = "index gap"
			}
			n := m.Head().Num + 1
			before, events := trcState(t, m), indexTrace(t, m, r, x, y)
			if mode == "gap" {
				n++
			} else if err := m.preExecuteTransaction(y, actuator.BlockContext{Number: n, Timestamp: n * 1000}); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("untrusted pre-execution: %v", err)
			}
			err := m.PushBlock(mkBlock(t, n, m.Head().ID, n*1000, y))
			if err == nil || !strings.Contains(err.Error(), want) || !reflect.DeepEqual(before, trcState(t, m)) || events != indexTrace(t, m, r, x, y) {
				t.Fatalf("unknown history treated as absence: %v", err)
			}
			t.Logf("coverage=%s error=%v", mode, err)
		})
	}
}

func TestManagerLocalTxIDRetention(t *testing.T) {
	m, root, r := indexManager(t)
	g := m.Head().Block
	m.khaos = khaos.New(1)
	if err := m.khaos.Start(g); err != nil {
		t.Fatal(err)
	}
	x := indexTransfer(t, 1)
	one := mkBlock(t, 1, root, 1000, x)
	for _, b := range []*core.Block{one, mkBlock(t, 2, localBlockID(t, one), 2000)} {
		if err := m.PushBlock(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.CommitApplied(); err != nil {
		t.Fatal(err)
	} // MemKV only
	if err := m.PushBlock(mkBlock(t, 3, m.Head().ID, 3000)); err != nil {
		t.Fatal(err)
	}
	if m.khaos.Contains(localBlockID(t, one)) {
		t.Fatal("expected #1 outside Khaos window")
	}
	err := m.PushBlock(mkBlock(t, 4, m.Head().ID, 4000, x))
	if err == nil || !strings.Contains(err.Error(), "block 4 tx 0: duplicate transaction") || len(r.fees) != 1 || m.Head().Num != 3 || m.db.Depth() != 1 {
		t.Fatalf("lost committed inclusion: %v", err)
	}
	assertLocalIndex(t, m, []*core.Transaction{x}, 1)
}

func TestManagerLocalTxIDCommittedFork(t *testing.T) {
	m, root, r := indexManager(t)
	x, y := indexTransfer(t, 1), indexTransfer(t, 2)
	if err := m.PushBlock(mkBlock(t, 1, root, 1000, x)); err != nil {
		t.Fatal(err)
	}
	if err := m.CommitApplied(); err != nil {
		t.Fatal(err)
	}
	before, events := trcState(t, m), indexTrace(t, m, r, x, y)
	side := mkBlock(t, 1, root, 1100, y)
	if err := m.PushBlock(side); err != nil {
		t.Fatal(err)
	}
	err := m.PushBlock(mkBlock(t, 2, localBlockID(t, side), 2100, x))
	if err == nil || !strings.Contains(err.Error(), "outside revocable state") || !reflect.DeepEqual(before, trcState(t, m)) || events != indexTrace(t, m, r, x, y) {
		t.Fatalf("switched below committed boundary: %v", err)
	}
}

// Inject a missing observation, not a negative observation.
type indexFaultKV struct {
	*db.MemKV
	fault   error
	lookups int
}

func (k *indexFaultKV) Has(key []byte) (bool, error) {
	if bytes.HasPrefix(key, []byte("txi/")) {
		k.lookups++
		if k.fault != nil {
			return false, k.fault
		}
	}
	return k.MemKV.Has(key)
}

func TestManagerLocalTxIDLookupError(t *testing.T) {
	m, root, r := indexManager(t)
	store := &indexFaultKV{MemKV: db.NewMemKV(), fault: errors.New("unavailable transaction index row")}
	for _, p := range trcState(t, m) {
		if err := store.Put(p.Key, p.Value); err != nil {
			t.Fatal(err)
		}
	}
	m.db = db.NewDatabase(store)
	m.state = state.New(m.db)
	x := indexTransfer(t, 1)
	b := mkBlock(t, 1, root, 1000, x)
	before := trcState(t, m)
	if err := m.PushBlock(b); !errors.Is(err, store.fault) || !strings.Contains(err.Error(), "block 1 tx 0") || !reflect.DeepEqual(before, trcState(t, m)) || len(r.fees) != 0 || m.Head().Num != 0 || store.lookups != 1 {
		t.Fatalf("read error: %v", err)
	}
	store.fault = nil
	if err := m.PushBlock(b); err != nil || len(r.fees) != 1 || store.lookups != 2 {
		t.Fatalf("corrected lookup: %v", err)
	}
	assertLocalIndex(t, m, []*core.Transaction{x}, 1)
}

func TestManagerLocalTxIDIsolation(t *testing.T) {
	for _, lane := range []string{"provider", "provision", "full_no_fees"} {
		t.Run(lane, func(t *testing.T) {
			m, root, _ := indexManager(t)
			switch lane {
			case "provider":
				m.SetStateProvider(struct{ actuator.StateProvider }{})
			case "provision":
				m.EnableReplayProvisioning()
			case "full_no_fees":
				m.DisableFeeAccounting()
			}
			x := indexTransfer(t, 1)
			if err := m.PushBlock(mkBlock(t, 1, root, 1000, x)); err != nil {
				t.Fatal(err)
			}
			if lane == "full_no_fees" {
				assertLocalIndex(t, m, []*core.Transaction{x}, 1)
			} else if indexRaw(t, m, x) != "-" || trcRaw(t, m, localTxIndexTip) != "-" {
				t.Fatal("diagnostic wrote local index")
			}
		})
	}
	t.Run("component_overlay", func(t *testing.T) {
		// No Snapshot: any attempt to actually read from it is a test failure.
		src := &checkpointOverlay{read: map[string]bool{}, writes: map[string]db.Mutation{}}
		m := NewManager(db.NewDatabase(src), 0)
		if m.usesLocalTxIndex() || len(src.read) != 0 || len(src.writes) != 0 {
			t.Fatal("local index would contaminate a native component comparison")
		}
	})
	// Exercise native store primitives, not signed checkpoint admission.
	t.Run("native_rows", func(t *testing.T) {
		store := &indexFaultKV{MemKV: db.NewMemKV(), fault: errors.New("unobserved trans row")}
		m := NewManager(db.NewDatabase(store), 0)
		m.checkpointAdmission = true
		tx := indexTransfer(t, 1)
		id := actuator.TxID(tx)
		if m.usesLocalTxIndex() || !errors.Is(m.state.RequireUnseenTransaction(id), store.fault) {
			t.Fatal("native missing read bypassed")
		}
		store.fault = nil
		m.db.BuildSession()
		if err := m.state.RequireUnseenTransaction(id); err != nil {
			t.Fatal(err)
		}
		if err := m.state.IndexTransaction(9, id); err != nil {
			t.Fatal(err)
		}
		if err := m.state.SaveRecentTransactions(9, [][]byte{id}); err != nil {
			t.Fatal(err)
		}
		if err := m.state.RequireUnseenTransaction(id); err == nil || !strings.Contains(err.Error(), "duplicate transaction") || indexRaw(t, m, tx) != "0000000000000009" || trcRaw(t, m, "rti/\x00\x09") == "-" || len(trcState(t, m)) != 2 {
			t.Fatalf("native index/ring mismatch: %v", err)
		}
		m.db.Revoke()
		if len(trcState(t, m)) != 0 {
			t.Fatal("native rows escaped")
		}
	})
}
