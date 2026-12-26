package node

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// Both Nile providers returned the same IDs and signatures for #1..132
// (wallet/getblockbylimitnext). #3..132 are empty and one slot apart.
// These are authentic headers, but the boot state and schedule below are
// controlled inputs, not an independent oracle for actual historical DPoS.
func signedNileBlocks(t *testing.T) []*core.Block {
	t.Helper()
	var f struct {
		Start, Version              int
		FirstTimestamp, SlotMillis  int64
		ParentID, HeadID            string
		ProducersBySlot, Signatures []string
	}
	raw, err := os.ReadFile("testdata/nile-empty-blocks-3-132.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if f.Start != 3 || len(f.Signatures) != 130 || len(f.ProducersBySlot) != 27 || f.SlotMillis != 3000 {
		t.Fatal("missing Nile fixtures")
	}
	chain, ids := loadNileSyncFixture(t)
	parent := ids[1][:]
	if hex.EncodeToString(parent) != f.ParentID {
		t.Fatal("wrong fixture parent")
	}
	blocks := []*core.Block{nil, chain[0], chain[1]}
	for i, s := range f.Signatures {
		stamp := f.FirstTimestamp + int64(i)*f.SlotMillis
		b := mkBlock(t, int64(f.Start+i), parent, stamp)
		header := b.BlockHeader
		header.RawData.Version = int32(f.Version)
		header.RawData.WitnessAddress, err = hex.DecodeString(f.ProducersBySlot[stamp/f.SlotMillis%27])
		if err != nil {
			t.Fatal(err)
		}
		header.WitnessSignature, err = hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, b)
		parent = localBlockID(t, b)
	}
	if hex.EncodeToString(parent) != f.HeadID || !bytes.Equal(localBlockID(t, blocks[3]), ids[2][:]) {
		t.Fatal("wrong fixture chain")
	}
	return blocks
}

func nileLedgerFixture(t *testing.T, store db.KV, blocks []*core.Block) *config.Config {
	t.Helper()
	cfg, err := config.Load("../../configs/nile-sync.example.json")
	if err != nil {
		t.Fatal(err)
	}
	root, err := cfg.Genesis.Block()
	if err != nil {
		t.Fatal(err)
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(persistChainRoot(store, root))
	tip := blocks[2]
	id := localBlockID(t, tip)
	check(persistChainHead(store, tip))
	body, err := proto.Marshal(tip)
	check(err)
	check(store.Put(storedBlockKey(id), body))
	check(store.Put(chainImportAnchorKey, id))
	check(store.Put([]byte(localTxIndexTip), id))
	st := state.New(db.NewDatabase(store))
	for k, v := range map[string]int64{
		"LATEST_BLOCK_HEADER_TIMESTAMP": tip.BlockHeader.RawData.Timestamp, nileSolidProperty: 2,
		"ALLOW_MULTI_SIGN": 0, "CONSENSUS_LOGIC_OPTIMIZATION": 1, "state_flag": 0, "BLOCK_FILLED_SLOTS_INDEX": 0,
	} {
		check(st.Properties.PutInt64([]byte(k), v))
	}
	check(st.SaveRecentBlock(id))
	check(st.Properties.SaveNextMaintenanceTime(blocks[132].BlockHeader.RawData.Timestamp + 60000))
	check(store.Put([]byte("p/BLOCK_FILLED_SLOTS"), bytes.Repeat([]byte("1"), 128)))
	schedule := make([]byte, 27*21)
	for _, b := range blocks[3:30] {
		raw := b.BlockHeader.RawData
		copy(schedule[21*((raw.Timestamp/3000)%27):], raw.WitnessAddress)
		check(st.Witnesses.Put(&core.Witness{Address: raw.WitnessAddress, VoteCount: 1, IsJobs: true}))
	}
	check(store.Put([]byte(activeScheduleKey), schedule))
	return cfg
}

func openNileLedger(t *testing.T, cfg *config.Config, store db.KV) *Node {
	t.Helper()
	n := New(cfg, Options{Mode: ModeFullNode, P2PDisabled: true}, slog.Default())
	if err := n.openCommittedLedger(store); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestNileFinalityAcrossFlushAndRestart(t *testing.T) {
	blocks := signedNileBlocks(t)
	store := db.NewMemKV()
	cfg := nileLedgerFixture(t, store, blocks)
	n := openNileLedger(t, cfg, store)
	n.manager.SetSolidifyRetention(64)
	for h := 3; h <= 132; h++ {
		journalPush(t, n, blocks[h])
		if h < 129 {
			continue
		}
		snap, err := n.manager.NileSyncView().Snapshot()
		// The 9th of the 27 sorted latest heights on a full rotation.
		if err != nil || snap.Solid.Number != int64(h-18) || !bytes.Equal(snap.Solid.ID[:], localBlockID(t, blocks[h-18])) {
			t.Fatalf("#%d solid %+v: %v", h, snap.Solid, err)
		}
		base := 2
		if h >= 130 {
			base = 66
		}
		requireDecision(t, store, localBlockID(t, blocks[base]), localBlockID(t, blocks[h]))
		root := n.manager.khaos.Get(localBlockID(t, blocks[base]))
		if root == nil || root.Parent != nil || n.manager.khaos.Size() != h-base+1 {
			t.Fatalf("#%d retained committed ancestry in memory", h)
		}
		want, err := n.manager.db.Scan(nil)
		if err != nil {
			t.Fatal(err)
		}
		// Lose every in-memory session, then recover twice without Stop.
		for attempt := 0; attempt < 2; attempt++ {
			recovered := openNileLedger(t, cfg, store)
			got, err := recovered.manager.db.Scan(nil)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("lost ledger after #%d attempt %d: %v", h, attempt, err)
			}
			current, err := recovered.manager.NileSyncView().Snapshot()
			if recovered.manager.khaos.Size() != h-base+1 {
				t.Fatalf("#%d reopened with unexpected fork window", h)
			}
			if err != nil || current.Head != snap.Head || current.Solid != snap.Solid || current.Lowest != 2 {
				t.Fatalf("inconsistent recovery %+v %v", current, err)
			}
		}
	}
	if err := n.checkpointJournal(); err != nil {
		t.Fatal(err)
	}
	requireDecision(t, store, localBlockID(t, blocks[114]), localBlockID(t, blocks[132]))
	for i := 0; i < 2; i++ {
		n = openNileLedger(t, cfg, store)
		view, err := n.manager.NileSyncView().Snapshot()
		if err != nil || view.Solid.Number != 114 || view.Head.Number != 132 || n.database.Depth() != 18 {
			t.Fatalf("revocable suffix lost %+v %v", view, err)
		}
		if n.manager.khaos.Size() != 19 || n.manager.headUnsafe().Parent == nil {
			t.Fatal("lost fork window or retained older bodies in memory")
		}
		got, ok, err := n.manager.NileSyncView().CanonicalID(view.Revision, 2)
		if err != nil || !ok || !bytes.Equal(got[:], localBlockID(t, blocks[2])) {
			t.Fatal("failed to prove the original anchor from disk")
		}
		old, err := n.manager.BlockByNumber(24)
		if err != nil || !proto.Equal(old, blocks[24]) {
			t.Fatal("failed to read a pruned ancestor from disk")
		}
		if err := n.checkpointJournal(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNileFinalityRejectsBadEvidence(t *testing.T) {
	blocks := signedNileBlocks(t)
	for _, v := range []int64{-1, 0, 1, 3, 4, 5} {
		t.Run(fmt.Sprint(v), func(t *testing.T) {
			store := db.NewMemKV()
			cfg := nileLedgerFixture(t, store, blocks)
			key := []byte("p/" + nileSolidProperty)
			var err error
			switch v {
			case 4:
				err = store.Delete(key)
			case 5:
				err = store.Put(key, []byte{2})
			default:
				err = state.New(db.NewDatabase(store)).Properties.PutInt64([]byte(nileSolidProperty), v)
			}
			if err != nil {
				t.Fatal(err)
			}
			n := New(cfg, Options{}, slog.Default())
			if err = n.openCommittedLedger(store); err == nil || n.manager != nil {
				t.Fatal("published unproven ledger")
			}
		})
	}
}

func TestNileFinalityProducerAndHistory(t *testing.T) {
	blocks := signedNileBlocks(t)
	store := db.NewMemKV()
	cfg := nileLedgerFixture(t, store, blocks)
	n := openNileLedger(t, cfg, store)
	m := n.manager
	v := m.NileSyncView()
	start, err := v.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	bad := proto.CloneOf(blocks[3])
	bad.BlockHeader.WitnessSignature[0] ^= 1
	if err := v.PushBlock(bad); err == nil {
		t.Fatal("wrong witness signature accepted")
	}
	if err := v.CheckRevision(start.Revision); err != nil {
		t.Fatal("rejected block changed revision")
	}
	journalPush(t, n, blocks[3])
	if _, ok, err := v.CanonicalID(start.Revision, 2); ok || !errors.Is(err, p2p.ErrNileViewStale) {
		t.Fatal("stale request accepted")
	}
	// Force the same verified on-disk edge used once the in-memory link is gone.
	head := m.headUnsafe()
	head.Parent = nil
	view, err := v.Snapshot()
	if err != nil || view.Solid != start.Solid {
		t.Fatalf("disk parent: %v", err)
	}
	for _, tc := range []struct {
		name string
		b    *core.Block
		err  error
	}{
		{"gap", nil, db.ErrNotFound}, {"wrong parent", blocks[1], nil}, {"read error", nil, errors.New("disk")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m.SetHistoricalBlockReader(func([]byte) (*core.Block, error) { return tc.b, tc.err })
			if _, err := v.Snapshot(); err == nil {
				t.Fatal("invalid parent promoted head to solid")
			}
			revision := m.chainRevision
			if ok, err := v.HasRetainedBlocks(revision, 2, 3); ok || err == nil {
				t.Fatal("history damage treated as normal pruning")
			}
			if ok, err := v.HasRetainedBlocks(revision, 1, 3); ok || err != nil {
				t.Fatal("outside advertised history")
			}
		})
	}
}

func TestNileFinalityCheckpointWriteOutcome(t *testing.T) {
	blocks := signedNileBlocks(t)
	for _, lostAck := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost_ack_%t", lostAck), func(t *testing.T) {
			store := &journalMemory{MemKV: db.NewMemKV()}
			cfg := nileLedgerFixture(t, store, blocks)
			n := openNileLedger(t, cfg, store)
			for _, b := range blocks[3:42] {
				journalPush(t, n, b)
			}
			if err := n.manager.CommitApplied(); err == nil {
				t.Fatal("bypassed solid via CommitApplied")
			}
			if err := n.manager.CommitAppliedWithHead(blocks[41]); err == nil {
				t.Fatal("bypassed journal via head marker")
			}
			store.fault, store.afterCommit = errors.New("interrupted checkpoint"), lostAck
			if err := n.checkpointJournal(); !errors.Is(err, store.fault) {
				t.Fatalf("checkpoint: %v", err)
			}
			if _, err := n.manager.NileSyncView().Snapshot(); err == nil {
				t.Fatal("uncertain checkpoint still allowed sync")
			}
			store.fault = nil
			base := 2
			if lostAck {
				base = 23
			}
			requireDecision(t, store, localBlockID(t, blocks[base]), localBlockID(t, blocks[41]))
			restarted := openNileLedger(t, cfg, store)
			snap, err := restarted.manager.NileSyncView().Snapshot()
			if err != nil || snap.Solid.Number != 23 || snap.Head.Number != 41 {
				t.Fatalf("after failure %+v: %v", snap, err)
			}
			conflict := proto.CloneOf(blocks[23])
			conflict.BlockHeader.RawData.Timestamp += 3000
			if err := restarted.manager.PushBlock(conflict); err == nil {
				t.Fatal("solid conflict accepted")
			}
			if err := restarted.manager.NileSyncView().CheckRevision(snap.Revision); err != nil {
				t.Fatal(err)
			}
			journalPush(t, restarted, blocks[42])
			if err := restarted.checkpointJournal(); err != nil {
				t.Fatal(err)
			}
			requireDecision(t, store, localBlockID(t, blocks[24]), localBlockID(t, blocks[42]))
		})
	}
}

func TestNileFinalityMaintenanceOrder(t *testing.T) {
	blocks := signedNileBlocks(t)
	store := db.NewMemKV()
	cfg := nileLedgerFixture(t, store, blocks)
	n := openNileLedger(t, cfg, store)
	st := n.manager.state
	if err := st.Properties.SaveNextMaintenanceTime(blocks[3].BlockHeader.RawData.Timestamp); err != nil {
		t.Fatal(err)
	}
	// A previously inactive candidate wins this election. The old order
	// must still admit #3. Only the new order can attest the next slot.
	candidate := append([]byte{0x41}, bytes.Repeat([]byte{0x55}, 20)...)
	if err := st.Witnesses.Put(&core.Witness{Address: candidate}); err != nil {
		t.Fatal(err)
	}
	if err := st.Votes.Put(&core.Votes{Address: candidate, NewVotes: []*core.Vote{{VoteAddress: candidate, VoteCount: 100}}}); err != nil {
		t.Fatal(err)
	}
	journalPush(t, n, blocks[3])
	order, err := n.database.Get([]byte(activeScheduleKey))
	if err != nil || len(order) != 27*21 || !bytes.Equal(order[:21], candidate) {
		t.Fatalf("schedule not rotated: %v", err)
	}
	for i := 2; i < 27; i++ {
		if bytes.Compare(order[(i-1)*21:i*21], order[i*21:(i+1)*21]) <= 0 {
			t.Fatal("optimized vote tie order")
		}
	}
	// The signed historical child is in a skipped slot of this artificial
	// maintenance. A failed block must not alter the elected schedule.
	if err := n.manager.PushBlock(blocks[4]); err == nil {
		t.Fatal("maintenance gap was ignored")
	}
	restored := openNileLedger(t, cfg, store)
	again, err := restored.database.Get([]byte(activeScheduleKey))
	if err != nil || !bytes.Equal(again, order) {
		t.Fatal("restart changed post-maintenance order")
	}
}

func TestNileFinalityGenesisDoesNotAdvanceOnFlush(t *testing.T) {
	cfg, err := config.Load("../../configs/nile-sync.example.json")
	if err != nil {
		t.Fatal(err)
	}
	store := db.NewMemKV()
	n := openNileLedger(t, cfg, store)
	m := n.manager
	m.SetSolidifyRetention(1)
	chain, _ := loadNileSyncFixture(t)
	for _, b := range chain {
		journalPush(t, n, b)
	}
	if err := n.checkpointJournal(); err != nil {
		t.Fatal(err)
	}
	restarted := openNileLedger(t, cfg, store)
	got, err := restarted.manager.NileSyncView().Snapshot()
	if err != nil || got.Head.Number != 3 || got.Solid.Number != 0 || got.Solid.ID != got.GenesisID || restarted.database.Depth() != 3 {
		t.Fatalf("genesis-only view %+v %v", got, err)
	}
	// Unknown older state is not the same as the explicit genesis property.
	if err := store.Delete([]byte("p/" + nileSolidProperty)); err != nil {
		t.Fatal(err)
	}
	if err := New(cfg, Options{}, slog.Default()).openCommittedLedger(store); err == nil {
		t.Fatal("restored missing property as genesis")
	}
}

func TestNileFinalityRejectsIncompleteImport(t *testing.T) {
	blocks := signedNileBlocks(t)
	for _, name := range []string{"short schedule", "duplicate", "missing witness", "future witness", "recent ID"} {
		t.Run(name, func(t *testing.T) {
			store := db.NewMemKV()
			cfg := nileLedgerFixture(t, store, blocks)
			row, err := store.Get([]byte(activeScheduleKey))
			if err != nil {
				t.Fatal(err)
			}
			st := state.New(db.NewDatabase(store))
			switch name {
			case "short schedule":
				err = store.Put([]byte(activeScheduleKey), row[:26*21])
			case "duplicate":
				err = store.Put([]byte(activeScheduleKey), append(bytes.Clone(row[:26*21]), row[:21]...))
			case "missing witness":
				err = store.Delete(append([]byte("w/"), row[:21]...))
			case "future witness":
				err = st.Witnesses.Put(&core.Witness{Address: row[:21], LatestBlockNum: 3})
			case "recent ID":
				id := localBlockID(t, blocks[2])
				id[8] ^= 1
				err = st.SaveRecentBlock(id)
			}
			if err != nil {
				t.Fatal(err)
			}
			n := New(cfg, Options{}, slog.Default())
			if err := n.openCommittedLedger(store); err == nil || n.manager != nil {
				t.Fatal("opened an incomplete imported parent")
			}
		})
	}
}

type nileWriteFaultStore struct {
	*db.MemKV
	failKey []byte
	lostAck bool
}

func (s *nileWriteFaultStore) Apply(rows []db.Mutation) error {
	for _, row := range rows {
		if bytes.Equal(row.Key, s.failKey) {
			if s.lostAck {
				if err := s.MemKV.Apply(rows); err != nil {
					return err
				}
			}
			return errors.New("interrupted atomic write")
		}
	}
	return s.MemKV.Apply(rows)
}

func TestNileFinalityPeriodicWriteRecovery(t *testing.T) {
	blocks := signedNileBlocks(t)
	for _, fault := range []struct {
		h     int
		key   []byte
		stage string
	}{
		{129, canonicalJournalKey, "append127"},
		{130, canonicalJournalKey, "append128"},
		{130, chainHeadKey, "flush128"},
		{131, canonicalJournalKey, "append129"},
	} {
		for _, lostAck := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s_lost_ack_%t", fault.stage, lostAck), func(t *testing.T) {
				s := &nileWriteFaultStore{MemKV: db.NewMemKV(), lostAck: lostAck}
				cfg := nileLedgerFixture(t, s, blocks)
				n := openNileLedger(t, cfg, s)
				n.manager.SetSolidifyRetention(64)
				for _, b := range blocks[3:fault.h] {
					journalPush(t, n, b)
				}
				before, err := n.manager.NileSyncView().Snapshot()
				if err != nil {
					t.Fatal(err)
				}
				s.failKey = fault.key
				if err = n.manager.PushBlock(blocks[fault.h]); err == nil {
					t.Fatal("fault was not reached")
				}
				s.failKey = nil
				if err := n.manager.NileSyncView().CheckRevision(before.Revision); !errors.Is(err, p2p.ErrNileViewStale) {
					t.Fatal("old plan survived uncertain write")
				}
				if err := n.manager.PushBlock(blocks[fault.h+1]); err == nil {
					t.Fatal("continued without reopening")
				}
				// The journal write precedes prefix compaction. A failed flush
				// always leaves the new tip recoverable, regardless of its ACK.
				expected := fault.h
				if !lostAck && bytes.Equal(fault.key, canonicalJournalKey) {
					expected--
				}
				for i := 0; i < 2; i++ {
					n = openNileLedger(t, cfg, s)
					got, err := n.manager.NileSyncView().Snapshot()
					if err != nil || got.Head.Number != int64(expected) ||
						!bytes.Equal(got.Head.ID[:], localBlockID(t, blocks[expected])) ||
						!bytes.Equal(got.Solid.ID[:], localBlockID(t, blocks[expected-18])) {
						t.Fatalf("wrong restored tip after attempt %d: %+v %v", i, got, err)
					}
				}
				journalPush(t, n, blocks[expected+1])
			})
		}
	}
}

// Materialize a cold import at #32, whose existing committee and
// recent-block rows prove #14. Only bodies, not old state, survive below #32.
func TestNileFinalityColdImport(t *testing.T) {
	blocks := signedNileBlocks(t)
	original := db.NewMemKV()
	cfg := nileLedgerFixture(t, original, blocks)
	n := openNileLedger(t, cfg, original)
	for _, b := range blocks[3:33] {
		journalPush(t, n, b)
	}
	rows, err := n.database.Scan(nil)
	if err != nil {
		t.Fatal(err)
	}
	id := func(h int) []byte { return localBlockID(t, blocks[h]) }
	cold := func(t *testing.T) *db.MemKV {
		t.Helper()
		s := db.NewMemKV()
		for _, row := range rows {
			journalSet(t, s, row.Key, row.Value)
		}
		journalDel(t, s, canonicalJournalKey)
		journalSet(t, s, chainImportAnchorKey, id(32))
		if err := persistChainHead(s, blocks[32]); err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, fault := range []string{"missing ancestor", "wrong ID", "wrong TAPOS", "wrong height", "wrong producer", "lost journal"} {
		t.Run(fault, func(t *testing.T) {
			s := cold(t)
			st := state.New(db.NewDatabase(s))
			switch fault {
			case "missing ancestor":
				journalDel(t, s, storedBlockKey(id(14)))
			case "wrong ID":
				journalSet(t, s, storedBlockKey(id(22)), enc(t, blocks[21]))
			case "wrong TAPOS":
				journalDel(t, s, append([]byte("rb/"), id(17)[6:8]...))
			case "wrong height":
				if e := st.Properties.PutInt64([]byte(nileSolidProperty), 15); e != nil {
					t.Fatal(e)
				}
			case "wrong producer":
				addr := blocks[24].BlockHeader.RawData.WitnessAddress
				w, e := st.Witnesses.Get(addr)
				if e != nil {
					t.Fatal(e)
				}
				w.LatestBlockNum = 23
				if e = st.Witnesses.Put(w); e != nil {
					t.Fatal(e)
				}
			case "lost journal":
				// A later flush does not become a second trusted import.
				journalSet(t, s, chainImportAnchorKey, id(30))
			}
			boot := New(cfg, Options{}, slog.Default())
			if e := boot.openCommittedLedger(s); e == nil || boot.manager != nil {
				t.Fatal("published unsafe import")
			}
		})
	}
	s := cold(t)
	n = openNileLedger(t, cfg, s)
	view := n.manager.NileSyncView()
	snap, err := view.Snapshot()
	if err != nil || snap.Lowest != 14 || snap.Solid.Number != 14 || !bytes.Equal(snap.Solid.ID[:], id(14)) || snap.Head.Number != 32 || n.database.Depth() != 0 {
		t.Fatalf("initial %+v %v", snap, err)
	}
	if err = n.checkpointJournal(); err != nil {
		t.Fatal(err)
	}
	requireDecision(t, s, nil, nil)
	other := proto.CloneOf(blocks[31])
	other.BlockHeader.RawData.Timestamp++
	if err = view.PushBlock(other); err == nil {
		t.Fatal("changed the immutable import prefix")
	}
	if err = view.CheckRevision(snap.Revision); err != nil {
		t.Fatal(err)
	}
	for h := 33; h <= 52; h++ {
		journalPush(t, n, blocks[h])
		if h != 33 && h != 52 {
			continue
		}
		if err = n.checkpointJournal(); err != nil {
			t.Fatal(err)
		}
		base := max(32, h-18)
		requireDecision(t, s, id(base), id(h))
		n = openNileLedger(t, cfg, s)
		got, err := n.manager.NileSyncView().Snapshot()
		if err != nil || got.Solid.Number != int64(h-18) || !bytes.Equal(got.Solid.ID[:], id(h-18)) || got.Head.Number != int64(h) || n.database.Depth() != h-base {
			t.Fatalf("after #%d: %+v %v", h, got, err)
		}
	}
}
