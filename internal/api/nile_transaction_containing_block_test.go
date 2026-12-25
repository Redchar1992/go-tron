package api

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func containingRows61() []*core.Transaction {
	first, second, third := newTx53(131), newTx53(163), newTx53(197)
	second.Ret = []*core.Transaction_Result{{ContractRet: core.Transaction_Result_REVERT, Fee: 12}}
	return []*core.Transaction{first, second, third}
}

func lookupBackend61(t *testing.T, zero, containing *core.Block, target *core.Transaction) *txHash53Backend {
	t.Helper()
	return &txHash53Backend{
		head: containing, zero: zero, containing: containing, row: proto.Clone(target).(*core.Transaction),
	}
}

func containingBlockControl61(t *testing.T, s *Server, zero, candidate *core.Block, good bool, why string) {
	t.Helper()
	b := &walletBody59Backend{rpc45Backend: rpc45Backend{head: candidate, zero: zero, response: candidate}}
	s.SetBackend(b)
	raw := candidate.GetBlockHeader().GetRawData()
	out := query47(t, s, number47(raw.GetNumber()))
	t.Logf("containing-block HTTP=%d gRPC=%s hasHTTP=%t hasGRPC=%t", out.httpCode, out.grpcCode, out.jsonBlock != nil, out.grpcBlock != nil)
	if good {
		nativeBody59(t, out, 200, codes.OK, candidate, "")
	} else {
		nativeBody59(t, out, 502, codes.DataLoss, nil, why)
	}
	readCounts59(t, b, "GetBlockByNum", blockID53(t, raw)[2:], raw.GetNumber())
}

func resultTxIssue61(t *testing.T, rpc rpc44Reply, code int, why string) {
	t.Helper()
	if rpc.Result != nil || rpc.Error == nil || rpc.Error.Code != code || rpc.Error.Message != why {
		t.Errorf("want only RPC error %d %q, got result=%s error=%+v", code, why, rpc.Result, rpc.Error)
	}
}

func TestNileTransactionContainingBlockOriginal(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	const conflict = "local transaction or block conflicts with lookup"
	const duplicate = "duplicate local block transaction ID"
	const header = "invalid local block header"
	for _, c := range []struct {
		name, why, blockWhy string
		code                int
	}{
		{"reference", "", "", 0},
		{"other-duplicate", duplicate, duplicate, -32016},
		{"damaged-block-header", header, header, -32005},
		{"duplicate-target", conflict, duplicate, -32013},
		{"restored", "", "", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			rows := containingRows61()
			targetIndex := 0
			switch c.name {
			case "other-duplicate":
				rows[2] = proto.Clone(rows[1]).(*core.Transaction)
			case "duplicate-target":
				rows[2] = proto.Clone(rows[0]).(*core.Transaction)
			case "restored":
				targetIndex = 1
			}
			candidate := newTxBlock53(t, rows)
			raw := candidate.GetBlockHeader().GetRawData()
			if c.name == "damaged-block-header" {
				raw.ProtoReflect().SetUnknown([]byte{0x80})
			}
			target := rows[targetIndex]
			id := target53(t, target)
			oracle := root53(t, rows)
			if !bytes.Equal(oracle, raw.GetTxTrieRoot()) {
				t.Fatal("a root mismatch would mask the intended failure")
			}
			t.Logf("case=%s wireBlockID=%s independentRoot=%x target=%x index=%d ids=%q", c.name,
				blockID53(t, raw), oracle, id, targetIndex, txIDs59(t, candidate))
			containingBlockControl61(t, s, zero, candidate, c.code == 0, c.blockWhy)

			b := lookupBackend61(t, zero, candidate, target)
			s.SetBackend(b)
			native := queryTxWallet54(t, s, id, nil)
			callsTx53(t, b, id, 2, 0, 0)
			rpc := requestTx53(t, s, id)
			actual := 0
			if rpc.Error != nil {
				actual = rpc.Error.Code
			}
			t.Logf("case=%s http=%d grpc=%s httpObject=%t grpcObject=%t rpcCode=%d rpcResult=%t txReads=%d headReads=%d zeroReads=%d other=%d",
				c.name, native.http, native.code, native.protoHTTP != nil, native.grpc != nil, actual,
				rpc.Result != nil, len(b.targets), b.heads, b.zeros, b.other)
			if c.code == 0 {
				assertTxWallet54(t, native, 200, codes.OK, "", target)
				assertTx53(t, rpc, target, candidate, targetIndex)
				callsTx53(t, b, id, 3, 1, 1)
			} else {
				assertTxWallet54(t, native, 502, codes.DataLoss, c.why, nil)
				resultTxIssue61(t, rpc, c.code, c.why)
				callsTx53(t, b, id, 3, 0, 0)
			}
		})
	}
}

func TestNileTransactionContainingBlockConflicts(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	const conflict = "local transaction or block conflicts with lookup"
	const wrongParent = "local block does not match the Nile genesis identity"
	for _, c := range []struct {
		name, why, blockWhy string
		code                int
		edit                func(*core.Block)
	}{
		{"other-id-different-result", "duplicate local block transaction ID", "duplicate local block transaction ID", -32016,
			func(b *core.Block) {
				rows := b.Transactions
				copyB := proto.Clone(rows[1]).(*core.Transaction)
				copyB.Ret[0].Fee++
				if proto.Equal(rows[1], copyB) || !bytes.Equal(target53(t, rows[1]), target53(t, copyB)) {
					t.Fatal("expected different full bytes for the same raw ID")
				}
				rows[2] = copyB
				b.BlockHeader.RawData.TxTrieRoot = root53(t, rows)
			}},
		{"target-repeat-after-other-repeat", conflict, "duplicate local block transaction ID", -32013,
			func(b *core.Block) {
				rows := b.Transactions
				rows[2] = proto.Clone(rows[1]).(*core.Transaction)
				b.Transactions = append(rows, proto.Clone(rows[0]).(*core.Transaction))
				b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
			}},
		{"missing-member-raw", "invalid local transaction data", "invalid local transaction data", -32014,
			func(b *core.Block) {
				b.Transactions[2].RawData = nil
				b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
			}},
		{"mismatched-root", conflict, "invalid or mismatched local block transaction root", -32013,
			func(b *core.Block) { b.BlockHeader.RawData.TxTrieRoot[31] ^= 1 }},
		{"same-prefix-wrong-one-parent", wrongParent, "local block conflicts with requested height, ID, or Nile genesis", -32002,
			func(b *core.Block) {
				b.BlockHeader.RawData.Number = 1
				b.BlockHeader.RawData.ParentHash = nile45Bytes(t, config.NileGenesisID)
				b.BlockHeader.RawData.ParentHash[31] ^= 1
			}},
		{"missing-one-parent", wrongParent, "local block conflicts with requested height, ID, or Nile genesis", -32002,
			func(b *core.Block) { b.BlockHeader.RawData.Number = 1 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			containing := newTxBlock53(t, containingRows61())
			c.edit(containing)
			raw := containing.GetBlockHeader().GetRawData()
			t.Logf("case=%s containingID=%s declaredRoot=%x oracleRoot=%x",
				c.name, blockID53(t, raw), raw.GetTxTrieRoot(), root53(t, containing.Transactions))
			containingBlockControl61(t, s, zero, containing, false, c.blockWhy)
			target := containing.Transactions[0]
			b := lookupBackend61(t, zero, containing, target)
			id := target53(t, target)
			s.SetBackend(b)
			assertTxWallet54(t, queryTxWallet54(t, s, id, nil), 502, codes.DataLoss, c.why, nil)
			callsTx53(t, b, id, 2, 0, 0)
			resultTxIssue61(t, requestTx53(t, s, id), c.code, c.why)
			callsTx53(t, b, id, 3, 0, 0)
		})
	}
}

func TestNileTransactionContainingBlockLegalHeader(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, name := range []string{"correct-one-parent", "legal-unknown"} {
		t.Run(name, func(t *testing.T) {
			candidate := newTxBlock53(t, containingRows61())
			raw := candidate.GetBlockHeader().GetRawData()
			cleanID := blockID53(t, raw)
			if name == "correct-one-parent" {
				raw.Number = 1
				raw.ParentHash = nile45Bytes(t, config.NileGenesisID)
				containingBlockControl61(t, s, zero, candidate, true, "")
			} else {
				unknown := protowire.AppendBytes(protowire.AppendTag(nil, 125, protowire.BytesType), []byte{2, 7, 9})
				raw.ProtoReflect().SetUnknown(unknown)
				if blockID53(t, raw) == cleanID {
					t.Fatal("the legal unknown bytes must participate in the original wire ID")
				}
				b := &rpc45Backend{head: candidate, response: candidate, zero: zero}
				s.SetBackend(b)
				q := selectors55(blockID53(t, raw), raw.GetNumber())[2]
				assertBlockTx55(t, q.call(t, s, "true"), candidate, true)
			}
			t.Logf("case=%s valid original blockID=%s txRoot=%x unknown=%x timeMS=%d",
				name, blockID53(t, raw), root53(t, candidate.Transactions), raw.ProtoReflect().GetUnknown(), raw.GetTimestamp())
			target := candidate.Transactions[1]
			b := lookupBackend61(t, zero, candidate, target)
			id := target53(t, target)
			s.SetBackend(b)
			assertTxWallet54(t, queryTxWallet54(t, s, id, nil), 200, codes.OK, "", target)
			callsTx53(t, b, id, 2, 0, 0)
			assertTx53(t, requestTx53(t, s, id), target, candidate, 1)
			callsTx53(t, b, id, 3, 1, 1)
		})
	}
}

func TestNileTransactionContainingBlockAbsenceAndUncertainty(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, why string
		err       error
		http, rpc int
		grpc      codes.Code
	}{
		{"definite-absence", "transaction not found", fmt.Errorf("private lookup: %w", db.ErrNotFound), 404, 0, codes.NotFound},
		{"unretained-not-proven-absent", "could not read selected local transaction", errors.New("manager: transaction c0ffee not retained"), 500, -32603, codes.Internal},
		{"no-capsule-no-error", "selected local transaction or block is unavailable", nil, 503, -32001, codes.Unavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			candidate := newTxBlock53(t, containingRows61())
			id := target53(t, candidate.Transactions[0])
			b := &txHash53Backend{head: candidate, zero: zero, err: c.err}
			s.SetBackend(b)
			assertTxWallet54(t, queryTxWallet54(t, s, id, nil), c.http, c.grpc, c.why, nil)
			callsTx53(t, b, id, 2, 0, 0)
			rpc := requestTx53(t, s, id)
			if c.rpc == 0 {
				if rpc.Error != nil || string(rpc.Result) != "null" {
					t.Fatalf("definite absence should be null, got result=%s error=%+v", rpc.Result, rpc.Error)
				}
				callsTx53(t, b, id, 3, 1, 1)
			} else {
				resultTxIssue61(t, rpc, c.rpc, c.why)
				callsTx53(t, b, id, 3, 0, 0)
			}
		})
	}
}

func TestNileTransactionContainingBlockRebindAndRecover(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	valid := newTxBlock53(t, containingRows61())
	target := valid.Transactions[1]
	id := target53(t, target)
	good := lookupBackend61(t, zero, valid, target)
	badRows := containingRows61()
	badRows[2] = proto.Clone(badRows[1]).(*core.Transaction)
	repeated := newTxBlock53(t, badRows)
	stale := lookupBackend61(t, zero, repeated, target)
	stale.onRead = func([]byte) { s.SetBackend(good) }
	before := func() { s.SetBackend(stale) }
	const rebound = "node state source changed during transaction lookup"

	assertTxWallet54(t, queryTxWallet54(t, s, id, before), 503, codes.Unavailable, rebound, nil)
	callsTx53(t, stale, id, 2, 0, 0)
	before()
	resultTxIssue61(t, requestTx53(t, s, id), -32001, rebound)
	callsTx53(t, stale, id, 3, 0, 0)
	callsTx53(t, good, id, 0, 0, 0)

	assertTxWallet54(t, queryTxWallet54(t, s, id, nil), 200, codes.OK, "", target)
	callsTx53(t, good, id, 2, 0, 0)
	assertTx53(t, requestTx53(t, s, id), target, valid, 1)
	callsTx53(t, good, id, 3, 1, 1)
}
