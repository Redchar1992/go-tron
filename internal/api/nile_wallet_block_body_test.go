package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type walletBody59Backend struct {
	rpc45Backend
	other int
}

func (b *walletBody59Backend) Account([]byte) (*core.Account, error) {
	b.other++
	return nil, errors.New("unexpected account lookup")
}
func (b *walletBody59Backend) TransactionByID([]byte) (*core.Transaction, *core.Block, error) {
	b.other++
	return nil, nil, errors.New("unexpected transaction lookup")
}
func (b *walletBody59Backend) TransactionInfoByID([]byte) (*core.TransactionInfo, error) {
	b.other++
	return nil, errors.New("unexpected receipt lookup")
}

func walletTargets59(t *testing.T, candidate *core.Block) []walletTarget47 {
	t.Helper()
	raw := candidate.GetBlockHeader().GetRawData()
	return []walletTarget47{
		number47(raw.GetNumber()),
		id47(t, blockID53(t, raw)[2:]),
		{method: "GetNowBlock", path: "/wallet/getnowblock", in: &apiProto.EmptyMessage{}},
	}
}

func restoredBlock59(t *testing.T) *core.Block {
	t.Helper()
	first, second := newTx53(131), newTx53(163)
	second.Ret = []*core.Transaction_Result{{Fee: 12, ContractRet: core.Transaction_Result_REVERT}}
	return newTxBlock53(t, []*core.Transaction{first, second})
}

func txIDs59(t *testing.T, b *core.Block) []string {
	t.Helper()
	ids := make([]string, 0, len(b.GetTransactions()))
	for _, tx := range b.GetTransactions() {
		if tx.GetRawData() == nil {
			ids = append(ids, "missing-raw")
			continue
		}
		ids = append(ids, hex.EncodeToString(target53(t, tx)))
	}
	return ids
}

func nativeBody59(t *testing.T, out walletReply47, http int, grpc codes.Code, want *core.Block, why string) {
	t.Helper()
	t.Logf("native HTTP=%d hasObject=%t txs=%d id=%s ids=%q body=%s",
		out.httpCode, out.jsonBlock != nil, len(out.jsonBlock.GetTransactions()), summary47(out.jsonBlock),
		txIDs59(t, out.jsonBlock), out.httpBody)
	t.Logf("native gRPC=%s hasObject=%t txs=%d id=%s ids=%q message=%q",
		out.grpcCode, out.grpcBlock != nil, len(out.grpcBlock.GetTransactions()), summary47(out.grpcBlock),
		txIDs59(t, out.grpcBlock), out.grpcMessage)
	if out.httpCode != http || out.grpcCode != grpc {
		t.Errorf("want HTTP=%d gRPC=%s", http, grpc)
	}
	if want != nil {
		if !proto.Equal(out.jsonBlock, want) || !proto.Equal(out.grpcBlock, want) {
			t.Error("native block projection altered header, milliseconds, payload or order")
		}
		return
	}
	var errBody map[string]string
	if out.jsonBlock != nil || out.grpcBlock != nil ||
		json.Unmarshal([]byte(out.httpBody), &errBody) != nil || len(errBody) != 1 ||
		errBody["Error"] != why || out.grpcMessage != why {
		t.Error("expected only the public error and no partial block")
	}
}

func readCounts59(t *testing.T, b *walletBody59Backend, method string, id string, number int64) {
	t.Helper()
	t.Logf("method=%s reads head=%d numbers=%v hashes=%v other=%d", method, b.headReads, b.numbers, b.hashes, b.other)
	good := b.other == 0
	switch method {
	case "GetBlockByNum":
		good = good && len(b.numbers) == 2 && b.numbers[0] == number && b.numbers[1] == number &&
			b.headReads == 0 && len(b.hashes) == 0
	case "GetBlockById":
		good = good && len(b.hashes) == 2 && b.hashes[0] == id && b.hashes[1] == id &&
			b.headReads == 0 && len(b.numbers) == 0
	case "GetNowBlock":
		good = good && b.headReads == 2 && len(b.numbers) == 0 && len(b.hashes) == 0
	default:
		t.Fatalf("unsupported test method %s", method)
	}
	if !good {
		t.Error("each transport must do exactly its single selected read and no other lookup")
	}
}

func TestNileWalletBlockBodyOriginal(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	history := nile45Sample(t)
	raw := history.GetBlockHeader().GetRawData()
	if oracle := blockID53(t, raw); oracle != nile45Hash {
		t.Fatalf("historical header pin mismatch: %s", oracle)
	}
	const rootConflict = "invalid or mismatched local block transaction root"
	const duplicate = "duplicate local block transaction ID"
	for _, c := range []struct {
		name, why string
		rpcCode   int
		makeBlock func() *core.Block
	}{
		{"valid", "", 0, func() *core.Block { return restoredBlock59(t) }},
		{"header-only", "", 0, func() *core.Block { return proto.Clone(history).(*core.Block) }},
		{"attached-unrelated", rootConflict, -32015, func() *core.Block {
			b := proto.Clone(history).(*core.Block)
			b.Transactions = restoredBlock59(t).Transactions
			if blockID53(t, b.GetBlockHeader().GetRawData()) != nile45Hash {
				t.Fatal("the archive header must not change")
			}
			return b
		}},
		{"reordered", rootConflict, -32015, func() *core.Block {
			b := restoredBlock59(t)
			b.Transactions[0], b.Transactions[1] = b.Transactions[1], b.Transactions[0]
			return b
		}},
		{"duplicate-valid-root", duplicate, -32016, func() *core.Block {
			first := newTx53(131)
			second := proto.Clone(first).(*core.Transaction)
			second.Ret = []*core.Transaction_Result{{Fee: 12}}
			if proto.Equal(first, second) || !bytes.Equal(target53(t, first), target53(t, second)) {
				t.Fatal("duplicate must have different full bytes but same raw ID")
			}
			return newTxBlock53(t, []*core.Transaction{first, second})
		}},
		{"restored", "", 0, func() *core.Block { return restoredBlock59(t) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			candidate := c.makeBlock()
			raw := candidate.GetBlockHeader().GetRawData()
			id := blockID53(t, raw)
			t.Logf("case=%s height=%d id=%s declaredRoot=%x independentRoot=%x",
				c.name, raw.GetNumber(), id, raw.GetTxTrieRoot(), root53(t, candidate.GetTransactions()))
			// Compare to G55, using a separate reader because that JSON-RPC
			// path intentionally performs a genesis point check.
			s.SetBackend(&rpc45Backend{head: candidate, response: candidate, zero: zero})
			result := selectors55(id, raw.GetNumber())[1].call(t, s, "false")
			if c.rpcCode != 0 {
				want44Err(t, result, c.rpcCode, c.why)
			} else if c.name == "header-only" {
				if body := decodeBlock55(t, result, candidate, raw.GetTimestamp()/1000); string(body) != "null" {
					t.Error("G55 must report that history body is missing")
				}
			} else {
				assertBlockTx55(t, result, candidate, false)
			}
			for _, q := range walletTargets59(t, candidate) {
				t.Run(q.method, func(t *testing.T) {
					b := &walletBody59Backend{rpc45Backend: rpc45Backend{head: candidate, response: candidate, zero: zero}}
					s.SetBackend(b)
					got := query47(t, s, q)
					t.Logf("case=%s method=%s http=%d grpc=%s httpObject=%t grpcObject=%t httpTxs=%d grpcTxs=%d", c.name, q.method,
						got.httpCode, got.grpcCode, got.jsonBlock != nil, got.grpcBlock != nil,
						len(got.jsonBlock.GetTransactions()), len(got.grpcBlock.GetTransactions()))
					if c.rpcCode == 0 {
						nativeBody59(t, got, 200, codes.OK, candidate, "")
					} else {
						nativeBody59(t, got, 502, codes.DataLoss, nil, c.why)
					}
					readCounts59(t, b, q.method, id[2:], raw.GetNumber())
				})
			}
		})
	}
}

func TestNileWalletBlockBodyCommitments(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, why string
		http      int
		grpc      codes.Code
		makeBlock func() *core.Block
	}{
		{"verified-empty", "", 200, codes.OK, func() *core.Block { return newTxBlock53(t, nil) }},
		{"true-genesis", "", 200, codes.OK, func() *core.Block {
			raw := zero.GetBlockHeader().GetRawData()
			if blockID53(t, raw) != "0x"+config.NileGenesisID || len(zero.Transactions) != 3 ||
				!bytes.Equal(raw.GetTxTrieRoot(), root53(t, zero.Transactions)) {
				t.Fatal("independent oracle does not match the Nile genesis fixture")
			}
			return zero
		}},
		{"reversed-with-new-root", "", 200, codes.OK, func() *core.Block {
			b := restoredBlock59(t)
			b.Transactions[0], b.Transactions[1] = b.Transactions[1], b.Transactions[0]
			b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
			return b
		}},
		{"wrong-root", "invalid or mismatched local block transaction root", 502, codes.DataLoss, func() *core.Block {
			b := restoredBlock59(t)
			b.BlockHeader.RawData.TxTrieRoot[31] ^= 1
			return b
		}},
		{"missing-raw-data-matching-root", "invalid local transaction data", 502, codes.DataLoss, func() *core.Block {
			b := restoredBlock59(t)
			b.Transactions[1].RawData = nil
			b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
			return b
		}},
		{"unstable-map-order", "original transaction bytes are needed to verify this block root", 503, codes.Unavailable, func() *core.Block {
			b := restoredBlock59(t)
			b.Transactions[1].Ret[0].CancelUnfreezeV2Amount = map[string]int64{"a": 2, "z": 4}
			b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
			return b
		}},
		{"unencodable-full-transaction", "invalid local transaction data", 502, codes.DataLoss, func() *core.Block {
			b := restoredBlock59(t)
			b.Transactions[1].Ret[0].AssetIssueID = string([]byte{0xff})
			return b
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			block := c.makeBlock()
			raw := block.GetBlockHeader().GetRawData()
			for _, q := range walletTargets59(t, block) {
				t.Run(q.method, func(t *testing.T) {
					b := &walletBody59Backend{rpc45Backend: rpc45Backend{head: block, response: block, zero: zero}}
					s.SetBackend(b)
					var want *core.Block
					if c.http == 200 {
						want = block
					}
					nativeBody59(t, query47(t, s, q), c.http, c.grpc, want, c.why)
					readCounts59(t, b, q.method, blockID53(t, raw)[2:], raw.GetNumber())
				})
			}
		})
	}
}

func TestNileWalletBlockBodyRebindAndRecover(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	block := restoredBlock59(t)
	raw := block.GetBlockHeader().GetRawData()
	id := blockID53(t, raw)[2:]
	for _, q := range walletTargets59(t, block) {
		t.Run(q.method, func(t *testing.T) {
			good := &walletBody59Backend{rpc45Backend: rpc45Backend{head: block, response: block, zero: zero}}
			stale := &walletBody59Backend{rpc45Backend: rpc45Backend{head: block, response: block, zero: zero}}
			change := func() { s.SetBackend(good) }
			stale.onRead, stale.onHead = change, change
			got := query47(t, s, q, func() { s.SetBackend(stale) })
			nativeBody59(t, got, 503, codes.Unavailable, nil, "node state source changed; retry")
			readCounts59(t, stale, q.method, id, raw.GetNumber())
			if good.headReads != 0 || len(good.numbers)+len(good.hashes) != 0 || good.other != 0 {
				t.Fatal("stale request reread the replacement source")
			}
			nativeBody59(t, query47(t, s, q), 200, codes.OK, block, "")
			readCounts59(t, good, q.method, id, raw.GetNumber())
		})
	}
}

func TestNileWalletBlockBodyDoesNotGateHeaderDiagnostics(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	h := nile45Sample(t)
	h.Transactions = restoredBlock59(t).Transactions // Not committed by the archived header.
	b := &walletBody59Backend{rpc45Backend: rpc45Backend{head: h, response: h, zero: zero}}
	s.SetBackend(b)
	want44String(t, rpc44(t, s, "59", "eth_blockNumber", "[]"), "0x466671b")
	expectedNodeInfo57(t, cfg, httpNodeInfo57(t, s), grpcNodeInfo57(t, s), h)
	if b.headReads != 3 || len(b.numbers)+len(b.hashes)+b.other != 0 {
		t.Fatal("height/diagnostics should each read only the head")
	}
	b.headReads = 0
	q := walletTargets59(t, h)[2]
	nativeBody59(t, query47(t, s, q), 502, codes.DataLoss, nil, "invalid or mismatched local block transaction root")
	readCounts59(t, b, q.method, nile45Hash[2:], nile45Height)
}

func TestNileWalletBlockBodyLegacyAndSolidity(t *testing.T) {
	cfg, zero := nile44(t)
	block := restoredBlock59(t)
	block.BlockHeader.RawData.TxTrieRoot[31] ^= 1
	id := blockID53(t, block.GetBlockHeader().GetRawData())[2:]
	for _, q := range walletTargets59(t, block) {
		t.Run(q.method, func(t *testing.T) {
			legacy := New(config.Default(), slog.Default())
			b := &walletBody59Backend{rpc45Backend: rpc45Backend{head: block, response: block}}
			legacy.SetBackend(b)
			nativeBody59(t, query47(t, legacy, q), 200, codes.OK, block, "")
			readCounts59(t, b, q.method, id, block.GetBlockHeader().GetRawData().GetNumber())

			s := New(cfg, slog.Default())
			b = &walletBody59Backend{rpc45Backend: rpc45Backend{head: block, response: block, zero: zero}}
			s.SetBackend(b)
			ret, err := grpcDesc46(t, walletSolidityGRPCServiceDesc, q.method).Handler(&walletGRPCServer{api: s}, t.Context(), func(dst any) error {
				proto.Merge(dst.(proto.Message), q.in)
				return nil
			}, nil)
			t.Logf("solid method=%s code=%s hasObject=%t heads=%d numbers=%v hashes=%v other=%d",
				q.method, status.Code(err), ret != nil, b.headReads, b.numbers, b.hashes, b.other)
			if ret != nil || status.Code(err) != codes.Unavailable ||
				status.Convert(err).Message() != "independent solid state is not available" ||
				b.headReads != 0 || len(b.numbers)+len(b.hashes)+b.other != 0 {
				t.Fatal("Solidity must still reject with zero backend reads")
			}
		})
	}
}
