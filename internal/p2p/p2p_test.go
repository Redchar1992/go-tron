package p2p_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	gotroncrypto "github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/genesis"
	"github.com/Redchar1992/go-tron/internal/node"
	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func newManager(t *testing.T) *node.Manager {
	t.Helper()
	m := node.NewManager(db.NewDatabase(db.NewMemKV()), 0)
	m.DisableFeeAccounting()
	if err := m.InitGenesis(&genesis.Config{Timestamp: 1, ParentHash: "00", Number: 0}); err != nil {
		t.Fatal(err)
	}
	return m
}

func emptyChild(t *testing.T, m *node.Manager) *core.Block {
	t.Helper()
	parent, err := block.ID(m.HeadBlock())
	if err != nil {
		t.Fatal(err)
	}
	root, err := block.CalcTxTrieRoot(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
		Number: 1, ParentHash: parent, Timestamp: 2, TxTrieRoot: root,
	}}}
}

func TestBlockSyncAcrossPeers(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	source := newManager(t)
	if err := source.PushBlock(emptyChild(t, source)); err != nil {
		t.Fatal(err)
	}
	target := newManager(t)

	sourceCfg := &config.Net{P2PPort: 0, P2PVersion: 11111}
	targetCfg := &config.Net{P2PPort: 0, P2PVersion: 11111}
	sourceP2P := p2p.New(sourceCfg, logger)
	targetP2P := p2p.New(targetCfg, logger)
	sourceP2P.SetBackend(source)
	targetP2P.SetBackend(target)
	if err := sourceP2P.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer sourceP2P.Stop()
	if err := targetP2P.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer targetP2P.Stop()
	if err := targetP2P.Connect(context.Background(), sourceP2P.Addr()); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if target.Head() != nil && target.Head().Num == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("target did not sync head: got %+v", target.Head())
}

func TestSignedTransactionRelayAcrossPeers(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	source, target := newManager(t), newManager(t)
	signer, err := gotroncrypto.NewBlockSignerHex("0000000000000000000000000000000000000000000000000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []*node.Manager{source, target} {
		if err := m.State().Accounts.Put(&core.Account{Address: signer.Address(), Balance: 1_000}); err != nil {
			t.Fatal(err)
		}
		if err := m.State().Accounts.Put(&core.Account{Address: []byte{0x41, 0x02}}); err != nil {
			t.Fatal(err)
		}
	}
	param, err := anypb.New(&core.TransferContract{OwnerAddress: signer.Address(), ToAddress: []byte{0x41, 0x02}, Amount: 1})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_TransferContract, Parameter: param,
	}}}}
	sig, err := signer.Sign(actuator.TxID(tx))
	if err != nil {
		t.Fatal(err)
	}
	tx.Signature = [][]byte{sig}
	if _, err := source.PushTransaction(tx); err != nil {
		t.Fatalf("source PushTransaction: %v", err)
	}
	sourceCfg := &config.Net{P2PPort: 0, P2PVersion: 11111}
	targetCfg := &config.Net{P2PPort: 0, P2PVersion: 11111}
	sourceP2P, targetP2P := p2p.New(sourceCfg, logger), p2p.New(targetCfg, logger)
	sourceP2P.SetBackend(source)
	targetP2P.SetBackend(target)
	if err := sourceP2P.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer sourceP2P.Stop()
	if err := targetP2P.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer targetP2P.Stop()
	if err := targetP2P.Connect(context.Background(), sourceP2P.Addr()); err != nil {
		t.Fatal(err)
	}
	source.SetTransactionSink(sourceP2P.BroadcastTransaction)
	target.SetTransactionSink(targetP2P.BroadcastTransaction)
	live := proto.Clone(tx).(*core.Transaction)
	liveTransfer := live.GetRawData().GetContract()[0].GetParameter().GetValue()
	decoded := new(core.TransferContract)
	if err := proto.Unmarshal(liveTransfer, decoded); err != nil {
		t.Fatal(err)
	}
	decoded.Amount = 2
	packed, err := anypb.New(decoded)
	if err != nil {
		t.Fatal(err)
	}
	live.GetRawData().GetContract()[0].Parameter = packed
	live.Signature = nil
	liveSig, err := signer.Sign(actuator.TxID(live))
	if err != nil {
		t.Fatal(err)
	}
	live.Signature = [][]byte{liveSig}
	if _, err := source.PushTransaction(live); err != nil {
		t.Fatalf("live source PushTransaction: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(target.PendingTransactions()) == 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("target did not receive pending transaction; pool=%d", len(target.PendingTransactions()))
}
