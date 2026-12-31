package node

import (
	"bytes"
	"errors"
	"testing"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/genesis"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

func TestGenesisForkVotes(t *testing.T) {
	const start = 1_700_000_000_000
	cfg := &genesis.Config{Timestamp: start, ParentHash: "00"}
	for i := range 27 {
		a := address.Address{0: 0x41, 20: byte(i + 1)}
		cfg.Witnesses = append(cfg.Witnesses, genesis.Witness{Address: a.Base58(), VoteCount: int64(27 - i)})
	}
	base := db.NewMemKV()
	m := NewManager(db.NewDatabase(base), 0)
	if err := m.InitGenesis(cfg); err != nil {
		t.Fatal(err)
	}
	active, err := m.ActiveWitnesses()
	if err != nil || len(active) != 27 {
		t.Fatal(len(active), err)
	}
	props := m.State().Properties
	ts := int64(start)
	push := func(version int32, seat int) {
		t.Helper()
		ts += 3000
		head := m.Head()
		b := mkBlock(t, head.Num+1, head.ID, ts)
		b.BlockHeader.RawData.Version = version
		b.BlockHeader.RawData.WitnessAddress = active[seat]
		if err := m.PushBlock(b); err != nil {
			t.Fatal(err)
		}
	}
	check := func(destroy, alias bool) {
		t.Helper()
		if got, err := props.TVMSelfDestructChecks(); err != nil || got != destroy {
			t.Fatalf("v37 after #%d = %t, %v, want %t", m.Head().Num, got, err, destroy)
		}
		if got, err := props.TVMLegacyAliasCheck(); err != nil || got != alias {
			t.Fatalf("v38 after #%d = %t, %v, want %t", m.Head().Num, got, err, alias)
		}
	}
	for i := range 18 {
		push(37, i)
	}
	push(37, 0) // a duplicate producer is still one vote
	check(false, false)
	push(37, 18)
	check(true, false)
	push(38, 0)
	push(37, 0) // before v37 is finalized, a lower vote clears this seat for v38
	if v, err := m.db.Get([]byte("p/FORK_VERSION_38")); err != nil || !bytes.Equal(v, make([]byte, 27)) {
		t.Fatalf("downgrade: %x, %v", v, err)
	}
	push(38, 1)
	next, err := props.NextMaintenanceTime()
	if err != nil {
		t.Fatal(err)
	}
	ts = next - 3000
	push(38, 0) // reset unpassed votes, then count this producer
	if v, err := m.db.Get([]byte("p/FORK_VERSION_38")); err != nil || !bytes.Equal(v, append([]byte{1}, make([]byte, 26)...)) {
		t.Fatalf("maintenance: %x, %v", v, err)
	}
	for i := 1; i < 18; i++ {
		push(38, i)
	}
	check(true, false)
	// Journal failure after execution must revoke the decisive vote.
	fail := errors.New("journal unavailable")
	m.SetBlockJournalSink(func([]byte, []*core.Block) error { return fail })
	head := m.Head()
	rejected := mkBlock(t, head.Num+1, head.ID, ts+3000)
	rejected.BlockHeader.RawData.Version = 38
	rejected.BlockHeader.RawData.WitnessAddress = active[18]
	if err := m.PushBlock(rejected); !errors.Is(err, fail) {
		t.Fatalf("journal failure: %v", err)
	}
	m.SetBlockJournalSink(nil)
	check(true, false)
	push(38, 18)
	check(true, true)
	push(38, 19)
	if err := m.CommitApplied(); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"p/FORK_VERSION_37", "p/FORK_VERSION_38"} {
		v, err := base.Get([]byte(key))
		if err != nil || len(v) != 27 || bytes.Count(v, []byte{1}) != 19 {
			t.Fatalf("committed %s=%x, %v", key, v, err)
		}
	}
	// v40 needs 80%. The following block finalizes it and promotes v39.
	for i := range 22 {
		push(tvm.LatestForkVersion, i)
	}
	if v, _, err := props.GetInt64([]byte("VERSION_NUMBER")); err != nil || v != 38 {
		t.Fatal(v, err)
	}
	push(tvm.LatestForkVersion, 22)
	if v, _, err := props.GetInt64([]byte("VERSION_NUMBER")); err != nil || v != tvm.LatestForkVersion {
		t.Fatal(v, err)
	}
	if v, err := m.db.Get([]byte("p/FORK_VERSION_39")); err != nil || !bytes.Equal(v, bytes.Repeat([]byte{1}, 27)) {
		t.Fatal(v, err)
	}
}

func TestGenesisForkVotes27thSeatTie(t *testing.T) {
	const start = 1_700_000_000_000
	cfg := &genesis.Config{Timestamp: start, ParentHash: "00"}
	// 26 witnesses with strictly higher votes, plus 2 tied candidates competing for seat 27.
	for i := range 26 {
		a := address.Address{0: 0x41, 20: byte(i + 1)}
		cfg.Witnesses = append(cfg.Witnesses, genesis.Witness{Address: a.Base58(), VoteCount: int64(100 - i)})
	}
	low := address.Address{0: 0x41, 20: 0x30}
	high := address.Address{0: 0x41, 20: 0x31}
	cfg.Witnesses = append(cfg.Witnesses,
		genesis.Witness{Address: low.Base58(), VoteCount: 1},
		genesis.Witness{Address: high.Base58(), VoteCount: 1},
	)
	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	if err := m.InitGenesis(cfg); err != nil {
		t.Fatal(err)
	}
	props := m.State().Properties
	// Under CONSENSUS_LOGIC_OPTIMIZATION=1, java-tron breaks ties by descending address bytes,
	// so `high` wins the 27th seat (unlike ascending ElectActiveWitnesses).
	if err := props.PutInt64([]byte("CONSENSUS_LOGIC_OPTIMIZATION"), 1); err != nil {
		t.Fatal(err)
	}
	ts := int64(start)
	pushAddr := func(version int32, addr []byte) {
		t.Helper()
		ts += 3000
		head := m.Head()
		b := mkBlock(t, head.Num+1, head.ID, ts)
		b.BlockHeader.RawData.Version = version
		b.BlockHeader.RawData.WitnessAddress = addr
		if err := m.PushBlock(b); err != nil {
			t.Fatal(err)
		}
	}
	// First 18 active witnesses vote v37.
	for i := range 18 {
		a := address.Address{0: 0x41, 20: byte(i + 1)}
		pushAddr(37, a[:])
	}
	if ok, err := props.TVMSelfDestructChecks(); err != nil || ok {
		t.Fatalf("expected v37 inactive after 18 votes, got %t, %v", ok, err)
	}
	// Tied loser `low` must NOT count as the decisive 19th vote.
	pushAddr(37, low[:])
	if ok, err := props.TVMSelfDestructChecks(); err != nil || ok {
		t.Fatalf("expected excluded tie loser not to activate v37, got %t, %v", ok, err)
	}
	// Tied winner `high` holds the 27th seat and must activate v37.
	pushAddr(37, high[:])
	if ok, err := props.TVMSelfDestructChecks(); err != nil || !ok {
		t.Fatalf("expected native tie winner at seat 27 to activate v37, got %t, %v", ok, err)
	}
}
