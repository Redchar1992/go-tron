package node

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/genesis"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

type committedFixture struct {
	kv         *journalMemory
	live       *Node
	root, head *core.Block
	tx         *core.Transaction
	txi        []byte
}

func newCommittedFixture(t *testing.T) committedFixture {
	t.Helper()
	s := journalMemoStore(t)
	live, _ := journalOpen(t, s)
	root := live.manager.Head()
	tx := journalMemoTx(t, 1)
	b := mkBlock(t, 1, root.ID, 100, tx)
	journalPush(t, live, b)
	if err := live.checkpointJournal(); err != nil {
		t.Fatal(err)
	}
	key, err := state.TransactionIndexKey(actuator.TxID(tx))
	if err != nil {
		t.Fatal(err)
	}
	return committedFixture{kv: s, live: live, root: root.Block, head: b, tx: tx, txi: key}
}

func legacyCommittedFixture(t *testing.T, f committedFixture) *db.MemKV {
	t.Helper()
	legacy := db.NewMemKV()
	headKey := storedBlockKey(localBlockID(t, f.head))
	for _, row := range journalScan(t, f.kv, nil) {
		// A synthetic pre-retention, pre-index image, not an in-place repair.
		if string(row.Key) != localTxIndexTip && !bytes.Equal(row.Key, f.txi) && !bytes.Equal(row.Key, headKey) {
			journalSet(t, legacy, row.Key, row.Value)
		}
	}
	return legacy
}

func TestCommittedBoundaryRejectsBeforePublication(t *testing.T) {
	for _, tc := range []struct{ name, reason string }{
		{"missing-head", "missing committed chain head"},
		{"old-head", "does not match committed head"},
		{"same-height-other-head", "does not match committed head"},
		{"missing-tip-with-rows", "rows but no coverage marker"},
		{"missing-head-txi", "index row"},
		{"truncated-head-txi", "invalid height encoding"},
		{"wrong-head-txi-height", "invalid height encoding"},
		{"wrong-clock", "committed header timestamp 0 conflicts"},
		{"missing-clock-indexed", "missing its header timestamp"},
		{"missing-retained-head", "indexed checkpoint is missing retained head"},
		{"wrong-genesis-ancestor", "instead of base"},
		{"orphan-head", "head exists without a chain root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommittedFixture(t)
			s := f.kv
			switch tc.name {
			case "missing-head":
				journalDel(t, s, chainHeadKey)
			case "old-head":
				journalSet(t, s, chainHeadKey, enc(t, f.root))
			case "same-height-other-head":
				// Both candidate bodies are valid and have the same height,
				// root, and timestamp; only their complete IDs differ.
				other := mkBlock(t, 1, localBlockID(t, f.root), 100, journalMemoTx(t, 2))
				journalBody(t, s, other)
				journalSet(t, s, chainHeadKey, enc(t, other))
			case "missing-tip-with-rows":
				journalDel(t, s, []byte(localTxIndexTip))
			case "missing-head-txi":
				journalDel(t, s, f.txi)
			case "truncated-head-txi":
				journalSet(t, s, f.txi, []byte{1})
			case "wrong-head-txi-height":
				journalSet(t, s, f.txi, []byte{0, 0, 0, 0, 0, 0, 0, 2})
			case "wrong-clock":
				journalSet(t, s, []byte("p/LATEST_BLOCK_HEADER_TIMESTAMP"), make([]byte, 8))
			case "missing-clock-indexed":
				journalDel(t, s, []byte("p/LATEST_BLOCK_HEADER_TIMESTAMP"))
			case "missing-retained-head":
				journalDel(t, s, storedBlockKey(localBlockID(t, f.head)))
			case "wrong-genesis-ancestor":
				journalSet(t, s, chainRootKey, enc(t, mkBlock(t, 0, nil, 99)))
			case "orphan-head":
				journalDel(t, s, chainRootKey)
			}
			before, writes := journalScan(t, s, nil), s.writes
			cold := unopenedLedger(t, &config.Config{})
			err := cold.openCommittedLedger(s)
			if err == nil || !strings.Contains(err.Error(), tc.reason) || cold.Manager() != nil ||
				cold.database != nil || cold.committed != nil || s.writes != writes || !reflect.DeepEqual(before, journalScan(t, s, nil)) {
				t.Fatalf("readiness escaped the committed gate: %v", err)
			}
			t.Logf("handoff=%s published=%t coverage=%s txi=%s writes=%d err=%v", tc.name, cold.Manager() != nil,
				bootstrapRow(t, s, []byte(localTxIndexTip)), bootstrapRow(t, s, f.txi), s.writes-writes, err)
		})
	}
}

type committedReadFault struct {
	db.KV
	get, scan string
	cause     error
}

func (s committedReadFault) Get(k []byte) ([]byte, error) {
	if string(k) == s.get {
		return nil, s.cause
	}
	return s.KV.Get(k)
}

func (s committedReadFault) Scan(k []byte) ([]db.KVPair, error) {
	if string(k) == s.scan {
		return nil, s.cause
	}
	return s.KV.Scan(k)
}

func TestCommittedBoundaryReadErrors(t *testing.T) {
	f := newCommittedFixture(t)
	for _, tc := range []struct {
		name, key, prefix, reason string
	}{
		{"root", string(chainRootKey), "-", "read chain root"},
		{"head", string(chainHeadKey), "-", "read chain head"},
		{"coverage", localTxIndexTip, "-", "read committed transaction index coverage"},
		{"head-clock", "p/LATEST_BLOCK_HEADER_TIMESTAMP", "-", "read committed header timestamp"},
		{"txi", string(f.txi), "-", "index row"},
		{"retained", string(storedBlockKey(localBlockID(t, f.head))), "-", "load canonical ancestor"},
		{"journal", string(canonicalJournalKey), "-", "read canonical journal"},
		{"legacy-range", "-", "txi/", "uncovered committed transaction-index rows"},
		{"empty-range", "-", "", "verify rootless store is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var store db.KV = f.kv
			if tc.name == "legacy-range" {
				store = legacyCommittedFixture(t, f)
			} else if tc.name == "empty-range" {
				store = db.NewMemKV()
			}
			before := journalScan(t, store, nil)
			cause := errors.New("controlled read error")
			fault := committedReadFault{KV: store, get: tc.key, scan: tc.prefix, cause: cause}
			cold := unopenedLedger(t, &config.Config{})
			err := cold.openCommittedLedger(fault)
			if !errors.Is(err, cause) || !strings.Contains(err.Error(), tc.reason) || cold.Manager() != nil ||
				cold.database != nil || cold.committed != nil || !reflect.DeepEqual(before, journalScan(t, store, nil)) {
				t.Fatalf("read fault treated as absence or published: %v", err)
			}
			t.Logf("readFault=%s published=%t err=%v", tc.name, cold.Manager() != nil, err)
		})
	}
}

func TestCommittedBoundaryGenesisAndLegacy(t *testing.T) {
	t.Run("fresh", func(t *testing.T) {
		cfg := &config.Config{Genesis: &genesis.Config{Timestamp: 1234, ParentHash: "00"}}
		store := db.NewMemKV()
		n := unopenedLedger(t, cfg)
		if err := n.openCommittedLedger(store); err != nil {
			t.Fatal(err)
		}
		want, err := cfg.Genesis.BlockID()
		if err != nil || !bytes.Equal(n.Manager().Head().ID, want) {
			t.Fatalf("fresh root mismatch: %x %v", want, err)
		}
		requireDecision(t, store, want, nil)
		rows := journalScan(t, store, nil)
		cold := unopenedLedger(t, cfg)
		if err := cold.openCommittedLedger(store); err != nil || !bytes.Equal(cold.Manager().Head().ID, want) ||
			!reflect.DeepEqual(rows, journalScan(t, store, nil)) || bootstrapRow(t, store, []byte(localTxIndexTip)) != "-" {
			t.Fatalf("clean genesis reopened incorrectly: %v", err)
		}
	})
	t.Run("unconfigured_empty", func(t *testing.T) {
		store := db.NewMemKV()
		n := unopenedLedger(t, &config.Config{})
		if err := n.openCommittedLedger(store); err != nil || n.Manager() == nil || n.Manager().Head() != nil || store.Len() != 0 {
			t.Fatalf("unconfigured fresh store: %v", err)
		}
	})
	t.Run("orphaned_state", func(t *testing.T) {
		store := db.NewMemKV()
		journalSet(t, store, append([]byte("a/"), addrC...), enc(t, &core.Account{Address: addrC, Balance: 47}))
		before := journalScan(t, store, nil)
		n := unopenedLedger(t, &config.Config{Genesis: &genesis.Config{Timestamp: 1234, ParentHash: "00"}})
		err := n.openCommittedLedger(store)
		if err == nil || !strings.Contains(err.Error(), "persisted data exists without a chain root") ||
			n.Manager() != nil || !reflect.DeepEqual(before, journalScan(t, store, nil)) {
			t.Fatalf("genesis initialized over nonempty state: %v", err)
		}
	})
	t.Run("legacy_read_only", func(t *testing.T) {
		f := newCommittedFixture(t)
		s := legacyCommittedFixture(t, f)
		n := unopenedLedger(t, &config.Config{})
		before := journalScan(t, s, nil)
		if err := n.openCommittedLedger(s); err != nil || n.Manager() == nil {
			t.Fatalf("explicit legacy boundary was lost: %v", err)
		}
		head := localBlockID(t, f.head)
		a, err := n.Manager().Account(addrC)
		if err != nil || a.Balance != 47 || !bytes.Equal(n.Manager().Head().ID, head) {
			t.Fatalf("legacy account view at wrong head: %v %v", a, err)
		}
		err = n.Manager().PushBlock(mkBlock(t, 2, head, 200, journalMemoTx(t, 2)))
		if err == nil || !strings.Contains(err.Error(), "missing coverage") ||
			!reflect.DeepEqual(before, journalScan(t, s, nil)) || bootstrapRow(t, s, []byte(localTxIndexTip)) != "-" {
			t.Fatalf("legacy checkpoint granted ordinary coverage: %v", err)
		}
		t.Logf("legacy=read_only head=%x balanceC=%d coverage=- unchanged=true err=%v", head, a.Balance, err)
	})
}

func TestCommittedBoundaryV2RestoreAndContinue(t *testing.T) {
	f := newCommittedFixture(t)
	s := f.kv
	base := localBlockID(t, f.head)
	y, z := journalMemoTx(t, 2), journalMemoTx(t, 3)
	two := journalPush(t, f.live, mkBlock(t, 2, base, 200, y))
	frozen := journalScan(t, s, nil)
	requireDecision(t, s, base, two)

	for _, mode := range []string{"target-is-not-base-coverage", "wrong-base-id", "unindexed-base", "failed-suffix"} {
		t.Run(mode, func(t *testing.T) {
			bad := db.NewMemKV()
			for _, row := range frozen {
				journalSet(t, bad, row.Key, row.Value)
			}
			var reason string
			switch mode {
			case "target-is-not-base-coverage":
				journalSet(t, bad, []byte(localTxIndexTip), two)
				reason = "does not match committed head"
			case "wrong-base-id":
				other := localBlockID(t, mkBlock(t, 1, localBlockID(t, f.root), 100, journalMemoTx(t, 8)))
				journalSet(t, bad, canonicalJournalKey, (journalDecision{base: other, tip: two}).encode())
				reason = "journal base"
			case "unindexed-base":
				journalDel(t, bad, []byte(localTxIndexTip))
				journalDel(t, bad, f.txi)
				reason = "lacks committed transaction index coverage"
			case "failed-suffix":
				tip := journalBody(t, bad, mkBlock(t, 2, base, 200, f.tx))
				journalSet(t, bad, canonicalJournalKey, (journalDecision{base: base, tip: tip}).encode())
				reason = "block 2 tx 0: duplicate transaction"
			}
			before := journalScan(t, bad, nil)
			cold := unopenedLedger(t, &config.Config{})
			err := cold.openCommittedLedger(bad)
			if err == nil || !strings.Contains(err.Error(), reason) || cold.Manager() != nil ||
				cold.committed != nil || !reflect.DeepEqual(before, journalScan(t, bad, nil)) {
				t.Fatalf("journal case published an unproven ledger: %v", err)
			}
			t.Logf("v2=%s published=%t err=%v", mode, cold.Manager() != nil, err)
		})
	}

	// Verify the pre-replay view and actual replay receipts privately.
	private, receipts := bootPhaseLedger(t, s)
	if err := private.bootstrapChain(); err != nil {
		t.Fatal(err)
	}
	requireJournalState(t, private, base, 1, []*core.Transaction{f.tx, y}, 1, 0)
	t.Logf("v2=base %s %s", journalTrace(t, private, receipts, f.tx, y), journalDecisionTrace(t, s))
	for range 2 {
		if err := private.recoverJournal(); err != nil {
			t.Fatal(err)
		}
	}
	requireJournalState(t, private, two, 2, []*core.Transaction{f.tx, y}, 1, 2)
	if len(receipts.fees) != 1 || receipts.fees[0].Fee != 17 || !bytes.Equal(receipts.fees[0].TxID, actuator.TxID(y)) ||
		len(receipts.batches) != 1 || receipts.batches[0] != 2 || len(receipts.vm) != 0 {
		t.Fatalf("replay delivered unexpected receipts: %+v", receipts)
	}
	t.Logf("v2=replay %s %s", journalTrace(t, private, receipts, f.tx, y), journalDecisionTrace(t, s))

	// Reopen twice from the untouched trusted image; never patch a failed source.
	var cold *Node
	for i := range 2 {
		cold = unopenedLedger(t, &config.Config{})
		if err := cold.openCommittedLedger(s); err != nil {
			t.Fatal(err)
		}
		requireJournalState(t, cold, two, 2, []*core.Transaction{f.tx, y}, 1, 2)
		if !reflect.DeepEqual(trcState(t, private.manager), trcState(t, cold.manager)) ||
			!reflect.DeepEqual(frozen, journalScan(t, s, nil)) {
			t.Fatal("reopening changed committed or replayed bytes")
		}
		t.Logf("v2=open%d published=%t head=%x balanceC=%d durableCoverage=%s",
			i+1, cold.Manager() != nil, cold.manager.Head().ID, bal(t, cold.manager, addrC), bootstrapRow(t, s, []byte(localTxIndexTip)))
	}
	r := new(indexEvents)
	cold.manager.SetFeeReceiptSink(func(n int64, fees []bandwidth.Receipt) {
		r.batches = append(r.batches, n)
		r.fees = append(r.fees, fees...)
	})
	err := cold.Manager().PushBlock(mkBlock(t, 3, two, 300, f.tx))
	if err == nil || !strings.Contains(err.Error(), "block 3 tx 0: duplicate transaction") ||
		!reflect.DeepEqual(frozen, journalScan(t, s, nil)) || len(r.fees) != 0 {
		t.Fatalf("committed transaction replay after cold open: %v", err)
	}
	t.Logf("v2=duplicate %s err=%v", journalTrace(t, cold, r, f.tx, y, z), err)
	three := journalPush(t, cold, mkBlock(t, 3, two, 300, z))
	requireJournalState(t, cold, three, 3, []*core.Transaction{f.tx, y, z}, 1, 2, 3)
	requireDecision(t, s, base, three)
	if len(r.fees) != 1 || r.fees[0].Fee != 17 {
		t.Fatal("valid continuation did not execute exactly once")
	}
	t.Logf("v2=continued %s %s", journalTrace(t, cold, r, f.tx, y, z), journalDecisionTrace(t, s))
}
