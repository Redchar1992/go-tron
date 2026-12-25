package api

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestNileSolidV2Registration95(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	// Exercise exactly the descriptor selected by listenGRPC.
	d := s.walletSolidityGRPCDescriptor()
	service := apiProto.File_api_api_proto.Services().ByName("WalletSolidity")
	now, num := service.Methods().ByName("GetNowBlock2"), service.Methods().ByName("GetBlockByNum2")
	if now == nil || num == nil || now.Input().FullName() != "protocol.EmptyMessage" ||
		num.Input().FullName() != "protocol.NumberMessage" || now.Output().FullName() != "protocol.BlockExtention" ||
		num.Output().FullName() != "protocol.BlockExtention" || now.IsStreamingClient() || now.IsStreamingServer() ||
		num.IsStreamingClient() || num.IsStreamingServer() {
		t.Fatal("pinned WalletSolidity protobuf descriptor has wrong v2 signatures")
	}
	old := []string{"GetNowBlock", "GetBlockByNum", "GetBlockById", "GetTransactionById", "GetTransactionInfoById", "GetAccount"}
	if names := methodNames86(&walletSolidityGRPCServiceDesc); !slices.Equal(names, old) {
		t.Fatalf("original Solidity inventory changed: %v", names)
	}
	ordinary := methodNames86(s.walletGRPCDescriptor())
	t.Logf("ordinary=%v registered ordinary v2=%t selected Solidity=%v", ordinary,
		slices.Contains(ordinary, "GetNowBlock2") && slices.Contains(ordinary, "GetBlockByNum2"), methodNames86(d))
	for _, name := range []string{"GetNowBlock2", "GetBlockByNum2"} {
		t.Logf("proto protocol.WalletSolidity/%s -> BlockExtention registered=%t", name, slices.Contains(methodNames86(d), name))
	}
	want := append(slices.Clone(old), "GetNowBlock2", "GetBlockByNum2")
	if d.ServiceName != "protocol.WalletSolidity" || !slices.Equal(methodNames86(d), want) ||
		&d.Methods[0] == &walletSolidityGRPCServiceDesc.Methods[0] {
		t.Fatal("production-selected Solidity descriptor must append the two v2 methods to its own copy")
	}
}

type solidProof95 struct {
	genesis, solidID, targetID [block.HashLen]byte
	solid                      *core.BlockHeaderRaw
	target                     *core.Block
}

type solidBackend95 struct {
	*blockV2Backend86
	proof  solidProof95
	reads  []int64
	onRead func(context.Context)
	err    error
}

func (b *solidBackend95) ReadVerifiedNileSolidBlock(ctx context.Context, height int64) ([block.HashLen]byte,
	*core.BlockHeaderRaw, [block.HashLen]byte, *core.Block, [block.HashLen]byte, error) {
	b.reads = append(b.reads, height)
	if b.onRead != nil {
		b.onRead(ctx)
	}
	p := b.proof
	return p.genesis, p.solid, p.solidID, p.target, p.targetID, b.err
}

func (b *solidBackend95) TransactionInfoByID([]byte) (*core.TransactionInfo, error) {
	b.note("unexpected receipt lookup")
	return nil, nil
}

func id95(t *testing.T, raw *core.BlockHeaderRaw) [block.HashLen]byte {
	t.Helper()
	return [block.HashLen]byte(nile45Bytes(t, blockID53(t, raw)[2:]))
}

func proof95(t *testing.T, solid, target *core.Block) solidProof95 {
	t.Helper()
	h := solid.GetBlockHeader().GetRawData()
	return solidProof95{
		[block.HashLen]byte(nile45Bytes(t, config.NileGenesisID)), id95(t, h),
		id95(t, target.GetBlockHeader().GetRawData()), h, target,
	}
}

func invokeSolid95(t *testing.T, s *Server, d *grpc.ServiceDesc, ctx context.Context, method string, n int64, interceptor grpc.UnaryServerInterceptor) (any, error) {
	t.Helper()
	var in proto.Message = &apiProto.EmptyMessage{}
	if method == num86 {
		in = &apiProto.NumberMessage{Num: n}
	}
	wire := marshal53(t, in)
	res, err := grpcDesc46(t, *d, method).Handler(&walletGRPCServer{api: s}, ctx, func(dst any) error {
		message, ok := dst.(proto.Message)
		if !ok || message.ProtoReflect().Descriptor() != in.ProtoReflect().Descriptor() {
			t.Fatalf("wrong request destination for %s: %T", method, dst)
		}
		return proto.Unmarshal(wire, message)
	}, interceptor)
	t.Logf("method=/%s/%s request-wire=%x code=%s response=%T nonnil=%t",
		d.ServiceName, method, wire, status.Code(err), res, res != nil)
	return res, err
}

func solidReads95(t *testing.T, b *solidBackend95, want ...int64) {
	t.Helper()
	t.Logf("independent solid selectors=%v ordinary reads=%v", b.reads, b.blockV2Backend86.reads)
	if !slices.Equal(b.reads, want) || len(b.blockV2Backend86.reads) != 0 {
		t.Fatalf("expected independent reads %v and no ordinary reads", want)
	}
	b.reads = nil
}

func wantSolid95(t *testing.T, result any, err error, original *core.Block) *apiProto.BlockExtention {
	t.Helper()
	out, ok := result.(*apiProto.BlockExtention)
	if err != nil || !ok || out == nil {
		t.Fatalf("wanted a complete BlockExtention, got %T %v", result, err)
	}
	h := original.GetBlockHeader().GetRawData()
	id := id95(t, h)
	wire := marshal53(t, out)
	var decoded apiProto.BlockExtention
	if err := proto.Unmarshal(wire, &decoded); err != nil || !proto.Equal(&decoded, out) ||
		!bytes.Equal(decoded.GetBlockid(), id[:]) || !proto.Equal(decoded.GetBlockHeader(), original.GetBlockHeader()) ||
		len(decoded.Transactions) != len(original.Transactions) {
		t.Fatalf("wrong solid block ID, header, body or wire: %v", err)
	}
	rows := make([]*core.Transaction, 0, len(decoded.Transactions))
	for i, tx := range original.GetTransactions() {
		expected := &apiProto.TransactionExtention{Transaction: tx, Txid: target53(t, tx),
			Result: &apiProto.Return{Result: true, Code: apiProto.Return_SUCCESS}}
		if !proto.Equal(decoded.Transactions[i], expected) {
			t.Fatalf("solid row[%d] does not match original transaction", i)
		}
		rows = append(rows, decoded.Transactions[i].GetTransaction())
	}
	if !bytes.Equal(root53(t, rows), h.GetTxTrieRoot()) {
		t.Fatal("solid transaction root does not agree with independent proof")
	}
	t.Logf("solid target=%d id=%x ms=%d rows=%d wire-bytes=%d", h.GetNumber(), id, h.GetTimestamp(), len(rows), len(wire))
	return out
}

func TestNileSolidV2DetachedEvidence95(t *testing.T) {
	cfg, zero := nile44(t)
	one := firstHistoricalHead63(t)
	archiveAnchors88(t, zero, one)
	s := New(cfg, slog.Default())
	b := &solidBackend95{blockV2Backend86: &blockV2Backend86{block: rpc44Head(999)}}
	s.SetBackend(b)
	d := s.walletSolidityGRPCDescriptor()
	for _, c := range []struct {
		name, method  string
		solid, target *core.Block
		n, requested  int64
	}{
		{"latest-one", now86, one, one, 0, -1},
		{"exact-one", num86, one, one, 1, 1},
		{"exact-direct-parent", num86, one, zero, 0, 0},
		{"latest-zero", now86, zero, zero, 0, -1},
	} {
		t.Run(c.name, func(t *testing.T) {
			local := proto.CloneOf(c.target)
			b.proof = proof95(t, c.solid, local)
			for _, throughInterceptor := range []bool{false, true} {
				var interceptor grpc.UnaryServerInterceptor
				var path string
				if throughInterceptor {
					interceptor = func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
						path = info.FullMethod
						if c.method == num86 && req.(*apiProto.NumberMessage).GetNum() != c.n {
							t.Fatal("interceptor saw incorrect target height")
						}
						return next(ctx, req)
					}
				}
				result, err := invokeSolid95(t, s, d, t.Context(), c.method, c.n, interceptor)
				wantSolid95(t, result, err, c.target)
				if throughInterceptor && path != "/protocol.WalletSolidity/"+c.method {
					t.Fatalf("wrong interceptor path: %q", path)
				}
				solidReads95(t, b, c.requested)
			}
			res, err := invokeSolid95(t, s, d, t.Context(), c.method, c.n, nil)
			reply := wantSolid95(t, res, err, c.target)
			solidReads95(t, b, c.requested)
			local.BlockHeader.RawData.Timestamp++
			if len(local.Transactions) > 0 {
				local.Transactions[0].RawData.Timestamp++
			}
			wantSolid95(t, reply, nil, c.target)
			after := proto.CloneOf(local)
			reply.BlockHeader.RawData.Timestamp++
			if len(reply.Transactions) > 0 {
				reply.Transactions[0].Transaction.RawData.Timestamp++
			}
			if !proto.Equal(local, after) {
				t.Fatal("reply and supplied block alias")
			}
		})
	}
}

func TestNileSolidV2MissingCapability95(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	d := s.walletSolidityGRPCDescriptor()
	headOnly := &headOnly46{head: zero}
	s.SetBackend(headOnly)
	for _, method := range []string{now86, num86} {
		result, err := invokeSolid95(t, s, d, t.Context(), method, 0, nil)
		assertFailure86(t, result, err, codes.Unavailable, "independent solid state is not available")
	}
	result, err := invokeSolid95(t, s, d, t.Context(), num86, -1, nil)
	assertFailure86(t, result, err, codes.InvalidArgument, "num must be a non-negative decimal height")
	if headOnly.headReads != 0 || headOnly.acctReads != 0 {
		t.Fatal("head-only backend was queried by a solid v2 method")
	}
	s.SetBackend(nil)
	result, err = invokeSolid95(t, s, d, t.Context(), now86, 0, nil)
	assertFailure86(t, result, err, codes.Unavailable, "independent solid state is not available")

	b := &solidBackend95{blockV2Backend86: &blockV2Backend86{block: rpc44Head(999)}, proof: proof95(t, zero, zero)}
	s.SetBackend(b)
	result, err = invokeSolid95(t, s, d, t.Context(), num86, -1, nil)
	assertFailure86(t, result, err, codes.InvalidArgument, "num must be a non-negative decimal height")
	solidReads95(t, b)
	wrong := *cfg
	wrong.ChainID = "0x2b6653dc"
	for _, c := range []*config.Config{nil, {}, &wrong, {Network: "unknown"}} {
		s.cfg = c
		if s.walletSolidityGRPCDescriptor() != &walletSolidityGRPCServiceDesc {
			t.Fatal("invalid or unbound configuration received new Solidity methods")
		}
		for _, method := range []string{now86, num86} {
			result, err = invokeSolid95(t, s, d, t.Context(), method, 0, nil)
			assertFailure86(t, result, err, codes.Unavailable, "invalid chain identity configuration")
			solidReads95(t, b)
		}
	}
	s.cfg = cfg
	// V1 remains unavailable even if the separate optional v2 proof source exists.
	result, err = invokeBlockV286(t, s, d, "GetBlockByNum", 0, nil)
	assertFailure86(t, result, err, codes.Unavailable, "independent solid state is not available")
	solidReads95(t, b)
	result, err = invokeSolid95(t, s, d, t.Context(), num86, 0, nil)
	wantSolid95(t, result, err, zero)
	solidReads95(t, b, 0)
}

func TestNileSolidV2Conflicts95(t *testing.T) {
	cfg, zero := nile44(t)
	one := firstHistoricalHead63(t)
	otherOne := proto.CloneOf(one)
	otherOne.BlockHeader.RawData.Timestamp++
	if id95(t, otherOne.BlockHeader.RawData) == id95(t, one.BlockHeader.RawData) {
		t.Fatal("fork fixture needs a distinct full ID at height one")
	}
	parent := id95(t, one.BlockHeader.RawData)
	wrongParent := parent
	wrongParent[31] ^= 1
	two := &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
		Number: 2, Timestamp: one.BlockHeader.RawData.Timestamp + 1, ParentHash: wrongParent[:], TxTrieRoot: root53(t, nil),
	}}}
	sameTimeTwo := proto.CloneOf(two)
	sameTimeTwo.BlockHeader.RawData.ParentHash = parent[:]
	sameTimeTwo.BlockHeader.RawData.Timestamp = one.BlockHeader.RawData.Timestamp
	withRows := proto.CloneOf(one)
	withRows.Transactions = []*core.Transaction{newTx53(951), newTx53(952)}
	withRows.BlockHeader.RawData.TxTrieRoot = root53(t, withRows.Transactions)
	withRows.Transactions[0], withRows.Transactions[1] = withRows.Transactions[1], withRows.Transactions[0]

	mismatchGenesis := proof95(t, one, zero)
	mismatchGenesis.genesis[11] ^= 1
	mismatchSolidHeight := proof95(t, one, zero)
	mismatchSolidHeight.solidID[7] ^= 1
	mismatchTargetID := proof95(t, one, zero)
	mismatchTargetID.targetID[31] ^= 1
	noView := solidProof95{}
	noBody := proof95(t, one, &core.Block{BlockHeader: zero.BlockHeader})
	noBlock := proof95(t, one, zero)
	noBlock.target = nil
	s := New(cfg, slog.Default())
	b := &solidBackend95{blockV2Backend86: &blockV2Backend86{block: rpc44Head(999)}}
	s.SetBackend(b)
	d := s.walletSolidityGRPCDescriptor()
	for _, c := range []struct {
		name, method, message string
		height                int64
		p                     solidProof95
		err                   error
		code                  codes.Code
	}{
		{"no-view", now86, "independent solid state is not available", 0, noView, nil, codes.Unavailable},
		{"no-target", num86, "independent solid state is not available", 0, noBlock, nil, codes.Unavailable},
		{"missing-body", num86, "complete local block body is not available", 0, noBody, nil, codes.Unavailable},
		{"wrong-genesis", num86, "invalid independent Nile solid snapshot", 0, mismatchGenesis, nil, codes.DataLoss},
		{"solid-id-height", num86, "invalid independent Nile solid snapshot", 0, mismatchSolidHeight, nil, codes.DataLoss},
		{"target-id-mismatch", num86, "invalid independent Nile solid snapshot", 0, mismatchTargetID, nil, codes.DataLoss},
		{"wrong-target-height", num86, "invalid independent Nile solid snapshot", 0, proof95(t, one, one), nil, codes.DataLoss},
		{"latest-not-anchor", now86, "invalid independent Nile solid snapshot", 0, proof95(t, one, zero), nil, codes.DataLoss},
		{"above-solid", num86, "requested height exceeds the verified solid point", 2, proof95(t, one, zero), nil, codes.OutOfRange},
		{"same-height-other-id", now86, "invalid independent Nile solid snapshot", 0, proof95(t, one, otherOne), nil, codes.DataLoss},
		{"bad-one-anchor", now86, "invalid independent Nile solid snapshot", 0, proof95(t, wrongParent88(one), wrongParent88(one)), nil, codes.DataLoss},
		{"bad-direct-parent", num86, "invalid independent Nile solid snapshot", 1, proof95(t, two, one), nil, codes.DataLoss},
		{"bad-direct-parent-time", num86, "invalid independent Nile solid snapshot", 1, proof95(t, sameTimeTwo, one), nil, codes.DataLoss},
		{"reordered-target", now86, "invalid or mismatched local block transaction root", 0, proof95(t, withRows, withRows), nil, codes.DataLoss},
		{"provider-error", num86, "could not read independent solid state", 0, proof95(t, one, zero), fmt.Errorf("synthetic private read diagnostic"), codes.Unavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			b.proof, b.err = c.p, c.err
			interceptor := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				res, err := next(ctx, req)
				if info.FullMethod != "/protocol.WalletSolidity/"+c.method || res != nil || err == nil {
					t.Fatalf("wrong method or partial reply inside interceptor: %s %T %v", info.FullMethod, res, err)
				}
				return res, err
			}
			result, err := invokeSolid95(t, s, d, t.Context(), c.method, c.height, interceptor)
			assertFailure86(t, result, err, c.code, c.message)
			requested := c.height
			if c.method == now86 {
				requested = -1
			}
			solidReads95(t, b, requested)
			b.proof, b.err = proof95(t, one, zero), nil
			result, err = invokeSolid95(t, s, d, t.Context(), num86, 0, nil)
			wantSolid95(t, result, err, zero)
			solidReads95(t, b, 0)
		})
	}
}

func TestNileSolidV2CancellationAndInterception95(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	b := &solidBackend95{blockV2Backend86: &blockV2Backend86{block: rpc44Head(999)}, proof: proof95(t, zero, zero)}
	s.SetBackend(b)
	d := s.walletSolidityGRPCDescriptor()

	for _, method := range []string{now86, num86} {
		t.Run(method, func(t *testing.T) {
			selected := int64(0)
			if method == now86 {
				selected = -1
			}
			intercepted := false
			denied := status.Error(codes.PermissionDenied, "interceptor refused")
			i := func(_ context.Context, _ any, info *grpc.UnaryServerInfo, _ grpc.UnaryHandler) (any, error) {
				intercepted = true
				if info.FullMethod != "/protocol.WalletSolidity/"+method {
					t.Fatalf("interceptor saw %q", info.FullMethod)
				}
				return (*apiProto.BlockExtention)(nil), denied
			}
			reply, err := invokeSolid95(t, s, d, t.Context(), method, 0, i)
			assertFailure86(t, reply, err, codes.PermissionDenied, "interceptor refused")
			if !intercepted {
				t.Fatal("interceptor was not run")
			}
			solidReads95(t, b)
			intercepted = false
			decodeErr := status.Error(codes.InvalidArgument, "cannot decode request")
			reply, err = grpcDesc46(t, *d, method).Handler(&walletGRPCServer{api: s}, t.Context(), func(any) error { return decodeErr }, i)
			if intercepted || err != decodeErr {
				t.Fatal("decoder error was not preserved ahead of interceptor")
			}
			assertFailure86(t, reply, err, codes.InvalidArgument, "cannot decode request")
			solidReads95(t, b)

			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			reply, err = invokeSolid95(t, s, d, ctx, method, 0, nil)
			assertFailure86(t, reply, err, codes.Canceled, "context canceled")
			solidReads95(t, b)
			ctx, cancel = context.WithCancel(t.Context())
			defer cancel()
			b.onRead = func(seen context.Context) {
				if seen != ctx {
					t.Fatal("provider did not receive request context")
				}
				cancel()
			}
			reply, err = invokeSolid95(t, s, d, ctx, method, 0, nil)
			assertFailure86(t, reply, err, codes.Canceled, "context canceled")
			solidReads95(t, b, selected)

			other := &headOnly46{head: rpc44Head(123)}
			b.onRead = func(context.Context) { s.SetBackend(other); s.SetBackend(b) }
			reply, err = invokeSolid95(t, s, d, t.Context(), method, 0, nil)
			assertFailure86(t, reply, err, codes.Unavailable, "node state source changed; retry")
			solidReads95(t, b, selected)
			if other.headReads != 0 || other.acctReads != 0 {
				t.Fatal("request escaped to the replacement source")
			}
			b.onRead = nil
			reply, err = invokeSolid95(t, s, d, t.Context(), method, 0, nil)
			wantSolid95(t, reply, err, zero)
			solidReads95(t, b, selected)
		})
	}
}
