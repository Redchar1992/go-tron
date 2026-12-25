package node

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func historyReject(t *testing.T, m *Manager, b *core.Block, reason string) {
	t.Helper()
	rows, depth, tip := trcState(t, m), m.db.Depth(), m.Head().ID
	m.SetReceiptSink(func(int64, []*actuator.Receipt) { t.Error("rejected VM delivery") })
	m.SetFeeReceiptSink(func(int64, []bandwidth.Receipt) { t.Error("rejected fee delivery") })
	defer m.SetReceiptSink(nil)
	defer m.SetFeeReceiptSink(nil)
	for i, run := range []func() error{
		func() error { return m.preExecuteTransaction(b.Transactions[0], chainIDPending(m)) },
		func() error { return m.PushBlock(b) },
	} {
		err := run()
		t.Logf("stage=%d rejected: %v", i, err)
		if err == nil || !strings.Contains(err.Error(), "BLOCKHASH pc=2 height=") || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected rejection for %s", reason)
		}
		if m.db.Depth() != depth || !bytes.Equal(m.Head().ID, tip) || !reflect.DeepEqual(trcState(t, m), rows) || m.khaos.Contains(historyOracle(t, b)) {
			t.Fatal("failed query changed head, ledger, index or fork tree")
		}
	}
}

// The current Manager has no persisted proof of a Java null capsule. Test
// just the actuator contract for that distinction, not a Manager outcome.
func TestBlockHashRepositoryNull(t *testing.T) {
	m := priceManager(t, "nile", db.NewMemKV(), historyCode(1))
	b := chainIDTrigger(t, m, 37)
	rows := trcState(t, m)
	parent := [32]byte(m.Head().ID)
	for _, tc := range []struct {
		name    string
		id      [32]byte
		empty   bool
		readErr error
		reason  string
	}{
		{"explicit-null", [32]byte{}, true, nil, ""},
		{"no-view", [32]byte{}, false, nil, "no local ancestor view"},
		{"unproven-zero", [32]byte{}, false, nil, "inconsistent ancestor evidence"},
		{"conflict", parent, true, nil, "inconsistent ancestor evidence"},
		{"read-failed", [32]byte{}, true, db.ErrNotFound, db.ErrNotFound.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := chainIDPending(m)
			if tc.name != "no-view" {
				ctx.AncestorID = func(height int64) ([32]byte, bool, error) {
					if height != 1 {
						t.Fatalf("unexpected query %d", height)
					}
					return tc.id, tc.empty, tc.readErr
				}
			}
			m.db.BuildSession()
			out, err := actuator.Apply(m.state, b.Transactions[0], ctx)
			m.db.Revoke()
			t.Logf("receipts=%d err=%v", len(out.Receipts), err)
			if !reflect.DeepEqual(rows, trcState(t, m)) {
				t.Fatal("leaked writes")
			}
			if tc.reason != "" {
				if err == nil || !strings.Contains(err.Error(), tc.reason) || len(out.Receipts) != 0 {
					t.Fatal("unproven zero accepted")
				}
				return
			}
			if err != nil || len(out.Receipts) != 1 || out.Receipts[0].Result != "SUCCESS" ||
				out.Receipts[0].BaseEnergy != 36 || !bytes.Equal(out.Receipts[0].Return, make([]byte, 32)) {
				t.Fatal("explicit null not returned as one zero word")
			}
		})
	}
}

func TestManagerBlockHashMissing(t *testing.T) {
	root, id := chainIDRoot(t, "nile")
	m := NewManager(db.NewDatabase(db.NewMemKV()), 1)
	if err := m.Start(root); err != nil {
		t.Fatal(err)
	}
	// The outer DELEGATECALL pops the success bit and returns its output.
	// A history failure must still be fatal, not a zero-valued success.
	seedChainIDContract(t, m, priceCall(0xf4))
	if err := m.state.Contracts.PutCode(addrB, historyCode(1)); err != nil {
		t.Fatal(err)
	}
	first := historyBlock(t, 1, id, 3000)
	second := historyBlock(t, 2, historyOracle(t, first), 6000)
	third := historyBlock(t, 3, historyOracle(t, second), 9000)
	for _, b := range []*core.Block{first, second, third} {
		if err := m.PushBlock(b); err != nil {
			t.Fatal(err)
		}
	}
	want := historyOracle(t, first)
	if m.khaos.Contains(want) {
		t.Fatal("ancestor not pruned")
	}
	b := chainIDTrigger(t, m, 37)
	historyReject(t, m, b, "no local block history")
	for _, tc := range []struct {
		name   string
		row    *core.Block
		err    error
		reason string
	}{
		{"unknown", nil, db.ErrNotFound, "local history read"},
		{"io", nil, errors.New("history unavailable"), "history unavailable"},
		{"nil-without-proof", nil, nil, "missing or wrong-height"},
		{"wrong-height", second, nil, "missing or wrong-height"},
		{"other-fork", historyBlock(t, 1, id, 3100), nil, "header ID mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m.SetHistoricalBlockReader(func(key []byte) (*core.Block, error) {
				if !bytes.Equal(key, want) {
					t.Fatalf("lookup %x", key)
				}
				return tc.row, tc.err
			})
			historyReject(t, m, b, tc.reason)
		})
	}
	m.SetHistoricalBlockReader(func(key []byte) (*core.Block, error) {
		if !bytes.Equal(key, want) {
			t.Fatalf("lookup %x", key)
		}
		return first, nil
	})
	// 6 pushes + 40 CALL + 3 memory + POP + 6 return + 36 child.
	priceRun(t, m, b, want, 0, -1, 105, 105, 100)
}

func TestManagerBlockHashCheckpointGap(t *testing.T) {
	// Only a synthetic checkpoint-shaped read view. A parent hash alone is
	// not an older capsule, even when unrelated local history is available.
	older := historyBlock(t, 6, make([]byte, 32), 6000)
	root := historyBlock(t, 7, historyOracle(t, older), 7000)
	m := NewManager(db.NewDatabase(&chainIDPoints{KV: db.NewMemKV()}), 0)
	if err := m.Start(root); err != nil {
		t.Fatal(err)
	}
	m.SetHistoricalBlockReader(func([]byte) (*core.Block, error) { t.Fatal("crossed checkpoint boundary"); return older, nil })
	seedChainIDContract(t, m, historyCode(6))
	b := chainIDTrigger(t, m, 37)
	historyReject(t, m, b, "checkpoint history not provided")
	if err := m.state.Contracts.PutCode(addrC, historyCode(7)); err != nil {
		t.Fatal(err)
	}
	// The retained parent resolves, but its output store has no cost point.
	memoryReject(t, m, b, "opcode=0x52 pc=5", "checkpoint: missing "+memoryProposal)
	putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
	// Four PUSH1 12 + BLOCKHASH 20 + expansion 3 + MSTORE 1.
	priceRun(t, m, b, historyOracle(t, root), 0, -1, 36, 36, 100)
}

func TestManagerBlockHashSnapshot(t *testing.T) {
	older := historyBlock(t, 6, make([]byte, 32), 6000)
	known := historyOracle(t, historyBlock(t, 7, historyOracle(t, older), 7000))
	// StartAt permits synthetic headers: height and pinned ID are known,
	// but the synthetic parent bytes cannot extend that trust.
	substitute := historyBlock(t, 7, historyOracle(t, older), 7111)
	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	m.EnableReplayProvisioning()
	if err := m.StartAt(substitute, known); err != nil {
		t.Fatal(err)
	}
	m.SetHistoricalBlockReader(func([]byte) (*core.Block, error) { t.Fatal("used unauthenticated link"); return older, nil })
	seedChainIDContract(t, m, historyCode(6))
	b := chainIDTrigger(t, m, 37)
	historyReject(t, m, b, "invalid parent ID at #6")
	if err := m.state.Contracts.PutCode(addrC, historyCode(7)); err != nil {
		t.Fatal(err)
	}
	priceRun(t, m, b, known, 0, -1, 36, 36, 100)
}

func TestManagerBlockHashFork(t *testing.T) {
	root, gid := chainIDRoot(t, "nile")
	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	if err := m.Start(root); err != nil {
		t.Fatal(err)
	}
	seedChainIDContract(t, m, historyWords([]byte{1}, []byte{2}))
	a1 := historyBlock(t, 1, gid, 3000)
	if err := m.PushBlock(a1); err != nil {
		t.Fatal(err)
	}
	a2 := chainIDTrigger(t, m, 37)
	priceRun(t, m, a2, append(historyOracle(t, a1), make([]byte, 32)...), 0, -1, 66, 66, 100)
	tip, rows := m.Head().ID, trcState(t, m)
	b1 := historyBlock(t, 1, gid, 3100)
	tx := a2.Transactions[0] // legal re-entry after dropping a2
	b2 := historyBlock(t, 2, historyOracle(t, b1), 6100, tx)
	var got []*actuator.Receipt
	var fees []bandwidth.Receipt
	m.SetReceiptSink(func(_ int64, r []*actuator.Receipt) { got = append(got, r...) })
	m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = append(fees, r...) })
	for _, b := range []*core.Block{b1, b2} {
		if err := m.PushBlock(b); err != nil {
			t.Fatal(err)
		}
	}
	// A late duplicate aborts the attempted promotion after b2 executed.
	bad := historyBlock(t, 3, historyOracle(t, b2), 9100, tx)
	err := m.PushBlock(bad)
	t.Logf("late rejection: %v", err)
	if err == nil || !strings.Contains(err.Error(), "duplicate transaction") || len(got)+len(fees) != 0 ||
		!bytes.Equal(m.Head().ID, tip) || !reflect.DeepEqual(rows, trcState(t, m)) || m.khaos.Contains(historyOracle(t, bad)) {
		t.Fatal("failed promotion leaked effects or replaced old branch")
	}
	// Pending still sees a1/a2 (not the same-height b1/b2).
	next := chainIDTrigger(t, m, 37).Transactions[0]
	dry, err := m.simulateTransaction(next, chainIDPending(m))
	if err != nil || len(dry) != 1 || !bytes.Equal(dry[0].Return, append(historyOracle(t, a1), historyOracle(t, a2)...)) ||
		!reflect.DeepEqual(rows, trcState(t, m)) {
		t.Fatalf("old branch not restored: %v", err)
	}
	t.Logf("branch=A after rollback head=%x pending=%x", tip, dry[0].Return)
	b3 := historyBlock(t, 3, historyOracle(t, b2), 9100, next)
	if err := m.PushBlock(b3); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || len(fees) != 2 || !bytes.Equal(m.Head().ID, historyOracle(t, b3)) || bal(t, m, addrA) != 1_000_000_000-2*6600 {
		t.Fatal("retry did not commit exactly the two elected transactions")
	}
	for i, last := range [][]byte{make([]byte, 32), historyOracle(t, b2)} {
		want := append(historyOracle(t, b1), last...)
		r := got[i]
		t.Logf("branch=B height=%d result=%s words=%x used=%d fee=%d", 2+i, r.Result, r.Return, r.BaseEnergy, r.Energy.EnergyFee)
		if r.Result != "SUCCESS" || r.BaseEnergy != 66 || r.Energy.EnergyFee != 6600 || !bytes.Equal(r.Return, want) {
			t.Fatalf("wrong ancestry at #%d", 2+i)
		}
	}
}

func TestManagerBlockHashJournal(t *testing.T) {
	// ReplaySuffix installs the final Khaos tip before executing #2.
	// Neither the live view nor a cold replay may expose #2 to itself.
	store := db.NewMemKV()
	journalSeed(t, store, 0)
	live, delivered := journalOpen(t, store)
	seedChainIDContract(t, live.manager, historyWords([]byte{1}, []byte{2}))
	putMemoTestProperty(t, live.manager.state.Properties, "ENERGY_FEE", 100)
	first := historyBlock(t, 1, live.manager.Head().ID, 3000)
	journalPush(t, live, first)
	if err := live.checkpointJournal(); err != nil {
		t.Fatal(err)
	}
	stocks := memoFeeStocks(t, live.manager)
	second := chainIDTrigger(t, live.manager, 37)
	journalPush(t, live, second)
	third := chainIDTrigger(t, live.manager, 37)
	journalPush(t, live, third)
	saved := journalScan(t, store, nil)
	cold, replayed := journalOpen(t, store)
	if !bytes.Equal(cold.manager.Head().ID, historyOracle(t, first)) {
		t.Fatal("journal tip mistaken for the committed base")
	}
	for i := 0; i < 2; i++ {
		if err := cold.recoverJournal(); err != nil {
			t.Fatal(err)
		}
	}
	stocks[0] += 2 * 6600
	if !reflect.DeepEqual(saved, journalScan(t, store, nil)) ||
		!reflect.DeepEqual(trcState(t, cold.manager), trcState(t, live.manager)) ||
		!bytes.Equal(cold.manager.Head().ID, historyOracle(t, third)) ||
		bal(t, cold.manager, addrA) != 1_000_000_000-2*6600 || memoFeeStocks(t, cold.manager) != stocks {
		t.Fatal("replay changed the decision, ledger, tip or total charge")
	}
	for i, events := range []*indexEvents{delivered, replayed} {
		if len(events.vm) != 2 || len(events.fees) != 2 {
			t.Fatalf("run %d: VM=%d fees=%d", i, len(events.vm), len(events.fees))
		}
		for j, last := range [][]byte{make([]byte, 32), historyOracle(t, second)} {
			r := events.vm[j]
			t.Logf("journal run=%d height=%d result=%s words=%x used=%d fee=%d", i, 2+j, r.Result, r.Return, r.BaseEnergy, r.Energy.EnergyFee)
			if r.Result != "SUCCESS" || r.BaseEnergy != 66 || r.Energy.EnergyFee != 6600 || !bytes.Equal(r.Return, append(historyOracle(t, first), last...)) {
				t.Fatalf("incorrect BLOCKHASH on run %d at #%d", i, j+2)
			}
		}
	}
}
