package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type nowHead56Backend struct {
	current, second *core.Block
	onRead          func()
	reads, accounts int
}

func (b *nowHead56Backend) HeadBlock() *core.Block {
	b.reads++
	if b.onRead != nil {
		b.onRead()
	}
	if b.reads > 1 && b.second != nil {
		return b.second
	}
	return b.current
}

func (b *nowHead56Backend) Account([]byte) (*core.Account, error) {
	b.accounts++
	return nil, errors.New("unexpected account lookup")
}

type nowHead56Reply struct {
	http          int
	grpc          codes.Code
	body, message string
	block         *core.Block
}

func httpNow56(t *testing.T, s *Server) nowHead56Reply {
	t.Helper()
	rec := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wallet/getnowblock", nil))
	reply := nowHead56Reply{http: rec.Code, body: rec.Body.String()}
	if rec.Code == http.StatusOK {
		reply.block = new(core.Block)
		if err := protojson.Unmarshal(rec.Body.Bytes(), reply.block); err != nil {
			t.Fatalf("bad native response: %v", err)
		}
	} else {
		var data map[string]string
		if json.Unmarshal(rec.Body.Bytes(), &data) != nil || len(data) != 1 || data["Error"] == "" {
			t.Fatalf("want only the public error, got %s", rec.Body)
		}
		reply.message = data["Error"]
	}
	return reply
}

func grpcNow56(t *testing.T, s *Server) nowHead56Reply {
	t.Helper()
	value, err := grpcDesc46(t, walletGRPCServiceDesc, "GetNowBlock").Handler(&walletGRPCServer{api: s}, t.Context(), func(dst any) error {
		if _, ok := dst.(*apiProto.EmptyMessage); !ok {
			t.Fatalf("wrong decode type %T", dst)
		}
		return nil
	}, nil)
	b, _ := value.(*core.Block)
	return nowHead56Reply{block: b, grpc: status.Code(err), message: status.Convert(err).Message()}
}

func checkHeadReads56(t *testing.T, b *nowHead56Backend, count int) {
	t.Helper()
	t.Logf("headReads=%d accountReads=%d", b.reads, b.accounts)
	if b.reads != count || b.accounts != 0 {
		t.Errorf("want %d HeadBlock and no alternate state reads", count)
	}
}

func checkNativeHead56(t *testing.T, reply nowHead56Reply, httpCode int, grpcCode codes.Code, text string, expected *core.Block) {
	t.Helper()
	raw := reply.block.GetBlockHeader().GetRawData()
	t.Logf("HTTP=%d gRPC=%s hasObject=%t height=%d timestampMS=%d txs=%d message=%q body=%s",
		reply.http, reply.grpc, reply.block != nil, raw.GetNumber(), raw.GetTimestamp(), len(reply.block.GetTransactions()),
		reply.message, bytes.TrimSpace([]byte(reply.body)))
	if reply.http != httpCode || reply.grpc != grpcCode || reply.message != text {
		t.Errorf("want HTTP=%d gRPC=%s message=%q", httpCode, grpcCode, text)
	}
	if !proto.Equal(reply.block, expected) {
		t.Error("response did not preserve the expected native block or included an unexpected object")
	}
}

func TestNileNowHeadOriginal(t *testing.T) {
	cfg, zero := nile44(t)
	foreign := mainnet44(t)
	good := newTxBlock53(t, []*core.Transaction{newTx53(163)})
	wrongParent := proto.Clone(good).(*core.Block)
	wrongParent.BlockHeader.RawData.Number = 1
	wrongParent.BlockHeader.RawData.ParentHash = bytes.Repeat([]byte{0x08}, 32)
	negative := proto.Clone(good).(*core.Block)
	negative.BlockHeader.RawData.Number = -1
	negativeTime := proto.Clone(good).(*core.Block)
	negativeTime.BlockHeader.RawData.Timestamp = -1
	later := proto.Clone(good).(*core.Block)
	later.BlockHeader.RawData.Number = 95
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, message string
		head, second  *core.Block
		code, http    int
		grpc          codes.Code
		rebind        bool
	}{
		{"good", "", good, nil, 0, 200, codes.OK, false},
		{"missing-raw", "selected local block is unavailable", &core.Block{BlockHeader: &core.BlockHeader{}}, nil, -32001, 503, codes.Unavailable, false},
		{"negative", "invalid local block header", negative, nil, -32005, 502, codes.DataLoss, false},
		{"negative-time", "invalid local block header", negativeTime, nil, -32005, 502, codes.DataLoss, false},
		{"foreign-zero", "local block does not match the Nile genesis identity", foreign, nil, -32002, 502, codes.DataLoss, false},
		{"wrong-parent-one", "local block does not match the Nile genesis identity", wrongParent, nil, -32002, 502, codes.DataLoss, false},
		{"changed-revision", "node state source changed; retry", good, nil, -32001, 503, codes.Unavailable, true},
		{"two-heads", "", good, later, 0, 200, codes.OK, false},
		{"true-zero", "", zero, nil, 0, 200, codes.OK, false},
		{"restored", "", good, nil, 0, 200, codes.OK, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &nowHead56Backend{current: c.head, second: c.second}
			next := &nowHead56Backend{current: later}
			if c.rebind {
				b.onRead = func() { s.SetBackend(next) }
			}
			var prior int
			before := func() { s.SetBackend(b); b.reads = 0 }
			before()
			reply := rpc44(t, s, "56", "eth_blockNumber", "[]")
			prior = b.reads
			code := 0
			if reply.Error != nil {
				code = reply.Error.Code
			}
			if c.code != 0 {
				// still collect both native responses if this RPC is wrong
				if reply.Error == nil || reply.Result != nil || code != c.code || reply.Error.Message != c.message {
					t.Errorf("RPC result=%s error=%+v, want only error %d %q", reply.Result, reply.Error, c.code, c.message)
				}
			} else {
				want44String(t, reply, fmt.Sprintf("0x%x", c.head.GetBlockHeader().GetRawData().GetNumber()))
			}
			checkHeadReads56(t, b, 1)
			var expected *core.Block
			if c.code == 0 {
				expected = c.head
			}
			before()
			httpReply := httpNow56(t, s)
			httpReads := b.reads
			checkNativeHead56(t, httpReply, c.http, codes.OK, c.message, expected)
			checkHeadReads56(t, b, 1)
			before()
			grpcReply := grpcNow56(t, s)
			checkNativeHead56(t, grpcReply, 0, c.grpc, c.message, expected)
			checkHeadReads56(t, b, 1)
			t.Logf("case=%s rpcResult=%s rpcCode=%d rpcReads=%d http=%d httpReads=%d httpObject=%t grpc=%s grpcReads=%d grpcObject=%t replacementReads=%d",
				c.name, reply.Result, code, prior, httpReply.http, httpReads, httpReply.block != nil,
				grpcReply.grpc, b.reads, grpcReply.block != nil, next.reads)
			checkHeadReads56(t, next, 0)
		})
	}
}

func assertUnavailableOrBadHead56(t *testing.T, s *Server, rpcCode int, httpCode int, grpcCode codes.Code, text string) {
	t.Helper()
	want44Err(t, rpc44(t, s, "56", "eth_blockNumber", "[]"), rpcCode, text)
	checkNativeHead56(t, httpNow56(t, s), httpCode, codes.OK, text, nil)
	checkNativeHead56(t, grpcNow56(t, s), 0, grpcCode, text, nil)
}

func TestNileNowHeadMissingAndMalformed(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	const unavailable = "selected local block is unavailable"
	t.Run("no-backend", func(t *testing.T) {
		assertUnavailableOrBadHead56(t, s, -32001, 503, codes.Unavailable, unavailable)
	})
	for _, c := range []struct {
		name      string
		head      *core.Block
		rpc, http int
		grpc      codes.Code
		message   string
	}{
		{"nil-head", nil, -32001, 503, codes.Unavailable, unavailable},
		{"nil-header", &core.Block{}, -32001, 503, codes.Unavailable, unavailable},
		{"implied-zero", rpc44Head(0), -32002, 502, codes.DataLoss, "local block does not match the Nile genesis identity"},
		{"malformed-header-wire", rpc44Head(91), -32005, 502, codes.DataLoss, "invalid local block header"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.name == "malformed-header-wire" {
				c.head.BlockHeader.RawData.ProtoReflect().SetUnknown([]byte{0x80})
			}
			b := &nowHead56Backend{current: c.head}
			s.SetBackend(b)
			assertUnavailableOrBadHead56(t, s, c.rpc, c.http, c.grpc, c.message)
			checkHeadReads56(t, b, 3)
		})
	}
}

func TestNileNowHeadConfigurationBeforeBackend(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*config.Config)
	}{
		{"wrong-chain-id", func(c *config.Config) { c.ChainID = "0x2b6653dc" }},
		{"copied-genesis", func(c *config.Config) { c.Network, c.ChainID, c.Net.P2PVersion = "", "", 0 }},
		{"wrong-configured-genesis", func(c *config.Config) { c.Genesis.Timestamp++ }},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, good := nile44(t)
			c.edit(cfg)
			s := New(cfg, slog.Default())
			b := &nowHead56Backend{current: good}
			s.SetBackend(b)
			assertUnavailableOrBadHead56(t, s, -32003, 503, codes.Unavailable, "invalid chain identity configuration")
			checkHeadReads56(t, b, 0)
		})
	}
}

type optionalReads56 struct {
	nowHead56Backend
	other int
}

func (b *optionalReads56) BlockByNumber(int64) (*core.Block, error) {
	b.other++
	return nil, errors.New("unexpected history lookup")
}

func (b *optionalReads56) BlockByID([]byte) (*core.Block, error) {
	b.other++
	return nil, errors.New("unexpected history lookup")
}

func (b *optionalReads56) TransactionByID([]byte) (*core.Transaction, *core.Block, error) {
	b.other++
	return nil, nil, errors.New("unexpected transaction lookup")
}

func (b *optionalReads56) TransactionInfoByID([]byte) (*core.TransactionInfo, error) {
	b.other++
	return nil, errors.New("unexpected receipt lookup")
}

func TestNileNowHeadWithoutHistory(t *testing.T) {
	cfg, zero := nile44(t)
	if id := blockID53(t, zero.GetBlockHeader().GetRawData()); id != "0x"+config.NileGenesisID {
		t.Fatalf("configured genesis did not reproduce the independent pinned ID: %s", id)
	}
	child := newTxBlock53(t, []*core.Transaction{newTx53(131), newTx53(163)})
	raw := child.BlockHeader.RawData
	raw.Number, raw.Timestamp = 1, 3817
	raw.ParentHash = nile45Bytes(t, config.NileGenesisID)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, expected string
		block          *core.Block
	}{
		{"zero-with-body", "0x0", zero},
		{"one-with-valid-parent", "0x1", child},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &optionalReads56{nowHead56Backend: nowHead56Backend{current: c.block}}
			s.SetBackend(b)
			t.Logf("native head id=%s height=%d", blockID53(t, c.block.GetBlockHeader().GetRawData()), c.block.GetBlockHeader().GetRawData().GetNumber())
			want44String(t, rpc44(t, s, "56", "eth_blockNumber", "[]"), c.expected)
			checkNativeHead56(t, httpNow56(t, s), 200, codes.OK, "", c.block)
			checkNativeHead56(t, grpcNow56(t, s), 0, codes.OK, "", c.block)
			checkHeadReads56(t, &b.nowHead56Backend, 3)
			if b.other != 0 {
				t.Fatalf("unexpected history/transaction reads: %d", b.other)
			}
		})
	}
}

func TestNileNowHeadReboundToSameBackend(t *testing.T) {
	cfg, _ := nile44(t)
	good := newTxBlock53(t, []*core.Transaction{newTx53(163)})
	s := New(cfg, slog.Default())
	b := &nowHead56Backend{current: good}
	away := &nowHead56Backend{current: rpc44Head(95)}
	b.onRead = func() {
		s.SetBackend(away)
		s.SetBackend(b)
	}
	s.SetBackend(b)
	assertUnavailableOrBadHead56(t, s, -32001, 503, codes.Unavailable, "node state source changed; retry")
	checkHeadReads56(t, b, 3)
	checkHeadReads56(t, away, 0)

	b.onRead = nil
	want44String(t, rpc44(t, s, "56", "eth_blockNumber", "[]"), "0x5b")
	checkNativeHead56(t, httpNow56(t, s), 200, codes.OK, "", good)
	checkNativeHead56(t, grpcNow56(t, s), 0, codes.OK, "", good)
	checkHeadReads56(t, b, 6)
}

func TestNileNowHeadSolidityAndLegacy(t *testing.T) {
	cfg, genesis := nile44(t)
	b := &nowHead56Backend{current: genesis}
	s := New(cfg, slog.Default())
	s.SetBackend(b)
	callSolid := func(server *Server) (any, error) {
		t.Helper()
		var path string
		reply, err := grpcDesc46(t, walletSolidityGRPCServiceDesc, "GetNowBlock").Handler(&walletGRPCServer{api: server}, t.Context(),
			func(any) error { return nil },
			func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				path = info.FullMethod
				return next(ctx, req)
			})
		t.Logf("solid path=%s code=%s hasObject=%t", path, status.Code(err), reply != nil)
		if path != "/protocol.WalletSolidity/GetNowBlock" {
			t.Fatal("wrong Solidity interceptor route")
		}
		return reply, err
	}
	t.Run("no-solid-read", func(t *testing.T) {
		ret, err := callSolid(s)
		if ret != nil || status.Code(err) != codes.Unavailable || status.Convert(err).Message() != "independent solid state is not available" {
			t.Fatal("a latest head must not be exposed as solid")
		}
		checkHeadReads56(t, b, 0)
	})
	t.Run("legacy-passthrough", func(t *testing.T) {
		legacy := New(config.Default(), slog.Default())
		control := &nowHead56Backend{current: &core.Block{BlockHeader: &core.BlockHeader{}}}
		legacy.SetBackend(control)
		want44String(t, rpc44(t, legacy, "56", "eth_blockNumber", "[]"), "0x0")
		checkNativeHead56(t, httpNow56(t, legacy), 200, codes.OK, "", control.current)
		checkNativeHead56(t, grpcNow56(t, legacy), 0, codes.OK, "", control.current)
		ret, err := callSolid(legacy)
		block, _ := ret.(*core.Block)
		if err != nil || !proto.Equal(block, control.current) {
			t.Fatalf("legacy Solidity alias changed: %v", err)
		}
	})
}
