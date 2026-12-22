package node

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	gotroncrypto "github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/genesis"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestWitnessNodeStartsGuardedPrivateProducer(t *testing.T) {
	cfg := config.Default()
	cfg.Storage.Dir = t.TempDir()
	cfg.Storage.Engine = "memory"
	cfg.HTTP.Enable = false
	cfg.GRPC.Enable = false
	cfg.JSONRPC.Enable = false
	cfg.Genesis = &genesis.Config{Timestamp: 1234, ParentHash: "00", Number: 0}
	witness, err := address.FromBytes(append([]byte{0x41}, make([]byte, 20)...))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Witness.Address = witness.Base58()
	cfg.Witness.IntervalMs = 1
	cfg.Witness.AllowUnsigned = true
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	n := New(cfg, Options{Mode: ModeWitness, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer n.Stop()
	deadline := time.Now().Add(time.Second)
	for (n.Manager().Head() == nil || n.Manager().Head().Num == 0) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n.Producer() == nil || !n.Producer().Running() {
		t.Fatal("witness producer is not running")
	}
	if n.Manager().Head() == nil || n.Manager().Head().Num < 1 {
		t.Fatalf("head = %+v, want at least one private bring-up block", n.Manager().Head())
	}
}

func TestWitnessNodeSignsWithEnvironmentKey(t *testing.T) {
	signer, err := gotroncrypto.NewBlockSignerHex("0000000000000000000000000000000000000000000000000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Storage.Dir = t.TempDir()
	cfg.Storage.Engine = "memory"
	cfg.HTTP.Enable = false
	cfg.GRPC.Enable = false
	cfg.JSONRPC.Enable = false
	cfg.Genesis = &genesis.Config{Timestamp: 1234, ParentHash: "00", Number: 0}
	witness, err := address.FromBytes(signer.Address())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Witness.Address = witness.Base58()
	cfg.Witness.PrivateKeyEnv = "GOTRON_TEST_WITNESS_KEY"
	cfg.Witness.IntervalMs = time.Hour.Milliseconds()
	cfg.Witness.AllowUnsigned = false
	t.Setenv(cfg.Witness.PrivateKeyEnv, "0000000000000000000000000000000000000000000000000000000000000001")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	n := New(cfg, Options{Mode: ModeWitness, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer n.Stop()
	deadline := time.Now().Add(time.Second)
	for (n.Manager().Head() == nil || n.Manager().Head().Num == 0) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	head := n.Manager().HeadBlock()
	if head == nil || len(head.GetBlockHeader().GetWitnessSignature()) == 0 {
		t.Fatalf("signed head = %+v, want witness signature", head)
	}
	digest, err := block.HeaderRawHash(head.GetBlockHeader().GetRawData())
	if err != nil {
		t.Fatal(err)
	}
	if !gotroncrypto.VerifyBlockSignature(digest, head.GetBlockHeader().GetWitnessSignature(), witness.Bytes()) {
		t.Fatal("node-produced witness signature did not verify")
	}
}

func TestNodeShadowMonitorComparesWithoutMutatingHead(t *testing.T) {
	cfg := config.Default()
	cfg.Storage.Dir = t.TempDir()
	cfg.Storage.Engine = "memory"
	cfg.HTTP.Enable = false
	cfg.GRPC.Enable = false
	cfg.JSONRPC.Enable = false
	cfg.Shadow.Enable = true
	cfg.Shadow.Capacity = 2
	cfg.Genesis = &genesis.Config{Timestamp: 1234, ParentHash: "00", Number: 0}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	n := New(cfg, Options{Mode: ModeSolidity, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer n.Stop()
	headBefore := n.Manager().Head().Num
	report, err := n.ObserveShadow(n.Manager().HeadBlock())
	if err != nil {
		t.Fatal(err)
	}
	if !report.BlockIDMatch || !report.NumberMatch || !report.ParentMatch || !report.TxRootMatch {
		t.Fatalf("equal shadow report = %+v", report)
	}
	if n.Manager().Head().Num != headBefore {
		t.Fatalf("shadow observation changed head from %d to %d", headBefore, n.Manager().Head().Num)
	}
	if reports, mismatches := n.Manager().ShadowReports(); len(reports) != 1 || mismatches != 0 {
		t.Fatalf("shadow reports=%d mismatches=%d, want 1/0", len(reports), mismatches)
	}
}

func TestNodeRecoversJournaledBlockAfterUncleanClose(t *testing.T) {
	cfg := config.Default()
	cfg.Storage.Dir = t.TempDir()
	cfg.Storage.Engine = "pebble"
	cfg.HTTP.Enable = false
	cfg.GRPC.Enable = false
	cfg.JSONRPC.Enable = false
	cfg.Genesis = &genesis.Config{Timestamp: 1234, ParentHash: "00", Number: 0}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	n := New(cfg, Options{Mode: ModeSolidity, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("initial Start: %v", err)
	}
	parent := append([]byte(nil), n.Manager().Head().ID...)
	if err := n.Manager().PushBlock(mkBlock(t, 1, parent, 2234)); err != nil {
		t.Fatalf("PushBlock: %v", err)
	}
	// Deliberately close only the committed engine: the revoking session and clean head
	// marker are not flushed, while the accepted suffix and decision are durable.
	if err := n.committed.Close(); err != nil {
		t.Fatal(err)
	}

	restarted := New(cfg, Options{Mode: ModeSolidity, P2PDisabled: true}, logger)
	if err := restarted.Start(context.Background()); err != nil {
		t.Fatalf("recovery Start: %v", err)
	}
	defer restarted.Stop()
	if restarted.Manager().Head() == nil || restarted.Manager().Head().Num != 1 {
		t.Fatalf("recovered head = %+v, want journaled block 1", restarted.Manager().Head())
	}
}

func TestNodeOpensPersistentManagerBeforeServices(t *testing.T) {
	cfg := config.Default()
	cfg.Storage.Dir = t.TempDir()
	cfg.Storage.Engine = "pebble"
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	n := New(cfg, Options{Mode: ModeSolidity, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if n.Manager() == nil || n.database == nil || n.committed == nil {
		t.Fatalf("Start did not construct storage/manager: manager=%p database=%p store=%T",
			n.Manager(), n.database, n.committed)
	}
	if err := n.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if n.Manager() != nil || n.committed != nil {
		t.Fatal("Stop left node storage or manager attached")
	}
}

func TestNodeStartRejectsDuplicateStart(t *testing.T) {
	cfg := config.Default()
	cfg.Storage.Dir = t.TempDir()
	cfg.Storage.Engine = "memory"
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	n := New(cfg, Options{Mode: ModeSolidity, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer n.Stop()
	if err := n.Start(context.Background()); err == nil {
		t.Fatal("duplicate Start unexpectedly succeeded")
	}
}

func TestNodeBootstrapsAndRestoresGenesisRoot(t *testing.T) {
	cfg := config.Default()
	cfg.Storage.Dir = t.TempDir()
	cfg.Storage.Engine = "pebble"
	cfg.Genesis = &genesis.Config{Timestamp: 1234, ParentHash: "00", Number: 0}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	n := New(cfg, Options{Mode: ModeSolidity, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("initial Start: %v", err)
	}
	first := n.Manager().Head()
	if first == nil || first.Num != 0 {
		t.Fatalf("initial head = %+v, want genesis", first)
	}
	firstID := append([]byte(nil), first.ID...)
	if err := n.Stop(); err != nil {
		t.Fatal(err)
	}

	n = New(cfg, Options{Mode: ModeSolidity, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("restore Start: %v", err)
	}
	defer n.Stop()
	restored := n.Manager().Head()
	if restored == nil || !bytesEqual(restored.ID, firstID) {
		t.Fatalf("restored head = %+v, want id %x", restored, firstID)
	}
}

func TestNodePersistsAppliedHeadAndStateAcrossRestart(t *testing.T) {
	cfg := config.Default()
	cfg.Storage.Dir = t.TempDir()
	cfg.Storage.Engine = "pebble"
	cfg.Genesis = &genesis.Config{Timestamp: 1234, ParentHash: "00", Number: 0}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	n := New(cfg, Options{Mode: ModeSolidity, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("initial Start: %v", err)
	}
	if err := n.Manager().State().Accounts.Put(&core.Account{Address: addrA, Balance: 1000}); err != nil {
		t.Fatal(err)
	}
	// Pre-create the receiver so this restart test isolates persistence rather than the
	// native CREATE_ACCOUNT_FEE path.
	if err := n.Manager().State().Accounts.Put(&core.Account{Address: addrB}); err != nil {
		t.Fatal(err)
	}
	parent := append([]byte(nil), n.Manager().Head().ID...)
	b := mkBlock(t, 1, parent, 2234, timedTransfer(t, addrA, addrB, 100))
	if err := n.Manager().PushBlock(b); err != nil {
		t.Fatalf("PushBlock: %v", err)
	}
	if err := n.Stop(); err != nil {
		t.Fatalf("first Stop: %v", err)
	}

	n = New(cfg, Options{Mode: ModeSolidity, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("restore Start: %v", err)
	}
	defer n.Stop()
	if n.Manager().Head() == nil || n.Manager().Head().Num != 1 {
		t.Fatalf("restored head = %+v, want block 1", n.Manager().Head())
	}
	if got := bal(t, n.Manager(), addrA); got != 900 {
		t.Fatalf("restored sender balance = %d, want 900", got)
	}
	if got := bal(t, n.Manager(), addrB); got != 100 {
		t.Fatalf("restored receiver balance = %d, want 100", got)
	}
}

func TestNodeRestoresCanonicalBlockAncestryAcrossRestart(t *testing.T) {
	cfg := config.Default()
	cfg.Storage.Dir = t.TempDir()
	cfg.Storage.Engine = "pebble"
	cfg.HTTP.Enable = false
	cfg.GRPC.Enable = false
	cfg.JSONRPC.Enable = false
	cfg.Genesis = &genesis.Config{Timestamp: 1234, ParentHash: "00", Number: 0}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	n := New(cfg, Options{Mode: ModeSolidity, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("initial Start: %v", err)
	}
	genesisID := append([]byte(nil), n.Manager().Head().ID...)
	first := mkBlock(t, 1, genesisID, 2234)
	if err := n.Manager().PushBlock(first); err != nil {
		t.Fatalf("push block 1: %v", err)
	}
	firstID := append([]byte(nil), n.Manager().Head().ID...)
	second := mkBlock(t, 2, firstID, 3234)
	if err := n.Manager().PushBlock(second); err != nil {
		t.Fatalf("push block 2: %v", err)
	}
	secondID := append([]byte(nil), n.Manager().Head().ID...)
	if err := n.Stop(); err != nil {
		t.Fatalf("first Stop: %v", err)
	}

	n = New(cfg, Options{Mode: ModeSolidity, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("restore Start: %v", err)
	}
	defer n.Stop()
	if got := n.Manager().Head(); got == nil || got.Num != 2 || !bytesEqual(got.ID, secondID) {
		t.Fatalf("restored head = %+v, want block 2 id %x", got, secondID)
	}
	for number, want := range map[int64][]byte{0: genesisID, 1: firstID, 2: secondID} {
		got, err := n.Manager().BlockByNumber(number)
		if err != nil {
			t.Fatalf("BlockByNumber(%d): %v", number, err)
		}
		id, err := block.ID(got)
		if err != nil {
			t.Fatal(err)
		}
		if !bytesEqual(id, want) {
			t.Fatalf("BlockByNumber(%d) id = %x, want %x", number, id, want)
		}
	}
}

func TestNodeRejectsGenesisNetworkMismatch(t *testing.T) {
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	good := config.Default()
	good.Storage.Dir, good.Storage.Engine = dir, "pebble"
	good.Genesis = &genesis.Config{Timestamp: 1, ParentHash: "00", Number: 0}
	n := New(good, Options{Mode: ModeSolidity, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = n.Stop()

	bad := config.Default()
	bad.Storage.Dir, bad.Storage.Engine = dir, "pebble"
	bad.Genesis = &genesis.Config{Timestamp: 2, ParentHash: "00", Number: 0}
	n = New(bad, Options{Mode: ModeSolidity, P2PDisabled: true}, logger)
	if err := n.Start(context.Background()); err == nil {
		_ = n.Stop()
		t.Fatal("Start accepted a mismatched persisted genesis")
	}
}
