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
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type journalMemory struct {
	*db.MemKV
	calls, writes int
	lastKeys      []string
	fault         error
	afterCommit   bool
}

func (s *journalMemory) Put(k, v []byte) error {
	s.writes++
	return s.MemKV.Put(k, v)
}

func (s *journalMemory) Delete(k []byte) error {
	s.writes++
	return s.MemKV.Delete(k)
}

func (s *journalMemory) Apply(rows []db.Mutation) error {
	s.calls++
	s.lastKeys = s.lastKeys[:0]
	for _, row := range rows {
		s.lastKeys = append(s.lastKeys, string(row.Key))
	}
	if s.fault != nil && !s.afterCommit {
		return s.fault
	}
	if err := s.MemKV.Apply(rows); err != nil {
		return err
	}
	s.writes++
	return s.fault
}

func journalMemoStore(t *testing.T) *journalMemory {
	t.Helper()
	s := &journalMemory{MemKV: db.NewMemKV()}
	journalSeed(t, s, 17)
	m, _ := journalOpen(t, s)
	for _, prop := range []string{"FREE_NET_LIMIT", "PUBLIC_NET_LIMIT"} {
		putMemoTestProperty(t, m.manager.state.Properties, prop, 5000)
	}
	return s
}

func journalMemoTx(t *testing.T, stamp int64) *core.Transaction {
	t.Helper()
	tx := indexTransfer(t, stamp)
	tx.RawData.Data = []byte("m")
	return tx
}

func journalPush(t *testing.T, n *Node, b *core.Block) []byte {
	t.Helper()
	if err := n.manager.PushBlock(b); err != nil {
		t.Fatal(err)
	}
	return localBlockID(t, b)
}

func requireDecision(t *testing.T, store db.KV, base, tip []byte) {
	t.Helper()
	got, err := store.Get(canonicalJournalKey)
	if tip == nil {
		if !errors.Is(err, db.ErrNotFound) {
			t.Fatalf("expected no open journal, got %x %v", got, err)
		}
		return
	}
	// Check the raw layout, independent of the production parser.
	want := append(append([]byte{2}, base...), tip...)
	if err != nil || !bytes.Equal(want, got) {
		t.Fatalf("journal decision got %x (%v), want %x", got, err, want)
	}
}

func journalDecisionTrace(t *testing.T, s *journalMemory) string {
	t.Helper()
	raw, err := s.Get(canonicalJournalKey)
	marker := "-"
	if err == nil {
		marker = fmt.Sprintf("%x", raw)
	} else if !errors.Is(err, db.ErrNotFound) {
		t.Fatal(err)
	}
	head, err := loadChainHead(s)
	if err != nil {
		t.Fatal(err)
	}
	var retained []string
	for _, row := range journalScan(t, s, chainBlockPrefix) {
		retained = append(retained, fmt.Sprintf("%x", row.Key[len(chainBlockPrefix):]))
	}
	return fmt.Sprintf("clean=%x decision=%s bodies=%s calls=%d writes=%d",
		localBlockID(t, head), marker, strings.Join(retained, ","), s.calls, s.writes)
}

func requireJournalState(t *testing.T, n *Node, id []byte, payments int64, txs []*core.Transaction, incl ...int64) {
	t.Helper()
	m := n.manager
	if !bytes.Equal(m.Head().ID, id) || bal(t, m, addrA) != 3_000_000-payments*57 ||
		bal(t, m, addrC) != 7+payments*40 || memoFeeStocks(t, m) != [3]int64{20 + payments*17, 40, 60} ||
		activationView(t, m).public.Usage != payments*178 {
		t.Fatalf("canonical ledger at %x (want %x)", m.Head().ID, id)
	}
	assertLocalIndex(t, m, txs, incl...)
}

func TestJournalCanonicalForkAndCheckpoint(t *testing.T) {
	s := journalMemoStore(t)
	n, r := journalOpen(t, s)
	txs := make([]*core.Transaction, 6)
	for i := range txs {
		txs[i] = journalMemoTx(t, int64(i+1))
	}
	one := journalPush(t, n, mkBlock(t, 1, n.manager.Head().ID, 100, txs[0]))
	if err := n.checkpointJournal(); err != nil {
		t.Fatal(err)
	}
	requireDecision(t, s, one, nil)
	two := journalPush(t, n, mkBlock(t, 2, one, 200, txs[1]))
	old := journalPush(t, n, mkBlock(t, 3, two, 300, txs[2]))
	committed, ledger, calls := journalScan(t, s, nil), trcState(t, n.manager), s.calls
	side2 := mkBlock(t, 2, one, 210, txs[3])
	side2ID := journalPush(t, n, side2)
	side3 := mkBlock(t, 3, side2ID, 310, txs[1])
	side3ID := journalPush(t, n, side3)
	// This candidate executes two valid blocks, then repeats the immutable
	// committed ancestor. No prefix of it has been durably accepted.
	bad := mkBlock(t, 4, side3ID, 410, txs[0])
	err := n.manager.PushBlock(bad)
	if err == nil || !strings.Contains(err.Error(), "block 4 tx 0: duplicate transaction") ||
		s.calls != calls || n.manager.khaos.Contains(localBlockID(t, bad)) || !reflect.DeepEqual(committed, journalScan(t, s, nil)) ||
		!reflect.DeepEqual(ledger, trcState(t, n.manager)) || !slices.Equal(r.batches, []int64{1, 2, 3}) {
		t.Fatalf("failed fork changed durable decision or leaked a prefix: %v", err)
	}
	requireDecision(t, s, one, old)
	t.Logf("fork=failed %s %s err=%v", journalTrace(t, n, r, txs...), journalDecisionTrace(t, s), err)
	good := mkBlock(t, 4, side3ID, 410, txs[4])
	four := journalPush(t, n, good)
	if s.calls != calls+1 || !slices.Equal(s.lastKeys, []string{
		string(storedBlockKey(side2ID)), string(storedBlockKey(side3ID)), string(storedBlockKey(four)), string(canonicalJournalKey),
	}) {
		t.Fatalf("expected one acceptance batch with missing side ancestors: %d/%d keys", s.calls-calls, len(s.lastKeys))
	}
	journalPush(t, n, good)
	requireDecision(t, s, one, four)
	requireJournalState(t, n, four, 4, txs, 1, 3, 0, 2, 4, 0)
	if !slices.Equal(r.batches, []int64{1, 2, 3, 2, 3, 4}) || s.calls != calls+1 {
		t.Fatal("repush was not idempotent")
	}
	t.Logf("fork=promoted %s %s", journalTrace(t, n, r, txs...), journalDecisionTrace(t, s))

	frozen, calls, writes := journalScan(t, s, nil), s.calls, s.writes
	var recovered *Node
	var recoveredEvents *indexEvents
	for i := range 2 {
		cold, rr := journalOpen(t, s)
		if !bytes.Equal(cold.manager.Head().ID, one) {
			t.Fatal("bootstrap did not start at durable base")
		}
		for range 2 { // both cold reopen and same-manager reentry are idempotent
			if err := cold.recoverJournal(); err != nil {
				t.Fatal(err)
			}
		}
		requireJournalState(t, cold, four, 4, txs, 1, 3, 0, 2, 4, 0)
		if !reflect.DeepEqual(trcState(t, n.manager), trcState(t, cold.manager)) ||
			!reflect.DeepEqual(frozen, journalScan(t, s, nil)) || s.calls != calls || s.writes != writes ||
			!slices.Equal(rr.batches, []int64{2, 3, 4}) || len(rr.fees) != 3 ||
			cold.manager.khaos.Contains(old) {
			t.Fatal("recovery wrote storage, chose a side branch, or delivered noncanonical receipts")
		}
		for k, pos := range []int{3, 1, 4} {
			if rr.fees[k].Fee != 17 || !bytes.Equal(rr.fees[k].TxID, actuator.TxID(txs[pos])) {
				t.Fatalf("recovered wrong receipt %d", k)
			}
		}
		if _, err := loadStoredBlock(s, old); err != nil {
			t.Fatalf("old accepted body was discarded: %v", err)
		}
		t.Logf("fork=recovered%d %s %s", i+1, journalTrace(t, cold, rr, txs...), journalDecisionTrace(t, s))
		recovered, recoveredEvents = cold, rr
	}

	// A transaction present solely on the discarded branch can reenter.
	five := journalPush(t, recovered, mkBlock(t, 5, four, 500, txs[2]))
	requireDecision(t, s, one, five)
	requireJournalState(t, recovered, five, 5, txs, 1, 3, 5, 2, 4, 0)
	t.Logf("fork=reentered %s %s", journalTrace(t, recovered, recoveredEvents, txs...), journalDecisionTrace(t, s))

	before := journalScan(t, s, nil)
	s.fault = errors.New("checkpoint batch refused")
	if err := recovered.checkpointJournal(); !errors.Is(err, s.fault) ||
		!reflect.DeepEqual(before, journalScan(t, s, nil)) || recovered.manager.db.Depth() != 4 {
		t.Fatalf("failed checkpoint changed state/marker: %v", err)
	}
	requireDecision(t, s, one, five)
	fresh, fr := journalOpen(t, s)
	if err := fresh.recoverJournal(); err != nil || !slices.Equal(fr.batches, []int64{2, 3, 4, 5}) {
		t.Fatalf("interrupted checkpoint was not recoverable: %v", err)
	}
	s.fault = nil
	if err := fresh.checkpointJournal(); err != nil || fresh.manager.db.Depth() != 0 {
		t.Fatalf("checkpoint retry: %v", err)
	}
	requireDecision(t, s, five, nil)
	t.Logf("checkpoint=compacted %s", journalDecisionTrace(t, s))
	after, ar := journalOpen(t, s)
	if err := after.recoverJournal(); err != nil || len(ar.fees) != 0 || !bytes.Equal(after.manager.Head().ID, five) ||
		!reflect.DeepEqual(trcState(t, fresh.manager), trcState(t, after.manager)) {
		t.Fatalf("clean checkpoint replayed or changed committed input: %v", err)
	}
	for h, want := range map[int64][]byte{1: one, 2: side2ID, 3: side3ID, 4: four, 5: five} {
		b, err := after.manager.BlockByNumber(h)
		if err != nil || !bytes.Equal(localBlockID(t, b), want) {
			t.Fatalf("clean ancestor %d: %v", h, err)
		}
	}
	six := journalPush(t, after, mkBlock(t, 6, five, 600, txs[5]))
	requireDecision(t, s, five, six)
	requireJournalState(t, after, six, 6, txs, 1, 3, 5, 2, 4, 6)
	t.Logf("fork=continued %s %s", journalTrace(t, after, ar, txs...), journalDecisionTrace(t, s))
}

func TestJournalBatchFailure(t *testing.T) {
	for _, fork := range []bool{false, true} {
		t.Run(fmt.Sprintf("fork=%t", fork), func(t *testing.T) {
			s := journalMemoStore(t)
			n, r := journalOpen(t, s)
			root := n.manager.Head().ID
			x, y, z := journalMemoTx(t, 1), journalMemoTx(t, 2), journalMemoTx(t, 3)
			target := mkBlock(t, 1, root, 100, y, z)
			if fork {
				journalPush(t, n, mkBlock(t, 1, root, 100, x))
				side := journalPush(t, n, mkBlock(t, 1, root, 110, y))
				target = mkBlock(t, 2, side, 210, z)
			}
			before, state, calls := journalScan(t, s, nil), trcState(t, n.manager), s.calls
			previous := journalTrace(t, n, r, x, y, z)
			// Queue placeholders only; no signing or submission.
			k, q := string(actuator.TxID(y)), string(actuator.TxID(z))
			n.manager.pending[k], n.manager.pending[q] = y, z
			s.fault = errors.New("journal batch refused")
			err := n.manager.PushBlock(target)
			if !errors.Is(err, s.fault) || calls+1 != s.calls || n.manager.khaos.Contains(localBlockID(t, target)) ||
				!reflect.DeepEqual(before, journalScan(t, s, nil)) || !reflect.DeepEqual(state, trcState(t, n.manager)) ||
				previous != journalTrace(t, n, r, x, y, z) || n.manager.pending[k] != y || n.manager.pending[q] != z {
				t.Fatalf("rejected write leaked a candidate effect: %v", err)
			}
			t.Logf("writeFailure=rollback %s %s err=%v", previous, journalDecisionTrace(t, s), err)
			s.fault = nil
			id := journalPush(t, n, target)
			journalPush(t, n, target)
			zHeight := int64(1)
			if fork {
				zHeight = 2
			}
			requireDecision(t, s, root, id)
			requireJournalState(t, n, id, 2, []*core.Transaction{x, y, z}, 0, 1, zHeight)
			if len(n.manager.pending) != 0 || s.calls != calls+2 {
				t.Fatal("retry did not perform exactly one successful acceptance")
			}
			t.Logf("writeFailure=retry %s %s", journalTrace(t, n, r, x, y, z), journalDecisionTrace(t, s))
		})
	}
}

func TestJournalLostAcknowledgement(t *testing.T) {
	s := journalMemoStore(t)
	n, r := journalOpen(t, s)
	root := n.manager.Head().ID
	x := journalMemoTx(t, 1)
	b := mkBlock(t, 1, root, 100, x)
	id := localBlockID(t, b)
	s.fault, s.afterCommit = errors.New("journal acknowledgement lost"), true
	beforeA := trcRaw(t, n.manager, "a/"+string(addrA))
	if err := n.manager.PushBlock(b); !errors.Is(err, s.fault) || beforeA != trcRaw(t, n.manager, "a/"+string(addrA)) || indexRaw(t, n.manager, x) != "-" ||
		!bytes.Equal(n.manager.Head().ID, root) || n.manager.db.Depth() != 0 || len(r.fees) != 0 || n.manager.khaos.Contains(id) {
		t.Fatalf("unexpected live acceptance of unacknowledged batch: %v", err)
	}
	requireDecision(t, s, root, id)
	committed, calls := journalScan(t, s, nil), s.calls
	s.fault = nil
	if err := n.manager.PushBlock(b); err == nil || !strings.Contains(err.Error(), "does not match previous head") {
		t.Fatalf("overwrote an outstanding durable decision: %v", err)
	}
	if err := n.checkpointJournal(); err == nil || !strings.Contains(err.Error(), "inconsistent with the durable decision") {
		t.Fatalf("compacted uncertain acceptance: %v", err)
	}
	cold, cr := journalOpen(t, s)
	if err := cold.recoverJournal(); err != nil || !reflect.DeepEqual(committed, journalScan(t, s, nil)) || s.calls != calls ||
		len(cr.fees) != 1 {
		t.Fatalf("lost fully committed batch: %v", err)
	}
	requireJournalState(t, cold, id, 1, []*core.Transaction{x}, 1)
	t.Logf("lostAck=durable %s %s", journalTrace(t, cold, cr, x), journalDecisionTrace(t, s))
}
