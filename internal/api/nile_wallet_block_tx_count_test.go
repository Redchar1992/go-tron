package api

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Redchar1992/go-tron/internal/config"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const walletTxCount91 = "GetTransactionCountByBlockNum"

func descriptorMethodCount91(d *grpc.ServiceDesc) int {
	n := 0
	for _, m := range d.Methods {
		if m.MethodName == walletTxCount91 {
			n++
		}
	}
	return n
}

func TestNileWalletBlockTxCountOriginal91(t *testing.T) {
	cfg, zero := nile44(t)
	one, unknown, synthetic := firstHistoricalHead63(t), nile45Sample(t), syntheticBlock86(t)
	id0, id1 := archiveAnchors88(t, zero, one)
	if h := unknown.GetBlockHeader().GetRawData(); blockID53(t, h) != nile45Hash ||
		bytes.Equal(h.GetTxTrieRoot(), root53(t, nil)) {
		t.Fatal("historic header must not prove an empty block")
	}
	s := New(cfg, slog.Default())
	d := s.walletGRPCDescriptor()
	t.Logf("selected=%v legacy=%v solidity=%v", methodNames86(d), methodNames86(&walletGRPCServiceDesc),
		methodNames86(&walletSolidityGRPCServiceDesc))
	for _, protoService := range []string{"Wallet", "WalletSolidity"} {
		protoSvc := apiProto.File_api_api_proto.Services().ByName(protoreflect.Name(protoService))
		method := protoSvc.Methods().ByName(walletTxCount91)
		if method == nil || method.IsStreamingClient() || method.IsStreamingServer() ||
			method.Input().FullName() != "protocol.NumberMessage" || method.Output().FullName() != "protocol.NumberMessage" {
			t.Fatalf("unexpected %s protobuf declaration: %v", protoService, method)
		}
		t.Logf("proto %s/%s input=%s output=%s", protoSvc.FullName(), method.Name(), method.Input().FullName(), method.Output().FullName())
	}
	t.Run("production-inventory", func(t *testing.T) {
		selected, legacy, solid := descriptorMethodCount91(d), descriptorMethodCount91(&walletGRPCServiceDesc), descriptorMethodCount91(&walletSolidityGRPCServiceDesc)
		t.Logf("registered Nile=%d legacy=%d solidity=%d", selected, legacy, solid)
		if selected != 1 || legacy != 0 || solid != 0 {
			t.Errorf("wanted one ordinary Nile handler and no legacy/Solidity handlers")
		}
	})
	for _, c := range []struct {
		name, id string
		block    *core.Block
		rows     int
	}{
		{"genesis", id0, zero, 3},
		{"archive-empty", id1, one, 0},
		{"local-two", blockID53(t, synthetic.GetBlockHeader().GetRawData()), synthetic, 2},
		{"archive-header-only", nile45Hash, unknown, -1},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &blockV2Backend86{block: c.block}
			s.SetBackend(b)
			h := c.block.GetBlockHeader().GetRawData()
			result, err := invokeBlockV286(t, s, d, num86, h.GetNumber(), nil)
			if c.rows < 0 {
				assertFailure86(t, result, err, codes.Unavailable, "complete local block body is not available")
			} else {
				ext, ok := result.(*apiProto.BlockExtention)
				if !ok || err != nil || len(ext.GetTransactions()) != c.rows ||
					!bytes.Equal(root53(t, c.block.Transactions), h.GetTxTrieRoot()) ||
					c.id != "0x"+hex.EncodeToString(ext.GetBlockid()) {
					t.Fatalf("old v2 returned wrong body or ID: %T %v", result, err)
				}
				t.Logf("v2 height=%d blockID=%s rows=%d", h.GetNumber(), c.id, c.rows)
			}
			if !slices.Equal(b.reads, []string{readPoint86(num86, h.GetNumber())}) {
				t.Fatalf("unexpected v2 data reads: %v", b.reads)
			}
		})
	}
}

func invokeWalletCount91(t *testing.T, s *Server, d *grpc.ServiceDesc, height int64, interceptor grpc.UnaryServerInterceptor) (any, error) {
	t.Helper()
	wire := marshal53(t, &apiProto.NumberMessage{Num: height})
	result, err := grpcDesc46(t, *d, walletTxCount91).Handler(&walletGRPCServer{api: s}, t.Context(), func(dst any) error {
		req, ok := dst.(*apiProto.NumberMessage)
		if !ok {
			t.Fatalf("wrong decode target: %T", dst)
		}
		return proto.Unmarshal(wire, req)
	}, interceptor)
	t.Logf("request=/protocol.Wallet/%s height=%d requestWire=%x code=%s responseType=%T hasResponse=%t",
		walletTxCount91, height, wire, status.Code(err), result, result != nil)
	return result, err
}

func wantWalletCount91(t *testing.T, result any, err error, expected int64) {
	t.Helper()
	msg, ok := result.(*apiProto.NumberMessage)
	if err != nil || !ok || msg == nil || msg.GetNum() != expected {
		t.Fatalf("want non-nil NumberMessage{%d}, got %T %v %v", expected, result, result, err)
	}
	wire := marshal53(t, msg)
	var decoded apiProto.NumberMessage
	if parseErr := proto.Unmarshal(wire, &decoded); parseErr != nil || !proto.Equal(&decoded, msg) ||
		(expected == 0 && len(wire) != 0) {
		t.Fatalf("unexpected response wire for %d: %x %v", expected, wire, parseErr)
	}
	t.Logf("response NumberMessage.num=%d wire=%x wireLen=%d", msg.GetNum(), wire, len(wire))
}

func countReads91(t *testing.T, b *blockV2Backend86, want ...string) {
	t.Helper()
	t.Logf("backend reads=%v", b.reads)
	reads86(t, b, want...)
}

func TestNileWalletBlockTxCountProjection91(t *testing.T) {
	cfg, zero := nile44(t)
	one := firstHistoricalHead63(t)
	s := New(cfg, slog.Default())
	d := s.walletGRPCDescriptor()
	synthetic := syntheticBlock86(t)
	if synthetic.Transactions[0].Ret[0].GetContractRet() != core.Transaction_Result_SUCCESS ||
		synthetic.Transactions[1].Ret[0].GetContractRet() != core.Transaction_Result_REVERT {
		t.Fatal("fixture must count both original execution outcomes")
	}
	for _, c := range []struct {
		name string
		b    *core.Block
		num  int64
	}{
		{"genesis", zero, 3},
		{"archive-empty", one, 0},
		{"local-success-and-revert", synthetic, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := c.b.BlockHeader.RawData
			if !bytes.Equal(h.GetTxTrieRoot(), root53(t, c.b.Transactions)) || int64(len(c.b.Transactions)) != c.num {
				t.Fatal("fixture root or independent count mismatch")
			}
			b := &blockV2Backend86{block: c.b}
			s.SetBackend(b)
			for _, withInterceptor := range []bool{false, true} {
				t.Run(fmt.Sprintf("intercepted=%t", withInterceptor), func(t *testing.T) {
					var i grpc.UnaryServerInterceptor
					var path string
					if withInterceptor {
						i = func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
							path = info.FullMethod
							message, ok := req.(*apiProto.NumberMessage)
							if !ok || message.GetNum() != h.GetNumber() {
								t.Fatalf("interceptor saw wrong target: %T %v", req, req)
							}
							return next(ctx, req)
						}
					}
					result, err := invokeWalletCount91(t, s, d, h.GetNumber(), i)
					if withInterceptor && path != "/protocol.Wallet/"+walletTxCount91 {
						t.Fatalf("interceptor saw bad full path: %q", path)
					}
					wantWalletCount91(t, result, err, c.num)
					countReads91(t, b, readPoint86(num86, h.GetNumber()))
				})
			}
		})
	}
}

func TestNileWalletBlockTxCountInvalidCandidate91(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	d := s.walletGRPCDescriptor()
	valid := syntheticBlock86(t)
	mutate := func(change func(*core.Block)) *core.Block {
		b := proto.CloneOf(valid)
		change(b)
		return b
	}
	for _, c := range []struct {
		name, message string
		block         *core.Block
		height        int64
		code          codes.Code
	}{
		{"archived-header-only", "complete local block body is not available", nile45Sample(t), nile45Height, codes.Unavailable},
		{"absent-body-and-root", "complete local block body is not available", mutate(func(b *core.Block) {
			b.Transactions, b.BlockHeader.RawData.TxTrieRoot = nil, nil
		}), 91, codes.Unavailable},
		{"bad-root", "invalid or mismatched local block transaction root", mutate(func(b *core.Block) {
			b.BlockHeader.RawData.TxTrieRoot[0] ^= 1
		}), 91, codes.DataLoss},
		{"reordered-body", "invalid or mismatched local block transaction root", mutate(func(b *core.Block) {
			b.Transactions[0], b.Transactions[1] = b.Transactions[1], b.Transactions[0]
		}), 91, codes.DataLoss},
		{"duplicate-after-root", "duplicate local block transaction ID", mutate(func(b *core.Block) {
			b.Transactions[1].RawData = proto.CloneOf(b.Transactions[0].RawData)
			b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
		}), 91, codes.DataLoss},
		{"bad-nested-encoding", "invalid local transaction data", mutate(func(b *core.Block) {
			b.Transactions[1].Ret[0].ProtoReflect().SetUnknown([]byte{0x80})
			b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
		}), 91, codes.DataLoss},
		{"bad-header", "invalid local block header", mutate(func(b *core.Block) {
			b.BlockHeader.RawData.Version = -1
		}), 91, codes.DataLoss},
		{"wrong-height", "local block conflicts with requested height, ID, or Nile genesis", valid, 90, codes.DataLoss},
		{"unavailable-block", "block lookup is not available", nil, 91, codes.Unavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &blockV2Backend86{block: c.block}
			s.SetBackend(b)
			response, err := invokeWalletCount91(t, s, d, c.height, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				result, err := next(ctx, req)
				if info.FullMethod != "/protocol.Wallet/"+walletTxCount91 || result != nil {
					t.Fatalf("wrong interceptor path or partially returned message: %q %T", info.FullMethod, result)
				}
				return result, err
			})
			assertFailure86(t, response, err, c.code, c.message)
			countReads91(t, b, readPoint86(num86, c.height))
			if c.name == "archived-header-only" {
				control, err := invokeBlockV286(t, s, d, "GetBlockByNum", c.height, nil)
				original, ok := control.(*core.Block)
				if err != nil || !ok || !proto.Equal(original, c.block) {
					t.Fatalf("legacy Wallet v1 header-only lookup changed: %T %v", control, err)
				}
				countReads91(t, b, readPoint86(num86, c.height))
			}
			b.block = valid
			response, err = invokeWalletCount91(t, s, d, 91, nil)
			wantWalletCount91(t, response, err, 2)
			countReads91(t, b, "height:91")
		})
	}
}

func TestNileWalletBlockTxCountBinding91(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	d := s.walletGRPCDescriptor()
	b := &blockV2Backend86{block: zero}
	s.SetBackend(b)
	result, err := invokeWalletCount91(t, s, d, -1, nil)
	assertFailure86(t, result, err, codes.InvalidArgument, "num must be a non-negative decimal height")
	countReads91(t, b)

	b.err = errors.New("synthetic private storage detail")
	result, err = invokeWalletCount91(t, s, d, 0, nil)
	assertFailure86(t, result, err, codes.Unavailable, "could not read selected local block")
	countReads91(t, b, "height:0")
	b.err = nil

	other := &blockV2Backend86{block: zero}
	b.onRead = func() { s.SetBackend(other); s.SetBackend(b) }
	result, err = invokeWalletCount91(t, s, d, 0, nil)
	assertFailure86(t, result, err, codes.Unavailable, "node state source changed; retry")
	countReads91(t, b, "height:0")
	countReads91(t, other)
	b.onRead = nil

	s.SetBackend(nil)
	result, err = invokeWalletCount91(t, s, d, 0, nil)
	assertFailure86(t, result, err, codes.Unavailable, "block lookup is not available")
	countReads91(t, b)
	headOnly := &headOnly46{head: zero}
	s.SetBackend(headOnly)
	result, err = invokeWalletCount91(t, s, d, 0, nil)
	assertFailure86(t, result, err, codes.Unavailable, "block lookup is not available")
	if headOnly.headReads != 0 || headOnly.acctReads != 0 {
		t.Fatal("count must not fall back to the current head")
	}
	s.SetBackend(b)
	empty := firstHistoricalHead63(t)
	b.block = empty
	result, err = invokeWalletCount91(t, s, d, 1, nil)
	wantWalletCount91(t, result, err, 0)
	countReads91(t, b, "height:1")
}

func TestNileWalletBlockTxCountProfiles91(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	d := s.walletGRPCDescriptor()
	old := methodNames86(&walletGRPCServiceDesc)
	if want := append(slices.Clone(old), now86, num86, walletTxCount91); !slices.Equal(methodNames86(d), want) ||
		&d.Methods[0] == &walletGRPCServiceDesc.Methods[0] {
		t.Fatalf("wrong ordinary Nile registration order or shared storage: %v", methodNames86(d))
	}
	solidReads := []string{"GetNowBlock", "GetBlockByNum", "GetBlockById", "GetTransactionById", "GetTransactionInfoById", "GetAccount"}
	if !slices.Equal(methodNames86(&walletSolidityGRPCServiceDesc), solidReads) {
		t.Fatalf("WalletSolidity method inventory changed: %v", methodNames86(&walletSolidityGRPCServiceDesc))
	}
	b := &blockV2Backend86{block: zero}
	s.SetBackend(b)
	bad := *cfg
	bad.ChainID = "wrong"
	for _, c := range []*config.Config{nil, {}, &bad, {Network: "unknown"}} {
		s.cfg = c
		outside := s.walletGRPCDescriptor()
		if outside != &walletGRPCServiceDesc || !slices.Equal(methodNames86(outside), old) ||
			descriptorMethodCount91(outside) != 0 {
			t.Fatalf("non-Nile or invalid profile received new methods: %v", methodNames86(outside))
		}
		result, err := invokeWalletCount91(t, s, d, 0, nil)
		assertFailure86(t, result, err, codes.Unavailable, "invalid chain identity configuration")
		countReads91(t, b)
	}
	s.cfg = cfg
	result, err := invokeBlockV286(t, s, &walletSolidityGRPCServiceDesc, "GetBlockByNum", 0, nil)
	assertFailure86(t, result, err, codes.Unavailable, "independent solid state is not available")
	countReads91(t, b)
	result, err = invokeWalletCount91(t, s, d, 0, nil)
	wantWalletCount91(t, result, err, 3)
	countReads91(t, b, "height:0")
}

func TestNileWalletBlockTxCountInterceptor91(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	b := &blockV2Backend86{block: zero}
	s.SetBackend(b)
	d := s.walletGRPCDescriptor()
	intercepted := false
	denied := status.Error(codes.PermissionDenied, "interceptor refused")
	i := func(_ context.Context, _ any, info *grpc.UnaryServerInfo, _ grpc.UnaryHandler) (any, error) {
		intercepted = true
		if info.FullMethod != "/protocol.Wallet/"+walletTxCount91 {
			t.Fatalf("interceptor full method=%q", info.FullMethod)
		}
		return nil, denied
	}
	result, err := invokeWalletCount91(t, s, d, 0, i)
	assertFailure86(t, result, err, codes.PermissionDenied, "interceptor refused")
	if !intercepted || err != denied {
		t.Fatal("interceptor did not control rejection")
	}
	countReads91(t, b)

	intercepted = false
	decodeErr := status.Error(codes.InvalidArgument, "bad gRPC request")
	result, err = grpcDesc46(t, *d, walletTxCount91).Handler(&walletGRPCServer{api: s}, t.Context(), func(dst any) error {
		if _, ok := dst.(*apiProto.NumberMessage); !ok {
			t.Fatalf("unexpected decoder destination %T", dst)
		}
		return decodeErr
	}, i)
	assertFailure86(t, result, err, codes.InvalidArgument, "bad gRPC request")
	if intercepted || err != decodeErr {
		t.Fatal("decode failure did not precede interceptor")
	}
	countReads91(t, b)
}
