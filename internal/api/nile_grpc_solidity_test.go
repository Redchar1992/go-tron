package api

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type headOnly46 struct {
	head      *core.Block
	headReads int
	acctReads int
}

func (b *headOnly46) HeadBlock() *core.Block {
	b.headReads++
	return b.head
}
func (b *headOnly46) Account([]byte) (*core.Account, error) {
	b.acctReads++
	return nil, status.Error(codes.NotFound, "no account in the control")
}

func grpcDesc46(t *testing.T, d grpc.ServiceDesc, name string) grpc.MethodDesc {
	t.Helper()
	for _, method := range d.Methods {
		if method.MethodName == name {
			return method
		}
	}
	t.Fatalf("missing descriptor %s/%s", d.ServiceName, name)
	return grpc.MethodDesc{}
}

func TestNileWalletSolidityOriginal(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	b := &headOnly46{head: rpc44Head(888)}
	s.SetBackend(b)
	w := &walletGRPCServer{api: s}
	for _, d := range []grpc.ServiceDesc{walletGRPCServiceDesc, walletSolidityGRPCServiceDesc} {
		var path string
		res, err := grpcDesc46(t, d, "GetNowBlock").Handler(w, t.Context(), func(request any) error {
			if _, ok := request.(*apiProto.EmptyMessage); !ok {
				t.Fatalf("wrong decode destination: %T", request)
			}
			return nil
		}, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
			path = info.FullMethod
			return next(ctx, req)
		})
		n := int64(-1)
		if block, ok := res.(*core.Block); ok && block != nil {
			n = block.GetBlockHeader().GetRawData().GetNumber()
		}
		t.Logf("original service=%s method=GetNowBlock path=%s code=%s hasResult=%t height=%d totalHeadReads=%d",
			d.ServiceName, path, status.Code(err), res != nil, n, b.headReads)
		switch d.ServiceName {
		case "protocol.Wallet":
			if path != "/protocol.Wallet/GetNowBlock" || err != nil || n != 888 || b.headReads != 1 {
				t.Errorf("Wallet control failed")
			}
		case "protocol.WalletSolidity":
			if path != "/protocol.WalletSolidity/GetNowBlock" || status.Code(err) != codes.Unavailable || res != nil || b.headReads != 1 {
				t.Errorf("head must not be reported as solid, and the interceptor must identify WalletSolidity")
			}
		default:
			t.Errorf("unexpected service name %s", d.ServiceName)
		}
	}
}

type fullRead46 struct {
	reads                  []string
	head                   *core.Block
	tx                     *core.Transaction
	info                   *core.TransactionInfo
	account                *core.Account
	blockID, txID, address []byte
}

func fullBackend46(t *testing.T, height, balance int64) *fullRead46 {
	t.Helper()
	head := rpc44Head(height)
	tx := &core.Transaction{RawData: &core.TransactionRaw{Timestamp: height * 3000}}
	head.Transactions = []*core.Transaction{tx}
	root, err := block.CalcTxTrieRoot(head.Transactions)
	if err != nil {
		t.Fatal(err)
	}
	head.BlockHeader.RawData.TxTrieRoot = root
	id, err := block.ID(head)
	if err != nil {
		t.Fatal(err)
	}
	txID := actuator.TxID(tx)
	addr := append([]byte{0x41}, bytes.Repeat([]byte{0x18}, 20)...)
	return &fullRead46{
		head: head, blockID: id, txID: txID, address: addr,
		tx:      tx,
		info:    &core.TransactionInfo{Id: txID, BlockNumber: height, Receipt: &core.ResourceReceipt{EnergyFee: 10, Result: core.Transaction_Result_SUCCESS}},
		account: &core.Account{Address: addr, Balance: balance},
	}
}

func (b *fullRead46) HeadBlock() *core.Block {
	b.reads = append(b.reads, "GetNowBlock")
	return b.head
}
func (b *fullRead46) BlockByNumber(n int64) (*core.Block, error) {
	b.reads = append(b.reads, "GetBlockByNum")
	if n != b.head.GetBlockHeader().GetRawData().GetNumber() {
		return nil, status.Error(codes.NotFound, "control height mismatch")
	}
	return b.head, nil
}
func (b *fullRead46) BlockByID(id []byte) (*core.Block, error) {
	b.reads = append(b.reads, "GetBlockById")
	if !bytes.Equal(id, b.blockID) {
		return nil, status.Error(codes.NotFound, "control block ID mismatch")
	}
	return b.head, nil
}
func (b *fullRead46) TransactionByID(id []byte) (*core.Transaction, *core.Block, error) {
	b.reads = append(b.reads, "GetTransactionById")
	if !bytes.Equal(id, b.txID) {
		return nil, nil, status.Error(codes.NotFound, "control transaction ID mismatch")
	}
	return b.tx, b.head, nil
}
func (b *fullRead46) TransactionInfoByID(id []byte) (*core.TransactionInfo, error) {
	b.reads = append(b.reads, "GetTransactionInfoById")
	if !bytes.Equal(id, b.txID) {
		return nil, status.Error(codes.NotFound, "control receipt ID mismatch")
	}
	return b.info, nil
}
func (b *fullRead46) Account(addr []byte) (*core.Account, error) {
	b.reads = append(b.reads, "GetAccount")
	if !bytes.Equal(addr, b.address) {
		return nil, status.Error(codes.NotFound, "control address mismatch")
	}
	return b.account, nil
}

type read46 struct {
	name      string
	req, want proto.Message
}

func (b *fullRead46) cases() []read46 {
	return []read46{
		{"GetNowBlock", &apiProto.EmptyMessage{}, b.head},
		{"GetBlockByNum", &apiProto.NumberMessage{Num: b.head.GetBlockHeader().GetRawData().GetNumber()}, b.head},
		{"GetBlockById", &apiProto.BytesMessage{Value: b.blockID}, b.head},
		{"GetTransactionById", &apiProto.BytesMessage{Value: b.txID}, b.tx},
		{"GetTransactionInfoById", &apiProto.BytesMessage{Value: b.txID}, b.info},
		{"GetAccount", &core.Account{Address: b.address}, b.account},
	}
}

func run46(t *testing.T, state string, w *walletGRPCServer, service grpc.ServiceDesc, method read46, mode string, reads func() int, wantCode codes.Code) {
	t.Helper()
	decErr := status.Error(codes.InvalidArgument, "control decode rejection")
	policyErr := status.Error(codes.PermissionDenied, "control interceptor rejection")
	var decoderCalls, interceptorCalls int
	var path = "-"
	var interceptor grpc.UnaryServerInterceptor
	if mode != "direct" {
		interceptor = func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
			interceptorCalls++
			path = info.FullMethod
			if info.Server != w || path != "/"+service.ServiceName+"/"+method.name ||
				!proto.Equal(req.(proto.Message), method.req) {
				t.Fatalf("incorrect interceptor inputs: path=%s server=%T req=%T", path, info.Server, req)
			}
			if mode == "interceptor-deny" {
				return nil, policyErr
			}
			return next(ctx, req)
		}
	}
	before := reads()
	res, err := grpcDesc46(t, service, method.name).Handler(w, t.Context(), func(dst any) error {
		decoderCalls++
		d, ok := dst.(proto.Message)
		if !ok || d.ProtoReflect().Descriptor().FullName() != method.req.ProtoReflect().Descriptor().FullName() {
			t.Fatalf("unexpected decode type %T for %s", dst, method.name)
		}
		if mode == "decode-deny" {
			return decErr
		}
		proto.Merge(d, method.req)
		return nil
	}, interceptor)
	delta := reads() - before
	msg, ok := res.(proto.Message)
	hasResult := ok && msg.ProtoReflect().IsValid()
	t.Logf("matrix state=%s service=%s method=%s mode=%s path=%s code=%s hasResult=%t decoded=%d intercepted=%d backendReads=%d",
		state, service.ServiceName, method.name, mode, path, status.Code(err), hasResult, decoderCalls, interceptorCalls, delta)
	wantInterceptors := 1
	if mode == "direct" || mode == "decode-deny" {
		wantInterceptors = 0
	}
	if decoderCalls != 1 || interceptorCalls != wantInterceptors || status.Code(err) != wantCode {
		t.Fatalf("unexpected handler outcome: response=%T error=%v", res, err)
	}
	if wantCode == codes.OK {
		if !hasResult || !proto.Equal(msg, method.want) || delta != 1 {
			t.Fatalf("wrong successful result: response=%v reads=%d", res, delta)
		}
		return
	}
	if hasResult || delta != 0 {
		t.Fatalf("rejected operation accessed state or returned a payload: response=%T reads=%d", res, delta)
	}
	switch mode {
	case "decode-deny":
		if err != decErr || res != nil {
			t.Fatalf("decode error not propagated unchanged: %v", err)
		}
	case "interceptor-deny":
		if err != policyErr || res != nil {
			t.Fatalf("interceptor error not propagated unchanged: %v", err)
		}
	default:
		if service.ServiceName == "protocol.WalletSolidity" &&
			(res != nil || status.Convert(err).Message() != "independent solid state is not available") {
			t.Fatalf("not an explicit solid-state refusal: response=%T error=%v", res, err)
		}
	}
}

func TestNileWalletSoliditySixReads(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	full := fullBackend46(t, 888, 7)
	alternate := fullBackend46(t, 999, 18)
	head := &headOnly46{head: full.head}
	w := &walletGRPCServer{api: s}
	reads := func() int { return len(full.reads) + len(alternate.reads) + head.headReads + head.acctReads }
	for _, state := range []struct {
		name    string
		backend Backend
		inputs  *fullRead46
	}{
		{"no-backend", nil, full},
		{"only-head", head, full},
		{"all-live-reads", full, full},
		{"swapped-live-source", alternate, alternate},
		{"reattached", full, full},
	} {
		t.Run(state.name, func(t *testing.T) {
			s.SetBackend(state.backend)
			for _, m := range state.inputs.cases() {
				t.Run(m.name, func(t *testing.T) {
					run46(t, state.name, w, walletSolidityGRPCServiceDesc, m, "direct", reads, codes.Unavailable)
					run46(t, state.name, w, walletSolidityGRPCServiceDesc, m, "interceptor", reads, codes.Unavailable)
					if state.backend == state.inputs {
						run46(t, state.name, w, walletGRPCServiceDesc, m, "direct", reads, codes.OK)
						run46(t, state.name, w, walletGRPCServiceDesc, m, "interceptor", reads, codes.OK)
					}
				})
			}
		})
	}
	if head.headReads != 0 || head.acctReads != 0 {
		t.Fatalf("blocked Solidity accessed head-only backend: %+v", head)
	}
}

func TestNileWalletSolidityRecognizableProfiles(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*config.Config)
	}{
		{"mixed-explicit", func(c *config.Config) { c.ChainID = "0x2b6653dc" }},
		{"only-network-name", func(c *config.Config) {
			c.Network, c.ChainID, c.Net.P2PVersion, c.Genesis = " NILE ", "", config.Default().Net.P2PVersion, nil
		}},
		{"only-chain-id", func(c *config.Config) {
			c.Network, c.Net.P2PVersion, c.Genesis = "", config.Default().Net.P2PVersion, nil
		}},
		{"only-p2p-version", func(c *config.Config) { c.Network, c.ChainID, c.Genesis = "", "", nil }},
		{"only-full-genesis-id", func(c *config.Config) {
			c.Network, c.ChainID, c.Net.P2PVersion = "", "", config.Default().Net.P2PVersion
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, _ := nile44(t)
			c.edit(cfg)
			if id, err := cfg.NetworkIdentity(); err == nil || id != nil {
				t.Fatalf("expected an inconsistent configuration, got %+v %v", id, err)
			}
			s := New(cfg, slog.Default())
			b := fullBackend46(t, 888, 7)
			s.SetBackend(b)
			w := &walletGRPCServer{api: s}
			for _, m := range b.cases() {
				run46(t, c.name, w, walletSolidityGRPCServiceDesc, m, "interceptor", func() int { return len(b.reads) }, codes.Unavailable)
			}
			if len(b.reads) != 0 {
				t.Fatalf("mixed profile accessed backend: %v", b.reads)
			}
		})
	}
}

func TestNileWalletSolidityDecodeAndInterceptorRejection(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	b := fullBackend46(t, 888, 7)
	s.SetBackend(b)
	w := &walletGRPCServer{api: s}
	for _, m := range b.cases() {
		t.Run(m.name, func(t *testing.T) {
			for _, d := range []grpc.ServiceDesc{walletGRPCServiceDesc, walletSolidityGRPCServiceDesc} {
				reads := func() int { return len(b.reads) }
				run46(t, "policy", w, d, m, "decode-deny", reads, codes.InvalidArgument)
				run46(t, "policy", w, d, m, "interceptor-deny", reads, codes.PermissionDenied)
			}
		})
	}
}

func TestNileWalletSolidityLegacyAndMethodInventory(t *testing.T) {
	cfg := config.Default()
	s := New(cfg, slog.Default())
	b := fullBackend46(t, 7, 16)
	s.SetBackend(b)
	for _, d := range []grpc.ServiceDesc{walletGRPCServiceDesc, walletSolidityGRPCServiceDesc} {
		want := "GetNowBlock,GetBlockByNum,GetBlockById,GetTransactionById,GetTransactionInfoById,GetAccount"
		if d.ServiceName == "protocol.Wallet" {
			want += ",BroadcastTransaction,GetNodeInfo"
		}
		var names []string
		for _, m := range d.Methods {
			names = append(names, m.MethodName)
		}
		got := strings.Join(names, ",")
		t.Logf("inventory service=%s methods=%s", d.ServiceName, got)
		if got != want || len(d.Streams) != 0 {
			t.Fatalf("unexpected registration: %s", got)
		}
		for _, m := range b.cases() {
			for _, mode := range []string{"direct", "interceptor"} {
				run46(t, "legacy", &walletGRPCServer{api: s}, d, m, mode, func() int { return len(b.reads) }, codes.OK)
			}
		}
	}
}
