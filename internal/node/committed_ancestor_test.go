package node

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/genesis"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type ancestorReadStore struct {
	*journalMemory
	txi, bodies []string
	scans       []string
	failKey     string
	readFault   error
}

func (s *ancestorReadStore) Get(key []byte) ([]byte, error) {
	if tail, ok := bytes.CutPrefix(key, []byte("txi/")); ok {
		s.txi = append(s.txi, fmt.Sprintf("%x", tail))
	}
	if tail, ok := bytes.CutPrefix(key, chainBlockPrefix); ok {
		s.bodies = append(s.bodies, fmt.Sprintf("%x", tail))
	}
	if s.readFault != nil && string(key) == s.failKey {
		return nil, s.readFault
	}
	return s.journalMemory.Get(key)
}

func (s *ancestorReadStore) Scan(prefix []byte) ([]db.KVPair, error) {
	s.scans = append(s.scans, string(prefix))
	return s.journalMemory.Scan(prefix)
}

func ancestorCopy(t *testing.T, rows []db.KVPair) *journalMemory {
	t.Helper()
	s := &journalMemory{MemKV: db.NewMemKV()}
	for _, r := range rows {
		journalSet(t, s, r.Key, r.Value)
	}
	return s
}

type ancestorFixture struct {
	store *journalMemory
	live  *Node
	txs   []*core.Transaction
	ids   [][]byte // genesis to height 6
}

func newAncestorFixture(t *testing.T, suffix bool) ancestorFixture {
	t.Helper()
	s := journalMemoStore(t)
	n, _ := journalOpen(t, s)
	f := ancestorFixture{store: s, live: n, ids: [][]byte{n.manager.Head().ID}}
	for i := range 6 {
		f.txs = append(f.txs, journalMemoTx(t, int64(i+1)))
	}
	appendBlock := func(txs ...*core.Transaction) {
		h := int64(len(f.ids))
		f.ids = append(f.ids, journalPush(t, n, mkBlock(t, h, n.manager.Head().ID, h*100, txs...)))
	}
	appendBlock(f.txs[:2]...)
	appendBlock() // an empty middle block contributes no txi reads
	appendBlock(f.txs[2:4]...)
	appendBlock() // the covered head itself has no transactions
	if err := n.checkpointJournal(); err != nil {
		t.Fatal(err)
	}
	if suffix {
		appendBlock(f.txs[4])
		appendBlock() // accepted in G20's journal, not part of the committed index yet
	}
	return f
}

func ancestorIDs(txs []*core.Transaction, order ...int) []string {
	ids := make([]string, 0, len(order))
	for _, i := range order {
		ids = append(ids, fmt.Sprintf("%x", actuator.TxID(txs[i])))
	}
	return ids
}

func ancestorBlocks(ids [][]byte, order ...int) []string {
	body := make([]string, 0, len(order))
	for _, i := range order {
		body = append(body, fmt.Sprintf("%x", ids[i]))
	}
	return body
}

func TestCommittedAncestorStopsBeforeReplay(t *testing.T) {
	f := newAncestorFixture(t, true)
	trusted := journalScan(t, f.store, nil)
	for _, mode := range []string{"middle-before-deep", "deep-read-error"} {
		t.Run(mode, func(t *testing.T) {
			bad := ancestorCopy(t, trusted)
			read := &ancestorReadStore{journalMemory: bad}
			which := 3
			height := 3
			order := ancestorIDs(f.txs, 2, 3)
			body := ancestorBlocks(f.ids, 0, 4, 3)
			if mode == "middle-before-deep" {
				journalSet(t, bad, ancestorTxKey(t, f.txs[3]), []byte{0})
				journalDel(t, bad, ancestorTxKey(t, f.txs[0]))
			} else {
				which, height = 1, 1
				order = ancestorIDs(f.txs, 2, 3, 0, 1)
				body = ancestorBlocks(f.ids, 0, 4, 3, 2, 1)
				read.failKey = string(ancestorTxKey(t, f.txs[1]))
				read.readFault = errors.New("controlled deep ancestor read error")
			}
			frozen, calls, writes := journalScan(t, bad, nil), bad.calls, bad.writes
			cold := unopenedLedger(t, &config.Config{})
			err := cold.openCommittedLedger(read)
			want := fmt.Sprintf("ancestor %x height %d tx 1 index row %x", f.ids[height], height, actuator.TxID(f.txs[which]))
			if err == nil || !strings.Contains(err.Error(), want) ||
				(read.readFault != nil && !errors.Is(err, read.readFault)) ||
				cold.Manager() != nil || cold.committed != nil || cold.database != nil ||
				!slices.Equal(read.txi, order) || !slices.Equal(read.bodies, body) || len(read.scans) != 0 ||
				calls != bad.calls || writes != bad.writes || !reflect.DeepEqual(frozen, journalScan(t, bad, nil)) {
				t.Fatalf("failed walk was not local and read-only: %v txi=%v bodies=%v scans=%q", err, read.txi, read.bodies, read.scans)
			}
			t.Logf("stop=%s published=false failedHeight=%d failedTx=1 reads=%s bodies=%s scans=%d writes=%d coverage=%s decision=%s err=%v",
				mode, height, strings.Join(read.txi, ","), strings.Join(read.bodies, ","), len(read.scans), bad.writes-writes,
				bootstrapRow(t, bad, []byte(localTxIndexTip)), bootstrapRow(t, bad, canonicalJournalKey), err)
		})
	}
	if !reflect.DeepEqual(trusted, journalScan(t, f.store, nil)) {
		t.Fatal("fault injection changed the source image")
	}
}

func TestCommittedAncestorV2RestoreAndContinue(t *testing.T) {
	f := newAncestorFixture(t, true)
	trusted := journalScan(t, f.store, nil)
	base, tip := f.ids[4], f.ids[6]
	positions := []int64{1, 1, 3, 3, 5, 0}
	wantReads := ancestorIDs(f.txs, 2, 3, 0, 1)
	wantBodies := ancestorBlocks(f.ids, 0, 4, 3, 2, 1, 6, 5)
	if bootstrapRow(t, f.store, ancestorTxKey(t, f.txs[4])) != "-" {
		t.Fatal("suffix unexpectedly has a committed row")
	}
	// A separate private readback verifies G20's execution callbacks and the
	// distinction between committed base rows and the recovered overlays.
	private, events := bootPhaseLedger(t, f.store)
	if err := private.bootstrapChain(); err != nil {
		t.Fatal(err)
	}
	requireJournalState(t, private, base, 4, f.txs, 1, 1, 3, 3, 0, 0)
	if err := private.recoverJournal(); err != nil {
		t.Fatal(err)
	}
	requireJournalState(t, private, tip, 5, f.txs, positions...)
	if !slices.Equal(events.batches, []int64{5}) || len(events.vm) != 0 || len(events.fees) != 1 ||
		events.fees[0].Fee != 17 || !bytes.Equal(events.fees[0].TxID, actuator.TxID(f.txs[4])) {
		t.Fatalf("wrong replay receipts: %+v", events)
	}
	t.Logf("recover=private %s %s", journalTrace(t, private, events, f.txs...), journalDecisionTrace(t, f.store))

	var cold *Node
	var store *ancestorReadStore
	for i := range 2 {
		// Each attempt starts with the exact same trusted bytes in a new MemKV.
		restored := ancestorCopy(t, trusted)
		calls, writes := restored.calls, restored.writes
		store = &ancestorReadStore{journalMemory: restored}
		cold = unopenedLedger(t, &config.Config{})
		if err := cold.openCommittedLedger(store); err != nil {
			t.Fatal(err)
		}
		// Capture only startup reads. The test's assertion of exact index
		// bytes below deliberately performs additional reads of its own.
		reads, bodies, scans := slices.Clone(store.txi), slices.Clone(store.bodies), slices.Clone(store.scans)
		requireJournalState(t, cold, tip, 5, f.txs, positions...)
		if !slices.Equal(reads, wantReads) || !slices.Equal(bodies, wantBodies) ||
			!slices.Equal(scans, []string{string(legacyJournalPrefix)}) || restored.calls != calls || restored.writes != writes ||
			!reflect.DeepEqual(trusted, journalScan(t, restored, nil)) ||
			!reflect.DeepEqual(trcState(t, private.manager), trcState(t, cold.manager)) {
			t.Fatalf("recovery did not use a single committed walk: txi=%v bodies=%v scans=%q", reads, bodies, scans)
		}
		t.Logf("recover=cold%d published=true head=%x C=%d reads=%s bodies=%s writes=%d durableTip=%s",
			i+1, cold.manager.Head().ID, bal(t, cold.manager, addrC), strings.Join(reads, ","),
			strings.Join(bodies, ","), restored.writes-writes, bootstrapRow(t, restored, []byte(localTxIndexTip)))
	}

	r := new(indexEvents)
	cold.manager.SetFeeReceiptSink(func(h int64, fees []bandwidth.Receipt) {
		r.batches = append(r.batches, h)
		r.fees = append(r.fees, fees...)
	})
	raw := trcState(t, cold.manager)
	err := cold.manager.PushBlock(mkBlock(t, 7, tip, 700, f.txs[0]))
	if err == nil || !strings.Contains(err.Error(), "block 7 tx 0: duplicate transaction") || len(r.fees) != 0 ||
		!reflect.DeepEqual(raw, trcState(t, cold.manager)) || !reflect.DeepEqual(trusted, journalScan(t, store.journalMemory, nil)) {
		t.Fatalf("deep duplicate was not rejected without effects: %v", err)
	}
	t.Logf("recover=duplicate %s err=%v", journalTrace(t, cold, r, f.txs...), err)
	good := mkBlock(t, 7, tip, 700, f.txs[5])
	seven := journalPush(t, cold, good)
	journalPush(t, cold, good)
	requireJournalState(t, cold, seven, 6, f.txs, 1, 1, 3, 3, 5, 7)
	requireDecision(t, store.journalMemory, base, seven)
	if !slices.Equal(r.batches, []int64{7}) || len(r.fees) != 1 || r.fees[0].Fee != 17 {
		t.Fatal("post-recovery fee was lost or duplicated")
	}
	t.Logf("recover=continued %s", journalTrace(t, cold, r, f.txs...))
}

func TestCommittedAncestorAuditsOnlyChosenFork(t *testing.T) {
	s := journalMemoStore(t)
	n, _ := journalOpen(t, s)
	root := n.manager.Head().ID
	x, y, z := journalMemoTx(t, 1), journalMemoTx(t, 2), journalMemoTx(t, 3)
	discarded := journalPush(t, n, mkBlock(t, 1, root, 100, x))
	chosen := journalPush(t, n, mkBlock(t, 1, root, 110, y))
	two := journalPush(t, n, mkBlock(t, 2, chosen, 200, z))
	if err := n.checkpointJournal(); err != nil {
		t.Fatal(err)
	}
	for _, reenrolled := range []bool{false, true} {
		frozen := journalScan(t, s, nil)
		read := &ancestorReadStore{journalMemory: s}
		cold := unopenedLedger(t, &config.Config{})
		if err := cold.openCommittedLedger(read); err != nil {
			t.Fatal(err)
		}
		startupReads, startupBodies := slices.Clone(read.txi), slices.Clone(read.bodies)
		wantReads := ancestorIDs([]*core.Transaction{x, y, z}, 2, 1)
		wantIDs := ancestorBlocks([][]byte{root, chosen, two}, 0, 2, 1)
		head, count, xHeight := two, int64(2), int64(0)
		if reenrolled {
			head, count, xHeight = n.manager.Head().ID, 3, 3
			wantReads = append(ancestorIDs([]*core.Transaction{x}, 0), wantReads...)
			wantIDs = ancestorBlocks([][]byte{root, chosen, two, head}, 0, 3, 2, 1)
		}
		requireJournalState(t, cold, head, count, []*core.Transaction{x, y, z}, xHeight, 1, 2)
		if !slices.Equal(startupReads, wantReads) || !slices.Equal(startupBodies, wantIDs) ||
			!reflect.DeepEqual(frozen, journalScan(t, s, nil)) {
			t.Fatalf("noncanonical reads: %v / %v", startupReads, startupBodies)
		}
		if _, err := loadStoredBlock(s, discarded); err != nil {
			t.Fatalf("control must retain the unchosen body: %v", err)
		}
		t.Logf("fork=chosen reenrolled=%t discarded=%x chosen=%x head=%x C=%d reads=%s",
			reenrolled, discarded, chosen, head, bal(t, cold.manager, addrC), strings.Join(startupReads, ","))
		if !reenrolled {
			journalPush(t, cold, mkBlock(t, 3, two, 300, x))
			if err := cold.checkpointJournal(); err != nil {
				t.Fatal(err)
			}
			n = cold
		}
	}
}

// Manufacture contradictory *metadata* on a private copy. These stores
// could not have been produced by a successful ordinary Manager execution.
func TestCommittedAncestorConflictingIDs(t *testing.T) {
	f := newAncestorFixture(t, false)
	frozen := journalScan(t, f.store, nil)
	for _, intra := range []bool{false, true} {
		t.Run(fmt.Sprintf("same-block=%t", intra), func(t *testing.T) {
			s := ancestorCopy(t, frozen)
			tx := f.txs[0]
			toCommit := mkBlock(t, 2, f.ids[1], 200, tx)
			want := fmt.Sprintf("ancestor %x height 1 tx 0", f.ids[1])
			if intra {
				tx = f.txs[4]
				other := proto.Clone(tx).(*core.Transaction)
				other.Ret = []*core.Transaction_Result{{Fee: 17}}
				if bytes.Equal(enc(t, tx), enc(t, other)) || !bytes.Equal(actuator.TxID(tx), actuator.TxID(other)) {
					t.Fatal("fixture did not distinguish raw transaction ID from wire bytes")
				}
				repeated := journalBody(t, s, mkBlock(t, 2, f.ids[1], 200, tx, other))
				toCommit = mkBlock(t, 3, repeated, 300)
				want = fmt.Sprintf("ancestor %x height 2 tx 1 duplicates index ID", repeated)
			}
			id := journalBody(t, s, toCommit)
			journalSet(t, s, chainHeadKey, enc(t, toCommit))
			journalSet(t, s, []byte(localTxIndexTip), id)
			journalSet(t, s, []byte("p/LATEST_BLOCK_HEADER_TIMESTAMP"), binary.BigEndian.AppendUint64(nil, uint64(toCommit.GetBlockHeader().GetRawData().GetTimestamp())))
			journalSet(t, s, ancestorTxKey(t, tx), binary.BigEndian.AppendUint64(nil, 2))
			before := journalScan(t, s, nil)
			cold := unopenedLedger(t, &config.Config{})
			err := cold.openCommittedLedger(s)
			if err == nil || !strings.Contains(err.Error(), want) || cold.Manager() != nil ||
				!reflect.DeepEqual(before, journalScan(t, s, nil)) ||
				(!intra && !strings.Contains(err.Error(), "got height 2, want 1")) {
				t.Fatalf("committed ID conflict was not rejected at the first impossible occurrence: %v", err)
			}
			t.Logf("conflict=same-block-%t published=false err=%v", intra, err)
		})
	}
}

func TestCommittedAncestorSkipsUncoveredHistory(t *testing.T) {
	t.Run("genesis-allocation", func(t *testing.T) {
		s := &journalMemory{MemKV: db.NewMemKV()}
		read := &ancestorReadStore{journalMemory: s}
		cfg := &config.Config{Genesis: &genesis.Config{
			Timestamp: 1234, ParentHash: "00",
			Assets: []genesis.Asset{{Name: "fixture", Address: "T9yD14Nj9j7xAB4dbGeiX9h8unkKHxuWwb", Balance: 123}},
		}}
		n := unopenedLedger(t, cfg)
		if err := n.openCommittedLedger(read); err != nil {
			t.Fatal(err)
		}
		gen := n.manager.Head().Block
		cold := unopenedLedger(t, cfg)
		if err := cold.openCommittedLedger(read); err != nil || len(gen.Transactions) != 1 || len(read.txi) != 0 ||
			!bytes.Equal(cold.manager.Head().ID, localBlockID(t, gen)) {
			t.Fatalf("genesis allocation was treated as an indexed inclusion: %v", err)
		}
		// After #1 is committed the loader reaches, but still does not audit,
		// the allocation at genesis.
		one := journalPush(t, cold, mkBlock(t, 1, localBlockID(t, gen), 2234))
		if err := cold.checkpointJournal(); err != nil {
			t.Fatal(err)
		}
		newOpen := unopenedLedger(t, cfg)
		if err := newOpen.openCommittedLedger(read); err != nil || len(read.txi) != 0 ||
			!bytes.Equal(newOpen.manager.Head().ID, one) || bootstrapRow(t, s, ancestorTxKey(t, gen.Transactions[0])) != "-" {
			t.Fatalf("post-genesis open queried unindexed allocation: %v", err)
		}
	})
	t.Run("legacy-retained", func(t *testing.T) {
		f := newAncestorFixture(t, false)
		s := &journalMemory{MemKV: db.NewMemKV()}
		for _, row := range journalScan(t, f.store, nil) {
			if string(row.Key) != localTxIndexTip && !bytes.HasPrefix(row.Key, []byte("txi/")) {
				journalSet(t, s, row.Key, row.Value)
			}
		}
		read := &ancestorReadStore{journalMemory: s}
		before := journalScan(t, s, nil)
		cold := unopenedLedger(t, &config.Config{})
		if err := cold.openCommittedLedger(read); err != nil || len(read.txi) != 0 ||
			!bytes.Equal(cold.manager.Head().ID, f.ids[4]) || bal(t, cold.manager, addrC) != 167 {
			t.Fatalf("legacy inspection failed or fabricated coverage: %v", err)
		}
		err := cold.manager.PushBlock(mkBlock(t, 5, f.ids[4], 500, f.txs[4]))
		if err == nil || !strings.Contains(err.Error(), "missing coverage") || !reflect.DeepEqual(before, journalScan(t, s, nil)) {
			t.Fatalf("legacy checkpoint granted ordinary execution: %v", err)
		}
	})
}
