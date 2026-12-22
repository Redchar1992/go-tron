package node

import (
	"bytes"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func expirationTx(t *testing.T, stamp, expires int64) *core.Transaction {
	t.Helper()
	x := indexTransfer(t, stamp)
	x.RawData.Expiration = expires
	return x
}

func TestLocalBlockExpirationAdjacentBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name           string
		opt, next, exp int64
		valid          bool
	}{
		{"legacy parent minus one", 0, 30_000, 2999, false},
		{"legacy ceiling minus one", 0, 30_000, 86402999, true},
		{"optimized slot plus one", 1, 30_000, 6001, true},
		{"maintenance flag from legacy parent", 1, 3000, 11999, false},
		{"maintenance slot plus one", 1, 3000, 12001, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, root, r := indexManager(t)
			putMemoTestProperty(t, m.state.Properties, "CONSENSUS_LOGIC_OPTIMIZATION", 0)
			putMemoTestProperty(t, m.state.Properties, "NEXT_MAINTENANCE_TIME", tc.next)
			parent := mkBlock(t, 1, root, 3000)
			if err := m.PushBlock(parent); err != nil {
				t.Fatal(err)
			}
			parentID := localBlockID(t, parent)
			flag := int64(0)
			if tc.next == 3000 {
				flag = 1
			}
			expirationFlag(t, m, flag)
			// The prior local block wrote its flag before optimization
			// became relevant to inclusion. Do not hand-seed that flag.
			putMemoTestProperty(t, m.state.Properties, "CONSENSUS_LOGIC_OPTIMIZATION", tc.opt)
			x := expirationTx(t, 2750, tc.exp)
			before := trcState(t, m)
			child := mkBlock(t, 2, parentID, 15_000, x)
			err := m.PushBlock(child)
			oracle := block.InclusionPolicy{ParentMS: 3000, Optimized: tc.opt == 1, AfterMaintenance: flag == 1}
			if (oracle.CheckCommon(x) == nil) != tc.valid || (err == nil) != tc.valid {
				t.Fatalf("adjacent boundary disagrees with reference: %v", err)
			}
			if tc.valid {
				if len(r.fees) != 1 || bal(t, m, addrC) != 47 || indexRaw(t, m, x) != "0000000000000002" {
					t.Fatal("valid boundary did not apply exactly once")
				}
			} else if !reflect.DeepEqual(before, trcState(t, m)) || !bytes.Equal(parentID, m.Head().ID) ||
				len(r.fees) != 0 || indexRaw(t, m, x) != "-" {
				t.Fatal("boundary rejection retained effects")
			}
			t.Logf("adjacent=%s exp=%d flag=%d parent=%x child=%x %s err=%v",
				tc.name, tc.exp, flag, parentID, localBlockID(t, child), indexTrace(t, m, r, x), err)
		})
	}
}

func TestLocalBlockExpirationExtremeParent(t *testing.T) {
	// The next-slot lower bound is smaller than the 24h bound, so
	// validating the latter's addition also guards the slot arithmetic.
	const lastSafe = math.MaxInt64 - 86_400_000
	for _, tc := range []struct {
		name        string
		parent, exp int64
		valid       bool
		want        string
	}{
		{"last safe parent and exact upper", lastSafe, math.MaxInt64, true, ""},
		{"upper addition overflows", lastSafe + 1, math.MaxInt64, false, "invalid parent timestamp"},
		{"negative parent", -1, 10_000, false, "invalid parent timestamp"},
		{"zero genesis exact next slot", 0, 3000, true, ""},
		{"zero genesis before next slot", 0, 2999, false, "before next slot 3000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, r := indexManager(t)
			root := fixtureGenesisTime(t, m, tc.parent)
			m.DisableFeeAccounting() // isolate time arithmetic from artificial resource clocks
			x := expirationTx(t, 0, tc.exp)
			b := mkBlock(t, 1, root, tc.parent+3000, x)
			before := trcState(t, m)
			err := m.PushBlock(b)
			ref := block.InclusionPolicy{ParentMS: tc.parent, Optimized: true}
			if (ref.CheckCommon(x) == nil) != tc.valid {
				t.Fatal("unexpected reference window")
			}
			if tc.valid {
				if err != nil || m.Head().Num != 1 || bal(t, m, addrC) != 47 || indexRaw(t, m, x) != "0000000000000001" {
					t.Fatalf("valid boundary lost: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) || !bytes.Equal(root, m.Head().ID) ||
				!reflect.DeepEqual(before, trcState(t, m)) || len(r.fees) != 0 {
				t.Fatalf("bad clock or expiration applied: %v", err)
			}
			t.Logf("extreme=%s parentMS=%d exp=%d %s err=%v", tc.name, tc.parent, tc.exp, indexTrace(t, m, r, x), err)
		})
	}
}

type expirationReadFault struct {
	*db.MemKV
	key   string
	cause error
}

func (s *expirationReadFault) Get(k []byte) ([]byte, error) {
	if string(k) == s.key {
		return nil, s.cause
	}
	return s.MemKV.Get(k)
}

func TestLocalBlockExpirationParentState(t *testing.T) {
	for _, tc := range []struct {
		name, key, reason string
		edit              string
		value             []byte
	}{
		{"legacy default", "CONSENSUS_LOGIC_OPTIMIZATION", "", "delete", nil},
		{"legacy ignores maintenance flag", "state_flag", "", "legacy", []byte{1}},
		{"short optimization", "CONSENSUS_LOGIC_OPTIMIZATION", "want 8 bytes", "put", []byte{1}},
		{"invalid optimization", "CONSENSUS_LOGIC_OPTIMIZATION", "invalid parent CONSENSUS_LOGIC_OPTIMIZATION", "put", n64(-1)},
		{"unknown optimization", "CONSENSUS_LOGIC_OPTIMIZATION", "read parent CONSENSUS_LOGIC_OPTIMIZATION", "fault", nil},
		{"missing maintenance", "state_flag", "missing parent state_flag", "delete", nil},
		{"short maintenance", "state_flag", "want 8 bytes", "put", []byte{0, 0, 0, 1}},
		{"invalid maintenance", "state_flag", "invalid parent state_flag", "put", n64(2)},
		{"unknown maintenance", "state_flag", "read parent state_flag", "fault", nil},
		{"missing clock", "LATEST_BLOCK_HEADER_TIMESTAMP", "missing parent LATEST_BLOCK_HEADER_TIMESTAMP", "delete", nil},
		{"short clock", "LATEST_BLOCK_HEADER_TIMESTAMP", "want 8 bytes", "put", []byte{1}},
		{"parent clock conflict", "LATEST_BLOCK_HEADER_TIMESTAMP", "does not match header", "put", n64(3001)},
		{"unknown clock", "LATEST_BLOCK_HEADER_TIMESTAMP", "read parent LATEST_BLOCK_HEADER_TIMESTAMP", "fault", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, root, r := indexManager(t)
			one := mkBlock(t, 1, root, 3000)
			if err := m.PushBlock(one); err != nil {
				t.Fatal(err)
			}
			parent := m.Head().ID
			k := []byte("p/" + tc.key)
			var readFault, editErr error
			switch tc.edit {
			case "delete":
				editErr = m.db.Delete(k)
			case "put":
				editErr = m.db.Put(k, tc.value)
			case "legacy":
				putMemoTestProperty(t, m.state.Properties, "CONSENSUS_LOGIC_OPTIMIZATION", 0)
				editErr = m.db.Put(k, tc.value)
			case "fault":
				if err := m.CommitApplied(); err != nil {
					t.Fatal(err)
				}
				readFault = errors.New("controlled expiration metadata read fault")
				memory := db.NewMemKV()
				for _, row := range trcState(t, m) {
					journalSet(t, memory, row.Key, row.Value)
				}
				m.db = db.NewDatabase(&expirationReadFault{MemKV: memory, key: string(k), cause: readFault})
				m.state = state.New(m.db)
			}
			if editErr != nil {
				t.Fatal(editErr)
			}
			exp := int64(3001)
			if tc.reason != "" {
				exp = 12_000 // legal with a proven maintenance flag; must not hide the state error
			}
			x := expirationTx(t, 1, exp)
			b := mkBlock(t, 2, parent, 15_000, x)
			before := trcState(t, m)
			err := m.PushBlock(b)
			if tc.reason == "" {
				if err != nil || len(r.fees) != 1 || bal(t, m, addrC) != 47 {
					t.Fatalf("legacy did not need an optimized-only property: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.reason) ||
				(readFault != nil && !errors.Is(err, readFault)) || !reflect.DeepEqual(before, trcState(t, m)) ||
				len(r.fees) != 0 || !bytes.Equal(m.Head().ID, parent) || m.khaos.Contains(localBlockID(t, b)) {
				t.Fatalf("bad parent state applied or wrong cause: %v", err)
			}
			t.Logf("input=%s parent=%x %s err=%v", tc.name, parent, indexTrace(t, m, r, x), err)
		})
	}
}

func TestLocalBlockExpirationAdmissionLanes(t *testing.T) {
	m, root, r := indexManager(t)
	if err := m.PushBlock(mkBlock(t, 1, root, 3000)); err != nil {
		t.Fatal(err)
	}
	x := expirationTx(t, 2999, 3001)
	parent := m.Head().ID
	before := trcState(t, m)
	if err := validateTransactionWindow(x.RawData, 3000); err != nil {
		t.Fatalf("pool check acquired the optimized slot lower bound: %v", err)
	}
	if err := m.preExecuteTransaction(x, actuator.BlockContext{Number: 2, Timestamp: 15000}); err != nil ||
		!reflect.DeepEqual(before, trcState(t, m)) || len(r.fees) != 0 {
		t.Fatalf("ordinary simulation was turned into a block or changed state: %v", err)
	}
	m.DisableFeeAccounting()
	b := mkBlock(t, 2, parent, 15000, x)
	err := m.PushBlock(b)
	if err == nil || !strings.Contains(err.Error(), "before next slot 12000") || !reflect.DeepEqual(before, trcState(t, m)) {
		t.Fatalf("fee-disabled ordinary execution bypassed expiry: %v", err)
	}

	m.EnableReplayProvisioning() // diagnostics were never authoritative local inclusion
	if err := m.PushBlock(b); err != nil || bal(t, m, addrC) != 47 || indexRaw(t, m, x) != "-" || len(r.fees) != 0 {
		t.Fatalf("changed diagnostic acceptance or index scope: %v", err)
	}
	t.Logf("lanes=preserved ordinaryErr=%v diagnosticHead=%x diagnosticIndex=%s", err, m.Head().ID, indexRaw(t, m, x))
}

func expirationFlag(t *testing.T, m *Manager, want int64) {
	t.Helper()
	got, present, err := m.state.Properties.GetInt64([]byte("state_flag"))
	if err != nil || !present || got != want {
		t.Fatalf("maintenance flag got %d (present=%t), want %d: %v", got, present, want, err)
	}
}

func requireExpirationLedger(t *testing.T, n *Node, head []byte, recoveredBandwidth int64, txs []*core.Transaction, heights ...int64) {
	t.Helper()
	m := n.manager
	var payments, free int64
	for i, tx := range txs {
		if heights[i] != 0 {
			payments++
			// The synthetic window changes the expiration varint width.
			// Calculate actual bandwidth rather than assuming 178 bytes.
			free += int64(len(enc(t, tx)) + 64)
		}
	}
	if !bytes.Equal(m.Head().ID, head) || bal(t, m, addrA) != 3_000_000-payments*57 ||
		bal(t, m, addrC) != 7+payments*40 || memoFeeStocks(t, m) != [3]int64{20 + payments*17, 40, 60} ||
		activationView(t, m).public.Usage != free-recoveredBandwidth {
		t.Fatalf("wrong ledger at %x (want %x): %s", m.Head().ID, head, indexTrace(t, m, new(indexEvents), txs...))
	}
	assertLocalIndex(t, m, txs, heights...)
}

func TestLocalBlockExpirationRollbackAndJournal(t *testing.T) {
	s := journalMemoStore(t)
	live, r := journalOpen(t, s)
	putMemoTestProperty(t, live.manager.state.Properties, "CONSENSUS_LOGIC_OPTIMIZATION", 1)
	putMemoTestProperty(t, live.manager.state.Properties, "NEXT_MAINTENANCE_TIME", 3000)
	one := journalPush(t, live, mkBlock(t, 1, live.manager.Head().ID, 3000))
	expirationFlag(t, live.manager, 1)
	if err := live.checkpointJournal(); err != nil {
		t.Fatal(err)
	}
	requireDecision(t, s, one, nil)

	x, old := journalMemoTx(t, 1), journalMemoTx(t, 2)
	x.RawData.Expiration, old.RawData.Expiration = 12000, 11999
	bad := mkBlock(t, 2, one, 15000, x, old)
	badID := localBlockID(t, bad)
	committed, before := journalScan(t, s, nil), trcState(t, live.manager)
	beforeWire, calls := enc(t, bad), s.calls
	err := live.manager.PushBlock(bad)
	if err == nil || !strings.Contains(err.Error(), "block 2 tx 1: transaction expiration 11999 before next slot 12000") ||
		!bytes.Equal(live.manager.Head().ID, one) || live.manager.khaos.Contains(badID) ||
		!reflect.DeepEqual(before, trcState(t, live.manager)) || !reflect.DeepEqual(committed, journalScan(t, s, nil)) ||
		!bytes.Equal(enc(t, bad), beforeWire) || len(r.fees) != 0 || len(r.vm) != 0 || s.calls != calls {
		t.Fatalf("late expiry did not roll back first transaction and journal: %v", err)
	}
	expirationFlag(t, live.manager, 1)
	t.Logf("rollback=expired parent=%x child=%x %s err=%v", one, badID, journalTrace(t, live, r, x, old), err)

	// An independent incoherent journal image: an otherwise well-formed
	// accepted suffix containing the exact block the new rule rejected.
	incoherent := ancestorCopy(t, committed)
	journalBody(t, incoherent, bad)
	journalSet(t, incoherent, canonicalJournalKey, (journalDecision{base: one, tip: badID}).encode())
	unchanged := journalScan(t, incoherent, nil)
	coldBad := unopenedLedger(t, &config.Config{})
	err = coldBad.openCommittedLedger(incoherent)
	if err == nil || !strings.Contains(err.Error(), "block 2 tx 1: transaction expiration") ||
		coldBad.Manager() != nil || !reflect.DeepEqual(unchanged, journalScan(t, incoherent, nil)) {
		t.Fatalf("published an expired v2 suffix: %v", err)
	}
	// The replay callback path must roll back as a batch too.
	private, privateEvents := bootPhaseLedger(t, incoherent)
	if err := private.bootstrapChain(); err != nil {
		t.Fatal(err)
	}
	privateBefore := trcState(t, private.manager)
	if err := private.recoverJournal(); err == nil || !strings.Contains(err.Error(), "block 2 tx 1: transaction expiration") ||
		len(privateEvents.fees) != 0 || len(privateEvents.vm) != 0 ||
		!reflect.DeepEqual(privateBefore, trcState(t, private.manager)) {
		t.Fatalf("private replay retained an expired prefix: %v", err)
	}
	t.Logf("rollback=v2-refused parent=%x child=%x published=false err=%v", one, badID, err)

	y := proto.CloneOf(old)
	y.RawData.Expiration = 12001
	good := mkBlock(t, 2, one, 15000, x, y)
	two := journalPush(t, live, good)
	journalPush(t, live, good)
	requireDecision(t, s, one, two)
	requireExpirationLedger(t, live, two, 0, []*core.Transaction{x, y, old}, 2, 2, 0)
	expirationFlag(t, live.manager, 0)
	if !slices.Equal(r.batches, []int64{2}) || len(r.fees) != 2 {
		t.Fatalf("post-retry fees: %+v", r)
	}
	t.Logf("rollback=corrected parent=%x child=%x %s %s", one, two, journalTrace(t, live, r, x, y, old), journalDecisionTrace(t, s))

	frozen := journalScan(t, s, nil)
	var cold *Node
	for i := range 2 {
		restored := ancestorCopy(t, frozen)
		cold = unopenedLedger(t, &config.Config{})
		if err := cold.openCommittedLedger(restored); err != nil {
			t.Fatal(err)
		}
		requireExpirationLedger(t, cold, two, 0, []*core.Transaction{x, y, old}, 2, 2, 0)
		expirationFlag(t, cold.manager, 0)
		if !reflect.DeepEqual(trcState(t, live.manager), trcState(t, cold.manager)) ||
			!reflect.DeepEqual(frozen, journalScan(t, restored, nil)) {
			t.Fatal("cold replay did not bind the same committed parent and maintenance state")
		}
		t.Logf("rollback=cold%d parent=%x head=%x balanceC=%d flag=0", i+1, one, two, bal(t, cold.manager, addrC))
	}
	z := journalMemoTx(t, 3)
	z.RawData.Expiration = 18000 // #2 did not do maintenance; no extra skipped slots
	next := new(indexEvents)
	cold.manager.SetFeeReceiptSink(func(h int64, rows []bandwidth.Receipt) {
		next.batches = append(next.batches, h)
		next.fees = append(next.fees, rows...)
	})
	b := mkBlock(t, 3, two, 21_000, z)
	three := journalPush(t, cold, b)
	journalPush(t, cold, b)
	// The parent clock moved from slot 1 to 5. The public window's
	// fixed-point decay brings 354 down to 353 before adding 178.
	requireExpirationLedger(t, cold, three, 1, []*core.Transaction{x, y, z}, 2, 2, 3)
	if len(next.fees) != 1 || next.fees[0].Fee != 17 || next.fees[0].FreeNetUsage != 178 {
		t.Fatalf("continuation lost or repeated its fee: %+v", next)
	}
	t.Logf("rollback=continued parent=%x child=%x %s", two, three, journalTrace(t, cold, next, x, y, z))
}

func TestLocalBlockExpirationForkParent(t *testing.T) {
	s := journalMemoStore(t)
	n, r := journalOpen(t, s)
	putMemoTestProperty(t, n.manager.state.Properties, "CONSENSUS_LOGIC_OPTIMIZATION", 1)
	putMemoTestProperty(t, n.manager.state.Properties, "NEXT_MAINTENANCE_TIME", 5000)
	g := n.manager.Head().ID
	x, y, invalid := journalMemoTx(t, 1), journalMemoTx(t, 2), journalMemoTx(t, 3)
	one := journalPush(t, n, mkBlock(t, 1, g, 9000, x))
	two := journalPush(t, n, mkBlock(t, 2, one, 12000))
	expirationFlag(t, n.manager, 0)

	sideOne := journalPush(t, n, mkBlock(t, 1, g, 4000))
	y.RawData.Expiration = 7000
	sideTwo := journalPush(t, n, mkBlock(t, 2, sideOne, 10000, y))
	invalid.RawData.Expiration = 18999 // side #2 did maintenance; old head did not
	bad := mkBlock(t, 3, sideTwo, 25000, invalid)
	frozen, before, calls := journalScan(t, s, nil), trcState(t, n.manager), s.calls
	err := n.manager.PushBlock(bad)
	if err == nil || !strings.Contains(err.Error(), "block 3 tx 0: transaction expiration 18999 before next slot 19000") ||
		!bytes.Equal(n.manager.Head().ID, two) || !reflect.DeepEqual(frozen, journalScan(t, s, nil)) ||
		!reflect.DeepEqual(before, trcState(t, n.manager)) || s.calls != calls || !slices.Equal(r.batches, []int64{1}) {
		t.Fatalf("failed fork picked old head clock/flag or leaked staged state: %v", err)
	}
	expirationFlag(t, n.manager, 0)
	t.Logf("fork=expired prior=%x parent=%x child=%x %s err=%v",
		two, sideTwo, localBlockID(t, bad), journalTrace(t, n, r, x, y, invalid), err)

	z := proto.CloneOf(invalid)
	z.RawData.Expiration = 19000
	three := journalPush(t, n, mkBlock(t, 3, sideTwo, 25000, z))
	requireDecision(t, s, g, three)
	requireExpirationLedger(t, n, three, 0, []*core.Transaction{x, y, z, invalid}, 0, 2, 3, 0)
	expirationFlag(t, n.manager, 0)
	if !slices.Equal(r.batches, []int64{1, 2, 3}) || len(r.fees) != 3 {
		t.Fatal("successful fork did not emit only the newly applied receipts")
	}
	t.Logf("fork=corrected prior=%x parent=%x child=%x %s", two, sideTwo, three, journalTrace(t, n, r, x, y, z))
}
