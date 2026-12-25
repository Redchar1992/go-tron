package node

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	ledgerTipConflict93 = "local transaction index tip does not match ledger head"
	ledgerTipRead93     = "cannot read local transaction index tip"
)

type ledgerKV93 struct {
	*db.MemKV
	m           *Manager
	check       *testing.T // non-nil only during a query
	reads       []string
	writes      int
	overrideTip bool
	tip         []byte
	tipErr      error
}

func (k *ledgerKV93) Get(key []byte) ([]byte, error) {
	if t := k.check; t != nil {
		k.reads = append(k.reads, string(key))
		if k.m.chainMu.TryLock() {
			k.m.chainMu.Unlock()
			t.Error("loader reached storage without the chain read lock")
		}
		if !k.m.chainMu.TryRLock() {
			t.Error("loader used a chain write lock")
		} else {
			k.m.chainMu.RUnlock()
		}
	}
	if k.overrideTip && string(key) == localTxIndexTip {
		return k.tip, k.tipErr
	}
	return k.MemKV.Get(key)
}

func (k *ledgerKV93) Has(key []byte) (bool, error) {
	if k.check != nil {
		k.check.Errorf("query made an unexpected Has(%q)", key)
	}
	return k.MemKV.Has(key)
}
func (k *ledgerKV93) Scan(prefix []byte) ([]db.KVPair, error) {
	if k.check != nil {
		k.check.Errorf("query tried to scan prefix %q", prefix)
	}
	return k.MemKV.Scan(prefix)
}
func (k *ledgerKV93) Put(key, value []byte) error {
	k.writes++
	return k.MemKV.Put(key, value)
}
func (k *ledgerKV93) Delete(key []byte) error {
	k.writes++
	return k.MemKV.Delete(key)
}
func (k *ledgerKV93) Apply(mutations []db.Mutation) error {
	k.writes += len(mutations)
	return k.MemKV.Apply(mutations)
}

type nativeLedgerKV93 struct{ *ledgerKV93 }

func (*nativeLedgerKV93) CheckpointView() {}

type ledgerFixture93 struct {
	m                  *Manager
	k                  *ledgerKV93
	addr               []byte
	head, genesis, alt [block.HashLen]byte
	native             bool
}

func newLedgerFixture93(t *testing.T, height int, native bool) ledgerFixture93 {
	t.Helper()
	arch := historyArchive84(t)
	branch, _ := historySyntheticBranch84(t, arch)
	head, genesis, alt := historicalID84(t, arch[height]), historicalID84(t, arch[0]), historicalID84(t, branch[1])
	h1 := arch[1].GetBlockHeader().GetRawData()
	h2 := branch[1].GetBlockHeader().GetRawData()
	if h1.GetNumber() != h2.GetNumber() || h1.GetTimestamp() != h2.GetTimestamp() ||
		historicalID84(t, arch[1]) == alt {
		t.Fatal("negative fixture must be a real full-ID difference at identical height and milliseconds")
	}
	k := &ledgerKV93{MemKV: db.NewMemKV()}
	var base db.KV = k
	if native {
		base = &nativeLedgerKV93{k}
	}
	m := NewManager(db.NewDatabase(base), 8)
	k.m = m
	// Seed identities in memory only. Do not process, admit or replay the
	// archive or the synthetic fork. No fee charging or index maintenance runs.
	if err := m.Start(arch[0]); err != nil {
		t.Fatal(err)
	}
	if height > 0 {
		if err := m.khaos.Start(arch[height]); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.state.Properties.SaveLatestBlockHeaderTimestamp(arch[height].GetBlockHeader().GetRawData().GetTimestamp()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m.Head().ID, head[:]) || m.vmGenesisID != genesis {
		t.Fatal("Manager did not retain independently reconstructed IDs")
	}
	m.historicalBlock = func([]byte) (*core.Block, error) {
		t.Error("ledger query tried to fetch history")
		return nil, errors.New("unexpected historical read")
	}
	addr := append([]byte{0x41}, make([]byte, 20)...)
	addr[20] = 0x5e
	f := ledgerFixture93{m, k, addr, head, genesis, alt, native}
	f.seedAccount(t, 123)
	if err := m.state.Properties.PutInt64([]byte("ENERGY_FEE"), 7); err != nil {
		t.Fatal(err)
	}
	t.Logf("archive head=%x (height=%d) #1-ms=%d synthetic same-height/ms index tip=%x",
		head, height, h1.GetTimestamp(), alt)
	return f
}

func (f ledgerFixture93) seedAccount(t *testing.T, balance int64) {
	t.Helper()
	if err := f.m.state.Accounts.Put(&core.Account{Address: f.addr, Balance: balance}); err != nil {
		t.Fatal(err)
	}
}

func (f ledgerFixture93) key() string { return "a/" + string(f.addr) }

func (f ledgerFixture93) fixtureSnapshot(t *testing.T) ([]db.KVPair, []db.KVPair) {
	t.Helper()
	base, err := f.k.MemKV.Scan(nil)
	if err != nil {
		t.Fatal(err)
	}
	var visible []db.KVPair
	// Fixture-only readback outside the instrumented query. The simulated
	// native overlay is not touched even by this verification helper.
	if !f.native {
		visible, err = f.m.db.Scan(nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	return base, visible
}

func (f ledgerFixture93) query(t *testing.T, method string, wantReads []string, run func()) {
	t.Helper()
	writes, depth := f.k.writes, f.m.db.Depth()
	head := f.m.Head()
	before, viewBefore := f.fixtureSnapshot(t)
	f.k.check, f.k.reads = t, nil
	run()
	f.k.check = nil
	t.Logf("method=%s base Get=%q want=%q writes=%d depth=%d->%d", method, f.k.reads, wantReads, f.k.writes-writes, depth, f.m.db.Depth())
	if !slices.Equal(f.k.reads, wantReads) || f.k.writes != writes || f.m.db.Depth() != depth {
		t.Errorf("wrong store read order, writes or session depth for %s", method)
	}
	after, viewAfter := f.fixtureSnapshot(t)
	current := f.m.Head()
	if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(viewBefore, viewAfter) ||
		!bytes.Equal(current.ID, head.ID) || !proto.Equal(current.Block, head.Block) || f.m.vmGenesisID != f.genesis {
		t.Errorf("%s changed retained or revocable state (or aliased the response)", method)
	}
}

type ledgerWant93 struct {
	prefix      []string // base rows, not session hits
	viewErr     string
	unavailable bool
	absent      bool
	fee         int64
	balance     int64
}

func (f ledgerFixture93) verify(t *testing.T, c ledgerWant93) {
	t.Helper()
	raw := f.m.HeadBlock().GetBlockHeader().GetRawData()
	emptyID := [block.HashLen]byte{}
	usable := c.viewErr == "" && !c.unavailable
	feeReads, accountReads := c.prefix, c.prefix
	if usable {
		feeReads = append(slices.Clone(c.prefix), priceRow76)
		accountReads = append(slices.Clone(c.prefix), f.key())
	}
	f.query(t, "energy", feeReads, func() {
		header, id, genesis, fee, err := f.m.LocalEnergyPriceAtHead()
		t.Logf("energy header=%t headID=%x genesisID=%x fee=%d error=%v", header != nil, id, genesis, fee, err)
		if usable {
			if err != nil || header == nil || !proto.Equal(header, raw) || id != f.head || genesis != f.genesis || fee != c.fee {
				t.Error("expected verified fee and exact head")
			}
			if header != nil {
				header.Timestamp++
			}
			return
		}
		if header != nil || id != emptyID || genesis != emptyID || fee != 0 ||
			(c.viewErr == "" && err != nil) ||
			(c.viewErr != "" && (err == nil || err.Error() != "local energy fee: "+c.viewErr || errors.Is(err, db.ErrNotFound))) {
			t.Error("unusable view returned fee data, partial evidence, or the wrong error")
		}
	})
	f.query(t, "account", accountReads, func() {
		a, header, id, genesis, err := f.m.LocalAccountAtHead(f.addr)
		t.Logf("account=%t header=%t headID=%x genesisID=%x balance=%d error=%v", a != nil, header != nil, id, genesis, a.GetBalance(), err)
		if usable {
			if header == nil || !proto.Equal(header, raw) || id != f.head || genesis != f.genesis {
				t.Error("expected the exact account view when ledger evidence is valid")
			}
			if c.absent {
				if a != nil || !errors.Is(err, db.ErrNotFound) {
					t.Error("valid view must preserve definite absence")
				}
			} else if a == nil || err != nil || !bytes.Equal(a.Address, f.addr) || a.Balance != c.balance {
				t.Error("expected the original account value")
			}
			if header != nil {
				header.Timestamp++
			}
			if a != nil {
				a.Balance++
				a.Address[20] ^= 1
			}
			return
		}
		if a != nil || header != nil || id != emptyID || genesis != emptyID ||
			(c.viewErr == "" && err != nil) ||
			(c.viewErr != "" && (err == nil || err.Error() != c.viewErr || errors.Is(err, db.ErrNotFound))) {
			t.Error("unusable view returned account data, partial evidence, or an absence error")
		}
	})
}

func TestManagerLocalLedgerTipConflict93(t *testing.T) {
	for _, c := range []struct {
		name   string
		absent bool
	}{{"same-height-millisecond", false}, {"conflict-and-missing-account", true}} {
		t.Run(c.name, func(t *testing.T) {
			f := newLedgerFixture93(t, 1, false)
			if err := f.m.db.Put([]byte(localTxIndexTip), f.alt[:]); err != nil {
				t.Fatal(err)
			}
			if c.absent {
				if err := f.m.db.Delete([]byte(f.key())); err != nil {
					t.Fatal(err)
				}
			}
			f.m.chainMu.RLock()
			err := f.m.requireLocalTxIndex(f.m.headUnsafe())
			f.m.chainMu.RUnlock()
			if err == nil {
				t.Fatal("admission coverage control must already reject the conflicting tip")
			}
			t.Logf("existing admission coverage control rejected: %v", err)
			f.verify(t, ledgerWant93{prefix: []string{clockRow76, localTxIndexTip}, viewErr: ledgerTipConflict93})
			if err := f.m.db.Put([]byte(localTxIndexTip), f.head[:]); err != nil {
				t.Fatal(err)
			}
			f.verify(t, ledgerWant93{prefix: []string{clockRow76, localTxIndexTip}, fee: 7, balance: 123, absent: c.absent})
		})
	}
}

func TestManagerLocalLedgerTipMalformed93(t *testing.T) {
	f := newLedgerFixture93(t, 1, false)
	higher := f.head
	higher[7] = 2
	opaque := errors.New("synthetic private storage diagnostic")
	for _, c := range []struct {
		name     string
		tip      []byte
		err      error
		want     string
		override bool
	}{
		{"higher", higher[:], nil, ledgerTipConflict93, false},
		{"lower", f.genesis[:], nil, ledgerTipConflict93, false},
		{"short", f.head[:31], nil, ledgerTipConflict93, false},
		{"long", append(bytes.Clone(f.head[:]), 0), nil, ledgerTipConflict93, false},
		{"stored-empty", []byte{}, nil, ledgerTipConflict93, false},
		{"ordinary-read-error", nil, opaque, ledgerTipRead93, true},
		{"joined-absence-and-read-error", nil, errors.Join(db.ErrNotFound, opaque), ledgerTipRead93, true},
		{"wrapped-absence-not-exact", nil, fmt.Errorf("synthetic wrapper: %w", db.ErrNotFound), ledgerTipRead93, true},
		{"value-with-absence", f.head[:], db.ErrNotFound, ledgerTipRead93, true},
		{"empty-slice-with-absence", []byte{}, db.ErrNotFound, ledgerTipRead93, true},
		{"value-with-read-error", f.head[:], opaque, ledgerTipRead93, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.override {
				f.k.overrideTip, f.k.tip, f.k.tipErr = true, c.tip, c.err
			} else if err := f.m.db.Put([]byte(localTxIndexTip), c.tip); err != nil {
				t.Fatal(err)
			}
			t.Logf("fixture tip=%x nil=%t synthetic source error=%t", c.tip, c.tip == nil, c.err != nil)
			f.verify(t, ledgerWant93{prefix: []string{clockRow76, localTxIndexTip}, viewErr: c.want})
			f.k.overrideTip, f.k.tip, f.k.tipErr = false, nil, nil
			if err := f.m.db.Put([]byte(localTxIndexTip), f.head[:]); err != nil {
				t.Fatal(err)
			}
			f.verify(t, ledgerWant93{prefix: []string{clockRow76, localTxIndexTip}, fee: 7, balance: 123})
		})
	}
}

func TestManagerLocalLedgerTipCompatibility93(t *testing.T) {
	t.Run("absent-marker-zero-values-and-missing-account", func(t *testing.T) {
		f := newLedgerFixture93(t, 1, false)
		base := []string{clockRow76, localTxIndexTip}
		f.verify(t, ledgerWant93{prefix: base, fee: 7, balance: 123})
		if err := f.m.state.Properties.PutInt64([]byte("ENERGY_FEE"), 0); err != nil {
			t.Fatal(err)
		}
		f.seedAccount(t, 0)
		if err := f.m.db.Put([]byte(localTxIndexTip), f.head[:]); err != nil {
			t.Fatal(err)
		}
		f.verify(t, ledgerWant93{prefix: base, fee: 0, balance: 0})
		if err := f.m.db.Delete([]byte(f.key())); err != nil {
			t.Fatal(err)
		}
		f.verify(t, ledgerWant93{prefix: base, fee: 0, absent: true})
	})
	t.Run("genesis-only-unmarked", func(t *testing.T) {
		f := newLedgerFixture93(t, 0, false)
		base := []string{clockRow76, localTxIndexTip}
		f.verify(t, ledgerWant93{prefix: base, fee: 7, balance: 123})
		// Even the exact genesis ID is invalid coverage at height zero.
		if err := f.m.db.Put([]byte(localTxIndexTip), f.head[:]); err != nil {
			t.Fatal(err)
		}
		f.verify(t, ledgerWant93{prefix: base, viewErr: ledgerTipConflict93})
		if err := f.m.db.Delete([]byte(localTxIndexTip)); err != nil {
			t.Fatal(err)
		}
		f.verify(t, ledgerWant93{prefix: base, fee: 7, balance: 123})
	})
	t.Run("clock-before-marker", func(t *testing.T) {
		f := newLedgerFixture93(t, 1, false)
		ms := f.m.HeadBlock().GetBlockHeader().GetRawData().GetTimestamp()
		if err := f.m.state.Properties.SaveLatestBlockHeaderTimestamp(ms - 1); err != nil {
			t.Fatal(err)
		}
		f.k.overrideTip, f.k.tipErr = true, errors.New("synthetic marker read error")
		f.verify(t, ledgerWant93{prefix: []string{clockRow76}, viewErr: "ledger clock does not match head"})
		if err := f.m.state.Properties.SaveLatestBlockHeaderTimestamp(ms); err != nil {
			t.Fatal(err)
		}
		f.verify(t, ledgerWant93{prefix: []string{clockRow76, localTxIndexTip}, viewErr: ledgerTipRead93})
		f.k.overrideTip, f.k.tipErr = false, nil
		f.verify(t, ledgerWant93{prefix: []string{clockRow76, localTxIndexTip}, fee: 7, balance: 123})
	})
}

func TestManagerLocalLedgerTipRevocableView93(t *testing.T) {
	f := newLedgerFixture93(t, 1, false)
	marker := []byte(localTxIndexTip)
	base := []string{clockRow76, localTxIndexTip}
	inSession := []string{clockRow76} // Marker resolves above the base KV.
	put := func(id []byte) {
		t.Helper()
		if err := f.m.db.Put(marker, id); err != nil {
			t.Fatal(err)
		}
	}
	revoke := func() {
		t.Helper()
		if !f.m.db.Revoke() {
			t.Fatal("no session to revoke")
		}
	}
	assertBase := func(id []byte) {
		t.Helper()
		stored, err := f.k.MemKV.Get(marker)
		if err != nil || !bytes.Equal(stored, id) {
			t.Fatalf("fixture base marker unexpectedly changed: %x %v", stored, err)
		}
	}

	t.Log("same Manager: matching base, conflicting session, then revoke")
	put(f.head[:])
	f.m.db.BuildSession()
	put(f.alt[:])
	assertBase(f.head[:])
	f.verify(t, ledgerWant93{prefix: inSession, viewErr: ledgerTipConflict93})
	revoke()
	f.verify(t, ledgerWant93{prefix: base, fee: 7, balance: 123})

	t.Log("same Manager: conflicting base, matching session, then revoke")
	put(f.alt[:])
	f.m.db.BuildSession()
	put(f.head[:])
	assertBase(f.alt[:])
	f.verify(t, ledgerWant93{prefix: inSession, fee: 7, balance: 123})
	revoke()
	f.verify(t, ledgerWant93{prefix: base, viewErr: ledgerTipConflict93})

	t.Log("same Manager: overlay tombstone is definite visible absence")
	f.m.db.BuildSession()
	if err := f.m.db.Delete(marker); err != nil {
		t.Fatal(err)
	}
	assertBase(f.alt[:])
	f.verify(t, ledgerWant93{prefix: inSession, fee: 7, balance: 123})
	revoke()
	f.verify(t, ledgerWant93{prefix: base, viewErr: ledgerTipConflict93})
	put(f.head[:])
	f.verify(t, ledgerWant93{prefix: base, fee: 7, balance: 123})
}

func TestManagerLocalLedgerTipUntrustedSources93(t *testing.T) {
	for _, name := range []string{"native-overlay", "diagnostic-replay", "snapshot-root"} {
		t.Run(name, func(t *testing.T) {
			f := newLedgerFixture93(t, 1, name == "native-overlay")
			switch name {
			case "diagnostic-replay":
				f.m.EnableReplayProvisioning()
			case "snapshot-root":
				f.m.vmSnapshotID = f.head
			}
			f.k.overrideTip, f.k.tipErr = true, errors.New("must not probe a local marker")
			f.verify(t, ledgerWant93{unavailable: true})
		})
	}
}
