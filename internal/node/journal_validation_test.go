package node

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func journalSet(t *testing.T, s db.KV, key, value []byte) {
	t.Helper()
	if err := s.Put(key, value); err != nil {
		t.Fatal(err)
	}
}

func journalDel(t *testing.T, s db.KV, key []byte) {
	t.Helper()
	if err := s.Delete(key); err != nil {
		t.Fatal(err)
	}
}

func journalBody(t *testing.T, s db.KV, b *core.Block) []byte {
	t.Helper()
	id := localBlockID(t, b)
	journalSet(t, s, storedBlockKey(id), enc(t, b))
	return id
}

func TestJournalReadStopsOnAmbiguity(t *testing.T) {
	for _, tc := range []struct{ name, reason string }{
		{"legacy", "lacks acceptance evidence"},
		{"mixed_formats", "lacks acceptance evidence"},
		{"size", "version or size"},
		{"version", "version or size"},
		{"bad_range", "invalid canonical journal range"},
		{"other_base", "does not match committed head"},
		{"no_tip", "load canonical ancestor"},
		{"no_parent", "load canonical ancestor"},
		{"bad_proto", "decode stored block"},
		{"key_body_disagree", "does not match encoded id"},
		{"tx_root", "txTrieRoot mismatch"},
		{"height_gap", "has invalid parent"},
		{"wrong_ancestor", "instead of base"},
		{"execution", "block 2 tx 0: duplicate transaction"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := journalMemoStore(t)
			n, _ := journalOpen(t, s)
			base := n.manager.Head().ID
			x, y := journalMemoTx(t, 1), journalMemoTx(t, 2)
			b1 := mkBlock(t, 1, base, 100, x)
			id1 := journalPush(t, n, b1)
			b2 := mkBlock(t, 2, id1, 200, y)
			id2 := journalPush(t, n, b2)
			valid := journalScan(t, s, nil)
			decision := func(a, b []byte) {
				journalSet(t, s, canonicalJournalKey, append(append([]byte{2}, a...), b...))
			}
			switch tc.name {
			case "legacy", "mixed_formats":
				// The old row contains even a perfectly valid block, but was
				// written before execution and does not prove acceptance.
				journalSet(t, s, append(append([]byte(nil), legacyJournalPrefix...), id1...), enc(t, b1))
				if tc.name == "legacy" {
					journalDel(t, s, canonicalJournalKey)
				}
			case "size":
				journalSet(t, s, canonicalJournalKey, []byte{2})
			case "version":
				journalSet(t, s, canonicalJournalKey, append(append([]byte{99}, base...), id2...))
			case "bad_range":
				decision(base, base)
			case "other_base":
				decision(localBlockID(t, mkBlock(t, 0, nil, 99)), id2)
			case "no_tip":
				journalDel(t, s, storedBlockKey(id2))
			case "no_parent":
				journalDel(t, s, storedBlockKey(id1))
			case "bad_proto":
				journalSet(t, s, storedBlockKey(id2), []byte{0xff})
			case "key_body_disagree":
				journalSet(t, s, storedBlockKey(id2), enc(t, mkBlock(t, 2, id1, 201, y)))
			case "tx_root":
				b2.Transactions = []*core.Transaction{x}
				journalSet(t, s, storedBlockKey(id2), enc(t, b2))
			case "height_gap":
				decision(base, journalBody(t, s, mkBlock(t, 3, id1, 300, y)))
			case "wrong_ancestor":
				other := localBlockID(t, mkBlock(t, 0, nil, 99))
				decision(base, journalBody(t, s, mkBlock(t, 1, other, 100, x)))
			case "execution":
				decision(base, journalBody(t, s, mkBlock(t, 2, id1, 201, x)))
			}
			frozen, calls, writes := journalScan(t, s, nil), s.calls, s.writes
			cold, cr := journalOpen(t, s)
			before := trcState(t, cold.manager)
			err := cold.recoverJournal()
			if err == nil || !strings.Contains(err.Error(), tc.reason) ||
				!reflect.DeepEqual(frozen, journalScan(t, s, nil)) || !reflect.DeepEqual(before, trcState(t, cold.manager)) ||
				!bytes.Equal(cold.manager.Head().ID, base) || cold.manager.khaos.Size() != 1 ||
				cold.manager.db.Depth() != 0 || len(cold.manager.applied) != 0 || len(cr.batches) != 0 || s.calls != calls || s.writes != writes {
				t.Fatalf("uncertain recovery advanced state or modified evidence: %v", err)
			}
			t.Logf("invalid=%s blocked=%v", tc.name, err)
			if tc.name == "execution" {
				// Restore only from the original known-good bytes into a new
				// store. Do not clear or repair the failed source in place.
				fixed := db.NewMemKV()
				for _, p := range valid {
					journalSet(t, fixed, p.Key, p.Value)
				}
				retry, rr := journalOpen(t, fixed)
				if err := retry.recoverJournal(); err != nil || len(rr.fees) != 2 {
					t.Fatalf("verified backup did not recover: %v", err)
				}
				requireJournalState(t, retry, id2, 2, []*core.Transaction{x, y}, 1, 2)
				t.Logf("invalid=verified_backup %s", journalTrace(t, retry, rr, x, y))
			}
		})
	}
}

func TestJournalIgnoresUnreferencedBody(t *testing.T) {
	s := journalMemoStore(t)
	n, _ := journalOpen(t, s)
	root := n.manager.Head().ID
	future := journalBody(t, s, mkBlock(t, 1, root, 100, journalMemoTx(t, 1)))
	before := journalScan(t, s, nil)
	cold, r := journalOpen(t, s)
	if err := cold.recoverJournal(); err != nil || !bytes.Equal(cold.manager.Head().ID, root) ||
		cold.manager.khaos.Contains(future) || len(r.fees) != 0 || !reflect.DeepEqual(before, journalScan(t, s, nil)) {
		t.Fatalf("body existence was interpreted as acceptance: %v", err)
	}
}

func TestJournalRequiresAtomicStore(t *testing.T) {
	full := db.NewMemKV()
	journalSeed(t, full, 0)
	// Hide Apply: the journal must not use a put-by-put fallback.
	s := struct{ db.KV }{KV: full}
	n, r := journalOpen(t, s)
	before := journalScan(t, s, nil)
	want := mkBlock(t, 1, n.manager.Head().ID, 100, indexTransfer(t, 1))
	if err := n.manager.PushBlock(want); err == nil || !strings.Contains(err.Error(), "requires atomic batch") ||
		!reflect.DeepEqual(before, journalScan(t, s, nil)) || n.manager.Head().Num != 0 ||
		len(r.fees) != 0 || n.manager.khaos.Contains(localBlockID(t, want)) {
		t.Fatalf("accepted without atomic store: %v", err)
	}
	if err := n.checkpointJournal(); err == nil || !strings.Contains(err.Error(), "requires atomic batch") {
		t.Fatalf("compacted without atomic store: %v", err)
	}
}

func TestJournalVMDeliveryAfterAccept(t *testing.T) {
	s := journalMemoStore(t)
	n, r := journalOpen(t, s)
	putMemoTestProperty(t, n.manager.state.Properties, "ENERGY_FEE", 100)
	if err := n.manager.state.Accounts.Put(&core.Account{Address: addrB, Type: core.AccountType_Contract}); err != nil {
		t.Fatal(err)
	}
	if err := n.manager.state.Contracts.PutCode(addrB, []byte{0x60, 0, 0}); err != nil {
		t.Fatal(err)
	}
	tx := activationContract(t, core.Transaction_Contract_TriggerSmartContract, &core.TriggerSmartContract{OwnerAddress: addrA, ContractAddress: addrB})
	tx.RawData.FeeLimit = 100
	timedFixture(tx)
	b := mkBlock(t, 1, n.manager.Head().ID, 100, tx)
	committed, before := journalScan(t, s, nil), trcState(t, n.manager)
	s.fault = errors.New("journal batch refused")
	if err := n.manager.PushBlock(b); !errors.Is(err, s.fault) || !reflect.DeepEqual(committed, journalScan(t, s, nil)) ||
		!reflect.DeepEqual(before, trcState(t, n.manager)) || len(r.vm) != 0 || len(r.fees) != 0 {
		t.Fatalf("VM receipt escaped before journal acceptance: %v", err)
	}
	s.fault = nil
	id := journalPush(t, n, b)
	cold, rr := journalOpen(t, s)
	if err := cold.recoverJournal(); err != nil || len(r.vm) != 1 || len(rr.vm) != 1 || len(rr.fees) != 1 ||
		rr.vm[0].Result != "OUT_OF_ENERGY" || rr.vm[0].Energy.EnergyFee != 100 ||
		memoFeeStocks(t, cold.manager) != [3]int64{120, 40, 60} || !bytes.Equal(cold.manager.Head().ID, id) ||
		!reflect.DeepEqual(trcState(t, n.manager), trcState(t, cold.manager)) {
		t.Fatalf("journal lost an accepted VM failure receipt: %v", err)
	}
	t.Logf("vm=accepted energy=%d %s", rr.vm[0].Energy.EnergyFee, journalTrace(t, cold, rr, tx))
}

func TestJournalMissingCommittedBody(t *testing.T) {
	s := journalMemoStore(t)
	n, _ := journalOpen(t, s)
	tx := journalMemoTx(t, 1)
	head := journalPush(t, n, mkBlock(t, 1, n.manager.Head().ID, 100, tx))
	if err := n.checkpointJournal(); err != nil {
		t.Fatal(err)
	}
	journalDel(t, s, storedBlockKey(head))
	before := journalScan(t, s, nil)
	// Reuse only the untouched configuration/logger; use a fresh Manager.
	d := db.NewDatabase(s)
	cold := &Node{committed: s, database: d, manager: NewManager(d, 0), cfg: n.cfg, log: n.log}
	if err := cold.bootstrapChain(); err == nil || !strings.Contains(err.Error(), "indexed checkpoint is missing retained head") ||
		!reflect.DeepEqual(before, journalScan(t, s, nil)) || cold.manager.Head() != nil {
		t.Fatalf("lost indexed head was treated as legacy: %v", err)
	}
	// A separate pre-index format fixture contains neither the marker nor a
	// local txi row. Just dropping the marker on the damaged store is not legacy.
	inclusion, err := state.TransactionIndexKey(actuator.TxID(tx))
	if err != nil {
		t.Fatal(err)
	}
	legacy := db.NewMemKV()
	for _, row := range before {
		if string(row.Key) != localTxIndexTip && !bytes.Equal(row.Key, inclusion) {
			journalSet(t, legacy, row.Key, row.Value)
		}
	}
	cold, _ = journalOpen(t, legacy)
	if !bytes.Equal(cold.manager.Head().ID, head) {
		t.Fatal("legacy read-only open lost clean anchor")
	}
	// No journal is created if G19 cannot prove this parent's index coverage.
	err = cold.manager.PushBlock(mkBlock(t, 2, head, 200, journalMemoTx(t, 2)))
	if err == nil || !strings.Contains(err.Error(), "missing coverage") {
		t.Fatalf("legacy state granted inferred history coverage: %v", err)
	}
	requireDecision(t, legacy, head, nil)
}
