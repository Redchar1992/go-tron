package api

import (
	"bytes"
	"context"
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

func methodNames86(d *grpc.ServiceDesc) []string {
	names := make([]string, 0, len(d.Methods))
	for _, m := range d.Methods {
		names = append(names, m.MethodName)
	}
	return names
}

func TestWalletBlockV2LegacyDescriptors86(t *testing.T) {
	// This is also the before-change probe: these were the two descriptors
	// passed to RegisterService for all configurations.
	reads := []string{"GetNowBlock", "GetBlockByNum", "GetBlockById", "GetTransactionById",
		"GetTransactionInfoById", "GetAccount"}
	if names := methodNames86(&walletGRPCServiceDesc); !slices.Equal(names, append(slices.Clone(reads), "BroadcastTransaction", "GetNodeInfo")) {
		t.Fatalf("legacy Wallet methods changed: %v", names)
	}
	if names := methodNames86(&walletSolidityGRPCServiceDesc); !slices.Equal(names, reads) {
		t.Fatalf("WalletSolidity methods changed: %v", names)
	}
	for _, d := range []*grpc.ServiceDesc{&walletGRPCServiceDesc, &walletSolidityGRPCServiceDesc} {
		service := apiProto.File_api_api_proto.Services().ByName(protoreflect.Name(d.ServiceName[len("protocol."):]))
		for name, input := range map[string]string{"GetNowBlock2": "protocol.EmptyMessage", "GetBlockByNum2": "protocol.NumberMessage"} {
			method := service.Methods().ByName(protoreflect.Name(name))
			count := 0
			for _, handler := range d.Methods {
				if handler.MethodName == name {
					count++
				}
			}
			if method == nil || string(method.Input().FullName()) != input ||
				method.Output().FullName() != "protocol.BlockExtention" || count != 0 {
				t.Fatalf("proto or old registration mismatch: %s/%s handlers=%d", d.ServiceName, name, count)
			}
			t.Logf("%s/%s proto=%s->%s registered=%d", d.ServiceName, name, method.Input().FullName(), method.Output().FullName(), count)
		}
	}
}

const (
	now86 = "GetNowBlock2"
	num86 = "GetBlockByNum2"
)

type blockV2Backend86 struct {
	block  *core.Block
	err    error
	onRead func()
	reads  []string
}

func (b *blockV2Backend86) HeadBlock() *core.Block {
	b.note("head")
	return b.block
}
func (b *blockV2Backend86) BlockByNumber(n int64) (*core.Block, error) {
	b.note(fmt.Sprintf("height:%d", n))
	return b.block, b.err
}
func (b *blockV2Backend86) BlockByID([]byte) (*core.Block, error) {
	b.note("unexpected block ID lookup")
	return nil, errors.New("unexpected block ID lookup")
}
func (b *blockV2Backend86) Account([]byte) (*core.Account, error) {
	b.note("unexpected account lookup")
	return nil, errors.New("unexpected account lookup")
}
func (b *blockV2Backend86) TransactionByID([]byte) (*core.Transaction, *core.Block, error) {
	b.note("unexpected transaction lookup")
	return nil, nil, errors.New("unexpected transaction lookup")
}
func (b *blockV2Backend86) note(point string) {
	b.reads = append(b.reads, point)
	if b.onRead != nil {
		b.onRead()
	}
}

func invokeBlockV286(t *testing.T, s *Server, d *grpc.ServiceDesc, method string, height int64, interceptor grpc.UnaryServerInterceptor) (any, error) {
	t.Helper()
	var in proto.Message = &apiProto.EmptyMessage{}
	if method == num86 || method == "GetBlockByNum" {
		in = &apiProto.NumberMessage{Num: height}
	}
	wire := marshal53(t, in)
	return grpcDesc46(t, *d, method).Handler(&walletGRPCServer{api: s}, t.Context(), func(dst any) error {
		msg, ok := dst.(proto.Message)
		if !ok || msg.ProtoReflect().Descriptor() != in.ProtoReflect().Descriptor() {
			t.Fatalf("method=%s wrong decode destination: %T", method, dst)
		}
		return proto.Unmarshal(wire, msg)
	}, interceptor)
}

func reads86(t *testing.T, b *blockV2Backend86, want ...string) {
	t.Helper()
	if !slices.Equal(b.reads, want) {
		t.Fatalf("backend reads=%v want=%v", b.reads, want)
	}
	b.reads = nil
}

func readPoint86(method string, height int64) string {
	if method == now86 {
		return "head"
	}
	return fmt.Sprintf("height:%d", height)
}

func syntheticBlock86(t *testing.T) *core.Block {
	t.Helper()
	ok, revert := newTx53(101), newTx53(205)
	ok.RawData.Data, revert.RawData.Data = []byte("original-success"), []byte("original-revert")
	ok.Ret = []*core.Transaction_Result{{ContractRet: core.Transaction_Result_SUCCESS}}
	revert.Ret = []*core.Transaction_Result{{Fee: 7, Ret: core.Transaction_Result_FAILED, ContractRet: core.Transaction_Result_REVERT}}
	revert.ProtoReflect().SetUnknown([]byte{0xa0, 0x06, 0x01})
	return newTxBlock53(t, []*core.Transaction{ok, revert})
}

func TestWalletBlockV2Registration86(t *testing.T) {
	cfg, block := nile44(t)
	s := New(cfg, slog.Default())
	selected := s.walletGRPCDescriptor()
	legacy := methodNames86(&walletGRPCServiceDesc)
	expected := append(slices.Clone(legacy), now86, num86, "GetTransactionCountByBlockNum")
	if selected.ServiceName != walletGRPCName || selected.HandlerType != walletGRPCServiceDesc.HandlerType ||
		!slices.Equal(methodNames86(selected), expected) || &selected.Methods[0] == &walletGRPCServiceDesc.Methods[0] {
		t.Fatalf("production descriptor does not independently append the two ordinary v2 methods and the count method: %v", methodNames86(selected))
	}
	t.Logf("valid Nile ordinary=%v legacy=%v Solidity=%v", methodNames86(selected), legacy, methodNames86(&walletSolidityGRPCServiceDesc))
	b := &blockV2Backend86{block: block}
	s.SetBackend(b)
	bad := *cfg
	bad.ChainID = "0x2b6653dc"
	for _, c := range []*config.Config{nil, {}, &bad, {Network: "unknown"}} {
		s.cfg = c
		if d := s.walletGRPCDescriptor(); d != &walletGRPCServiceDesc || !slices.Equal(methodNames86(d), legacy) {
			t.Fatalf("non-Nile or invalid profile was offered the v2 methods: %v", methodNames86(d))
		}
		// Simulate a profile becoming unavailable after registration.
		for _, name := range []string{now86, num86} {
			result, err := invokeBlockV286(t, s, selected, name, 0, nil)
			if result != nil || status.Code(err) != codes.Unavailable {
				t.Fatalf("%s used an invalid or unbound profile: %T %v", name, result, err)
			}
		}
		reads86(t, b)
	}
	s.cfg = cfg
	result, err := invokeBlockV286(t, s, &walletSolidityGRPCServiceDesc, "GetNowBlock", 0, nil)
	if result != nil || status.Code(err) != codes.Unavailable {
		t.Fatalf("Solidity must still refuse a Nile latest read: %T %v", result, err)
	}
	reads86(t, b)
	for _, name := range []string{now86, num86} {
		result, err = invokeBlockV286(t, s, selected, name, 0, nil)
		if _, ok := result.(*apiProto.BlockExtention); !ok || err != nil {
			t.Fatalf("%s did not recover with the explicit Nile profile: %T %v", name, result, err)
		}
		reads86(t, b, readPoint86(name, 0))
	}
}

func TestWalletBlockV2Reads86(t *testing.T) {
	cfg, zero := nile44(t)
	one := firstHistoricalHead63(t)
	synthetic := syntheticBlock86(t)
	s := New(cfg, slog.Default())
	d := s.walletGRPCDescriptor()
	for _, c := range []struct {
		name string
		b    *core.Block
		id   string
		ms   int64
		rows int
	}{
		{"genesis", zero, "0x" + config.NileGenesisID, 0, 3},
		{"archived-empty", one, "0x0000000000000001f1b9db4e1f7a39e5bcb4636382f3b24ee38a718e2bd4ddb0", 1572510117000, 0},
		{"synthetic", synthetic, blockID53(t, synthetic.GetBlockHeader().GetRawData()), 273875, 2},
	} {
		for _, method := range []string{now86, num86} {
			t.Run(c.name+"/"+method, func(t *testing.T) {
				source := proto.CloneOf(c.b)
				h := c.b.GetBlockHeader().GetRawData()
				if h.GetTimestamp() != c.ms || blockID53(t, h) != c.id || len(c.b.Transactions) != c.rows ||
					!bytes.Equal(h.GetTxTrieRoot(), root53(t, c.b.Transactions)) {
					t.Fatal("fixture does not agree with the independent commitments")
				}
				b := &blockV2Backend86{block: source}
				s.SetBackend(b)
				var path string
				got, err := invokeBlockV286(t, s, d, method, h.GetNumber(), func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
					path = info.FullMethod
					return next(ctx, req)
				})
				result, ok := got.(*apiProto.BlockExtention)
				if err != nil || !ok || result == nil || path != "/protocol.Wallet/"+method {
					t.Fatalf("method=%s path=%s type=%T err=%v", method, path, got, err)
				}
				reads86(t, b, readPoint86(method, h.GetNumber()))
				var decoded apiProto.BlockExtention
				if wireErr := proto.Unmarshal(marshal53(t, result), &decoded); wireErr != nil || !proto.Equal(&decoded, result) {
					t.Fatalf("protobuf roundtrip failed: %v", wireErr)
				}
				if fmt.Sprintf("0x%x", decoded.GetBlockid()) != c.id || !proto.Equal(decoded.GetBlockHeader(), c.b.GetBlockHeader()) ||
					len(decoded.GetTransactions()) != c.rows {
					t.Fatalf("wrong block extension ID=%x height=%d txs=%d", decoded.GetBlockid(),
						decoded.GetBlockHeader().GetRawData().GetNumber(), len(decoded.GetTransactions()))
				}
				t.Logf("%s one read=%s height=%d blockID=%s root=%x timeMS=%d rows=%d", path,
					readPoint86(method, h.GetNumber()), h.GetNumber(), c.id, h.GetTxTrieRoot(), c.ms, c.rows)
				rows := make([]*core.Transaction, 0, c.rows)
				for i, tx := range c.b.GetTransactions() {
					row := decoded.Transactions[i]
					want := &apiProto.TransactionExtention{Transaction: tx, Txid: target53(t, tx),
						Result: &apiProto.Return{Result: true, Code: apiProto.Return_SUCCESS}}
					if !proto.Equal(row, want) {
						t.Fatalf("row[%d] wrong ID, payload, wrapper status or fabricated metadata: %v", i, row)
					}
					rows = append(rows, row.GetTransaction())
					t.Logf("row[%d] txid=%x wrapped=%t originalRet=%v", i, row.GetTxid(), row.GetResult().GetResult(), row.GetTransaction().GetRet())
				}
				if !bytes.Equal(root53(t, rows), h.GetTxTrieRoot()) {
					t.Fatal("v2 transaction body changed the commitment")
				}
				if c.name == "synthetic" {
					// The backend deliberately returns a live pointer, not a clone.
					source.BlockHeader.RawData.Timestamp++
					source.BlockHeader.RawData.TxTrieRoot[0] ^= 1
					source.Transactions[1].RawData.Data[0] ^= 1
					source.Transactions[1].Ret[0].Fee++
					if !proto.Equal(&decoded, result) {
						t.Fatal("later backend mutation leaked into the reply")
					}
					b.block = proto.CloneOf(c.b)
					output, err := invokeBlockV286(t, s, d, method, h.GetNumber(), nil)
					second, ok := output.(*apiProto.BlockExtention)
					if err != nil || !ok || !proto.Equal(&decoded, second) {
						t.Fatalf("restored snapshot did not match: %v", err)
					}
					reads86(t, b, readPoint86(method, h.GetNumber()))
					second.BlockHeader.RawData.TxTrieRoot[0] ^= 1
					second.Transactions[1].Transaction.RawData.Data[0] ^= 1
					second.Transactions[1].Transaction.Ret[0].Fee++
					if !proto.Equal(c.b, b.block) {
						t.Fatal("editing a reply changed the backend snapshot")
					}
				}
			})
		}
	}
}

func assertFailure86(t *testing.T, result any, err error, want codes.Code, message string) {
	t.Helper()
	t.Logf("code=%s hasResult=%t message=%q", status.Code(err), result != nil, status.Convert(err).Message())
	if result != nil || status.Code(err) != want || (message != "" && status.Convert(err).Message() != message) {
		t.Fatalf("expected error %s/%q and no result, got %T %v", want, message, result, err)
	}
}

func TestWalletBlockV2RejectsInvalidData86(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	d := s.walletGRPCDescriptor()
	valid := syntheticBlock86(t)
	history := nile45Sample(t)
	if h := history.GetBlockHeader().GetRawData(); blockID53(t, h) != nile45Hash ||
		bytes.Equal(h.GetTxTrieRoot(), root53(t, nil)) {
		t.Fatal("archive fixture must be header-only with a nonempty transaction commitment")
	}
	mutate := func(change func(*core.Block)) *core.Block {
		b := proto.CloneOf(valid)
		change(b)
		return b
	}
	emptyNoRoot := mutate(func(b *core.Block) {
		b.Transactions = nil
		b.BlockHeader.RawData.TxTrieRoot = nil
	})
	badRoot := mutate(func(b *core.Block) { b.BlockHeader.RawData.TxTrieRoot[31] ^= 1 })
	reordered := mutate(func(b *core.Block) {
		b.Transactions[0], b.Transactions[1] = b.Transactions[1], b.Transactions[0]
	})
	duplicate := mutate(func(b *core.Block) {
		b.Transactions[1].RawData = proto.CloneOf(b.Transactions[0].RawData)
		b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
	})
	badEncoding := mutate(func(b *core.Block) {
		b.Transactions[1].Ret[0].ProtoReflect().SetUnknown([]byte{0x80})
		b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
	})
	badHeader := mutate(func(b *core.Block) { b.BlockHeader.RawData.Version = -1 })
	for _, method := range []string{now86, num86} {
		for _, tc := range []struct {
			name, message string
			block         *core.Block
			code          codes.Code
		}{
			{"header-only", "complete local block body is not available", history, codes.Unavailable},
			{"no-empty-commitment", "complete local block body is not available", emptyNoRoot, codes.Unavailable},
			{"bad-root", "invalid or mismatched local block transaction root", badRoot, codes.DataLoss},
			{"reordered", "invalid or mismatched local block transaction root", reordered, codes.DataLoss},
			{"duplicate-correct-root", "duplicate local block transaction ID", duplicate, codes.DataLoss},
			{"bad-nested-wire", "invalid local transaction data", badEncoding, codes.DataLoss},
			{"bad-header", "invalid local block header", badHeader, codes.DataLoss},
			{"missing-block", "", nil, codes.Unavailable},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				b := &blockV2Backend86{block: tc.block}
				s.SetBackend(b)
				height := tc.block.GetBlockHeader().GetRawData().GetNumber()
				result, err := invokeBlockV286(t, s, d, method, height, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
					response, err := next(ctx, req)
					if response != nil || info.FullMethod != "/protocol.Wallet/"+method {
						t.Fatalf("invalid result or path inside interceptor: %T %q", response, info.FullMethod)
					}
					return response, err
				})
				assertFailure86(t, result, err, tc.code, tc.message)
				reads86(t, b, readPoint86(method, height))
				if tc.name == "header-only" {
					old := "GetNowBlock"
					if method == num86 {
						old = "GetBlockByNum"
					}
					oldResult, err := invokeBlockV286(t, s, d, old, height, nil)
					block, ok := oldResult.(*core.Block)
					if !ok || err != nil || !proto.Equal(block, history) {
						t.Fatalf("v1 header-only contract changed: %T %v", oldResult, err)
					}
					t.Logf("v1 still returns original header %s; v2 returns no block", nile45Hash)
					reads86(t, b, readPoint86(method, height))
				}
			})
		}
	}
}

func TestWalletBlockV2SelectorsAndRecovery86(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	d := s.walletGRPCDescriptor()
	block := syntheticBlock86(t)
	b := &blockV2Backend86{block: block}
	s.SetBackend(b)
	result, err := invokeBlockV286(t, s, d, num86, -1, nil)
	assertFailure86(t, result, err, codes.InvalidArgument, "num must be a non-negative decimal height")
	reads86(t, b)
	result, err = invokeBlockV286(t, s, d, num86, 90, nil)
	assertFailure86(t, result, err, codes.DataLoss, "local block conflicts with requested height, ID, or Nile genesis")
	reads86(t, b, "height:90")
	b.err = errors.New("internal storage detail")
	result, err = invokeBlockV286(t, s, d, num86, 91, nil)
	assertFailure86(t, result, err, codes.Unavailable, "could not read selected local block")
	reads86(t, b, "height:91")
	b.err = nil

	for _, method := range []string{now86, num86} {
		t.Run(method, func(t *testing.T) {
			s.SetBackend(nil)
			result, err := invokeBlockV286(t, s, d, method, 91, nil)
			assertFailure86(t, result, err, codes.Unavailable, "")
			reads86(t, b)

			alternate := &blockV2Backend86{block: proto.CloneOf(block)}
			s.SetBackend(b)
			b.onRead = func() {
				s.SetBackend(alternate)
				s.SetBackend(b)
			}
			result, err = invokeBlockV286(t, s, d, method, 91, nil)
			assertFailure86(t, result, err, codes.Unavailable, "node state source changed; retry")
			reads86(t, b, readPoint86(method, 91))
			reads86(t, alternate)

			b.onRead = nil
			result, err = invokeBlockV286(t, s, d, method, 91, nil)
			ext, ok := result.(*apiProto.BlockExtention)
			if !ok || err != nil || len(ext.GetTransactions()) != 2 ||
				fmt.Sprintf("0x%x", ext.GetBlockid()) != blockID53(t, block.GetBlockHeader().GetRawData()) {
				t.Fatalf("same server recovery did not return the block: %T %v", result, err)
			}
			reads86(t, b, readPoint86(method, 91))
			t.Logf("restored %s one read: ID=%x", method, ext.GetBlockid())
		})
	}
}

func TestWalletBlockV2Interception86(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	b := &blockV2Backend86{block: zero}
	s.SetBackend(b)
	d := s.walletGRPCDescriptor()
	for _, method := range []string{now86, num86} {
		t.Run(method, func(t *testing.T) {
			var intercepted bool
			denied := status.Error(codes.PermissionDenied, "interceptor refused")
			i := func(_ context.Context, _ any, info *grpc.UnaryServerInfo, _ grpc.UnaryHandler) (any, error) {
				intercepted = true
				if info.FullMethod != "/protocol.Wallet/"+method {
					t.Fatalf("wrong full method: %q", info.FullMethod)
				}
				return nil, denied
			}
			result, err := invokeBlockV286(t, s, d, method, 0, i)
			assertFailure86(t, result, err, codes.PermissionDenied, "interceptor refused")
			if !intercepted {
				t.Fatal("refusal did not come from the interceptor")
			}
			reads86(t, b)
			intercepted = false
			decodeErr := status.Error(codes.InvalidArgument, "bad gRPC request")
			result, err = grpcDesc46(t, *d, method).Handler(&walletGRPCServer{api: s}, t.Context(), func(any) error {
				return decodeErr
			}, i)
			assertFailure86(t, result, err, codes.InvalidArgument, "bad gRPC request")
			if intercepted || err != decodeErr {
				t.Fatalf("method invoked interceptor or changed decode error: %v", err)
			}
			reads86(t, b)
		})
	}
}
