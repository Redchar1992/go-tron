package node

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Mirror the pending caller's parent context. Do not populate the chain
// identity from the expectation, the block being proposed or a profile label.
func chainIDPending(m *Manager) actuator.BlockContext {
	head := m.Head()
	h := head.Block.BlockHeader.RawData
	return actuator.BlockContext{Number: head.Num + 1, Timestamp: h.Timestamp,
		Version: h.Version, Witness: h.WitnessAddress, Provider: m.stateProvider}
}

func chainIDCompare(t *testing.T, m *Manager, b *core.Block, want []byte) {
	t.Helper()
	before, depth, parent := trcState(t, m), m.db.Depth(), m.Head().ID
	m.SetReceiptSink(func(int64, []*actuator.Receipt) { t.Error("simulation published VM receipt") })
	dry, err := m.simulateTransaction(b.Transactions[0], chainIDPending(m))
	m.SetReceiptSink(nil)
	if err != nil || len(dry) != 1 {
		t.Fatalf("simulation receipts=%d err=%v", len(dry), err)
	}
	if m.db.Depth() != depth || !bytes.Equal(m.Head().ID, parent) || !reflect.DeepEqual(before, trcState(t, m)) {
		t.Fatal("simulation leaked state")
	}
	r := chainIDReceipt(t, m, b)
	t.Logf("height=%d parent=%x pre=%s:%x block=%s:%x", block.Number(b), parent, dry[0].Result, dry[0].Return, r.Result, r.Return)
	for _, got := range []*actuator.Receipt{dry[0], r} {
		if want == nil {
			if got.Result != "ILLEGAL_OPERATION" || !got.Reverted || got.FaultOp != 0x46 || len(got.Return) != 0 {
				t.Fatal("pre-Istanbul CHAINID did not fault")
			}
		} else if got.Result != "SUCCESS" || got.Reverted || !bytes.Equal(got.Return, want) {
			t.Fatalf("want SUCCESS:%x", want)
		}
	}
}

func TestManagerChainIDInterleave(t *testing.T) {
	main, mainID := chainIDRoot(t, "mainnet")
	_, nileID := chainIDRoot(t, "nile")
	cfg, err := config.Load("../../configs/nile.example.json")
	if err != nil {
		t.Fatal(err)
	}
	a := NewManager(db.NewDatabase(db.NewMemKV()), 1)
	b := NewManager(db.NewDatabase(db.NewMemKV()), 1)
	if err := a.Start(main); err != nil {
		t.Fatal(err)
	}
	bad := *cfg.Genesis
	bad.ParentHash = "not-hex"
	if err := b.InitGenesis(&bad); err == nil || b.Head() != nil || len(trcState(t, b)) != 0 {
		t.Fatal("unbuildable genesis published allocations or head")
	}
	if err := b.InitGenesis(cfg.Genesis); err != nil {
		t.Fatal(err)
	}
	seedChainIDContract(t, a, chainIDProgram())
	seedChainIDContract(t, b, chainIDProgram())
	// The same opcode reads updated parent properties, never a process-global
	// preset or a word cached across transactions. A small fork cache prunes #0.
	for _, step := range []struct {
		m       *Manager
		i, e, o int64
		want    []byte
	}{
		{a, 0, 0, 0, nil},
		{b, 1, 0, 0, nileID},
		{a, 1, 1, 0, append(make([]byte, 28), mainID[28:]...)},
		{b, 1, 0, 1, append(make([]byte, 28), nileID[28:]...)},
		{b, 1, 0, 0, nileID},
		{a, 1, 0, 0, mainID},
	} {
		putChainIDFlags(t, step.m, step.i, step.e, step.o)
		chainIDCompare(t, step.m, chainIDTrigger(t, step.m, 37), step.want)
	}
	if a.khaos.Contains(mainID) || b.khaos.Contains(nileID) {
		t.Fatal("did not exercise pruning")
	}
}

func TestManagerChainIDIdentity(t *testing.T) {
	root, full := chainIDRoot(t, "nile")
	main, other := chainIDRoot(t, "mainnet")
	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	wrong := bytes.Clone(full)
	wrong[10] ^= 1 // same suffix
	badBody := proto.CloneOf(root)
	badBody.Transactions = badBody.Transactions[1:]
	for _, tc := range []struct {
		root   *core.Block
		id     []byte
		reason string
	}{
		{root, nil, "32-byte"},
		{root, full[1:], "32-byte"},
		{root, other, "genesis ID mismatch"},
		{root, wrong, "genesis ID mismatch"},
		{badBody, full, "genesis body"},
	} {
		err := m.StartAt(tc.root, tc.id)
		t.Logf("seed rejected: %v", err)
		if err == nil || !strings.Contains(err.Error(), tc.reason) || m.Head() != nil || len(trcState(t, m)) != 0 {
			t.Fatalf("seed should fail without writes: %s", tc.reason)
		}
	}
	id, err := block.ID(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.StartAt(root, id); err != nil {
		t.Fatal(err)
	}
	// Alter caller-owned data and attempt to switch a live manager.
	id[10] ^= 1
	root.BlockHeader.RawData.Timestamp++
	if err := m.Start(main); err == nil || !bytes.Equal(m.Head().ID, full) || !bytes.Equal(mustBlockID(m.HeadBlock()), full) {
		t.Fatal("changing genesis through a second start or caller alias")
	}
	seedChainIDContract(t, m, chainIDProgram())
	putChainIDFlags(t, m, 1, 0, 0)
	chainIDCompare(t, m, chainIDTrigger(t, m, 37), full)
}

func TestManagerChainIDRecovery(t *testing.T) {
	cfg, err := config.Load("../../configs/nile.example.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []string{"", "0x2b6653dc"} {
		c := *cfg
		c.ChainID = wrong
		if _, err := c.NetworkIdentity(); err == nil {
			t.Fatal("accepted missing or conflicting Nile identity")
		}
	}
	main, _ := chainIDRoot(t, "mainnet")
	_, full := chainIDRoot(t, "nile")
	wrong := db.NewMemKV()
	if err := persistChainRoot(wrong, main); err != nil {
		t.Fatal(err)
	}
	if err := persistChainHead(wrong, main); err != nil {
		t.Fatal(err)
	}
	// Only in-memory ledger logic; no Node.Start, networking or disk store.
	n := &Node{cfg: cfg, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	before := journalScan(t, wrong, nil)
	err = n.openCommittedLedger(wrong)
	t.Logf("restore rejected: %v", err)
	if err == nil || !strings.Contains(err.Error(), "genesis does not match") || n.manager != nil || !reflect.DeepEqual(before, journalScan(t, wrong, nil)) {
		t.Fatal("wrong chain accepted, exposed or mutated")
	}
	store := db.NewMemKV()
	if err := n.openCommittedLedger(store); err != nil {
		t.Fatal(err)
	}
	m := n.manager
	seedChainIDContract(t, m, chainIDProgram())
	putChainIDFlags(t, m, 1, 0, 0)
	chainIDCompare(t, m, chainIDTrigger(t, m, 37), full)
	replay, events := journalOpen(t, store)
	if err := replay.recoverJournal(); err != nil {
		t.Fatal(err)
	}
	if len(events.vm) != 1 || events.vm[0].Result != "SUCCESS" || !bytes.Equal(events.vm[0].Return, full) || !bytes.Equal(replay.manager.Head().ID, m.Head().ID) {
		t.Fatal("replayed CHAINID or tip differs")
	}
	t.Logf("recovered journal tip=%x word=%x", replay.manager.Head().ID, events.vm[0].Return)
	if err := replay.checkpointJournal(); err != nil {
		t.Fatal(err)
	}
	reopened := &Node{cfg: cfg, log: n.log}
	if err := reopened.openCommittedLedger(store); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(reopened.manager.Head().ID, m.Head().ID) {
		t.Fatal("wrong restored tip")
	}
	chainIDCompare(t, reopened.manager, chainIDTrigger(t, reopened.manager, 37), full)
}

func chainIDReject(t *testing.T, m *Manager, b *core.Block, reason string) {
	t.Helper()
	before, depth, parent := trcState(t, m), m.db.Depth(), m.Head().ID
	m.SetReceiptSink(func(int64, []*actuator.Receipt) { t.Error("published rejected VM result") })
	m.SetFeeReceiptSink(func(int64, []bandwidth.Receipt) { t.Error("published rejected fees") })
	defer m.SetReceiptSink(nil)
	defer m.SetFeeReceiptSink(nil)
	for i, run := range []func() error{
		func() error { return m.preExecuteTransaction(b.Transactions[0], chainIDPending(m)) },
		func() error { return m.PushBlock(b) },
	} {
		err := run()
		t.Logf("stage=%d rejected: %v", i, err)
		if err == nil || !strings.Contains(err.Error(), "CHAINID") || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected CHAINID error for %q", reason)
		}
		if m.db.Depth() != depth || !bytes.Equal(m.Head().ID, parent) || !reflect.DeepEqual(before, trcState(t, m)) || m.khaos.Contains(mustBlockID(b)) {
			t.Fatal("rejection leaked state or tip")
		}
	}
}

func TestManagerChainIDReadFailure(t *testing.T) {
	root, full := chainIDRoot(t, "nile")
	for _, key := range []string{"ALLOW_TVM_ISTANBUL", "ALLOW_TVM_COMPATIBLE_EVM", "ALLOW_OPTIMIZED_RETURN_VALUE_OF_CHAIN_ID"} {
		t.Run(key, func(t *testing.T) {
			m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
			if err := m.Start(root); err != nil {
				t.Fatal(err)
			}
			seedChainIDContract(t, m, chainIDProgram())
			putChainIDFlags(t, m, 1, 0, 0)
			if key == "ALLOW_OPTIMIZED_RETURN_VALUE_OF_CHAIN_ID" {
				// The outer contract deliberately discards CALL's status and
				// returns the inner output. A lost input is still a block error.
				call := []byte{0x60, 32, 0x60, 0, 0x60, 0, 0x60, 0, 0x60, 0, 0x73}
				call = append(call, addrB[1:]...)
				call = append(call, 0x61, 0x50, 0, 0xf1, 0x50, 0x60, 32, 0x60, 0, 0xf3)
				if err := m.state.Contracts.PutCode(addrC, call); err != nil {
					t.Fatal(err)
				}
				if err := m.state.Contracts.PutCode(addrB, chainIDProgram()); err != nil {
					t.Fatal(err)
				}
			}
			b := chainIDTrigger(t, m, 37)
			if err := m.db.Put([]byte("p/"+key), []byte{1}); err != nil {
				t.Fatal(err)
			}
			chainIDReject(t, m, b, key)
			if err := m.state.Properties.PutInt64([]byte(key), 2); err != nil {
				t.Fatal(err)
			}
			chainIDReject(t, m, b, key)
			putChainIDFlags(t, m, 1, 0, 0)
			chainIDCompare(t, m, b, full)
		})
	}
}

func TestManagerChainIDUnbound(t *testing.T) {
	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	m.EnableReplayProvisioning()
	snapshot := mkBlock(t, 7, make([]byte, 32), 7000)
	if err := m.StartAt(snapshot, mustBlockID(snapshot)); err != nil {
		t.Fatal(err)
	}
	seedChainIDContract(t, m, chainIDProgram())
	// No stored switch: existing diagnostic version preset disables 0x46.
	chainIDCompare(t, m, chainIDTrigger(t, m, 18), nil)
	putChainIDFlags(t, m, 1, 1, 1)
	b := chainIDTrigger(t, m, 37)
	chainIDReject(t, m, b, "verified genesis")
	// No executed CHAINID: immediate data alone must not demand more inputs.
	if err := m.state.Contracts.PutCode(addrC, []byte{0x60, 0x46, 0x50, 0}); err != nil {
		t.Fatal(err)
	}
	if err := m.db.Put([]byte("p/ALLOW_TVM_ISTANBUL"), []byte{1}); err != nil {
		t.Fatal(err)
	}
	chainIDCompare(t, m, b, []byte{})
}

// Emulate only the checkpoint point-read contract in memory. This is NOT
// a native checkpoint, and does not enable signed checkpoint admission.
type chainIDPoints struct {
	db.KV
	unavailable string
}

func (*chainIDPoints) CheckpointView() {}

func (p *chainIDPoints) Get(k []byte) ([]byte, error) {
	if string(k) == p.unavailable {
		return nil, errors.New("uncaptured historical point")
	}
	return p.KV.Get(k)
}

func TestManagerChainIDRequiredPoints(t *testing.T) {
	root, full := chainIDRoot(t, "nile")
	points := &chainIDPoints{KV: db.NewMemKV()}
	m := NewManager(db.NewDatabase(points), 0)
	if err := m.Start(root); err != nil {
		t.Fatal(err)
	}
	seedChainIDContract(t, m, chainIDProgram())
	// A missing activation point is not the parent version preset.
	b := chainIDTrigger(t, m, 37)
	chainIDReject(t, m, b, "missing ALLOW_TVM_ISTANBUL")
	if err := m.state.Properties.PutInt64([]byte("ALLOW_TVM_ISTANBUL"), 0); err != nil {
		t.Fatal(err)
	}
	// Neither return-value flag is needed on the disabled side.
	chainIDCompare(t, m, b, nil)
	if err := m.state.Properties.PutInt64([]byte("ALLOW_TVM_ISTANBUL"), 1); err != nil {
		t.Fatal(err)
	}
	b = chainIDTrigger(t, m, 37)
	chainIDReject(t, m, b, "missing ALLOW_TVM_COMPATIBLE_EVM")
	if err := m.state.Properties.PutInt64([]byte("ALLOW_TVM_COMPATIBLE_EVM"), 0); err != nil {
		t.Fatal(err)
	}
	chainIDReject(t, m, b, "missing ALLOW_OPTIMIZED_RETURN_VALUE_OF_CHAIN_ID")
	points.unavailable = "p/ALLOW_OPTIMIZED_RETURN_VALUE_OF_CHAIN_ID"
	chainIDReject(t, m, b, "uncaptured historical point")
	points.unavailable = ""
	putChainIDFlags(t, m, 1, 0, 0)
	// CHAINID can now resolve its word. The following MSTORE still needs
	// its own proposal; retry the identical candidate after supplying it.
	memoryReject(t, m, b, "opcode=0x52 pc=3", "checkpoint: missing "+memoryProposal)
	putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
	before := bal(t, m, addrA)
	chainIDCompare(t, m, b, full)
	// CHAINID 2 + three PUSH1 9 + one word 3 + MSTORE 1, no stake.
	debit := before - bal(t, m, addrA)
	t.Logf("adjusted CHAINID debit=%d", debit)
	if debit != 15*100 {
		t.Fatalf("adjusted CHAINID debit=%d, want 1500", debit)
	}
}
