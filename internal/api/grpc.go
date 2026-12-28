package api

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Redchar1992/go-tron/internal/config"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// walletGRPCServer is intentionally a small, generated-descriptor-compatible surface. The
// checked-in api.pb.go contains all Wallet message descriptors but no grpc stubs; registering
// these high-value unary methods keeps protobuf clients usable while the remaining java-tron
// Wallet/WalletSolidity method matrix is filled in incrementally.
type walletGRPCServer struct{ api *Server }

type walletGRPCService interface{}

func (s *Server) listenGRPC() (*grpc.Server, string, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(strings.TrimSpace(s.cfg.GRPC.Host), fmt.Sprint(s.cfg.GRPC.Port)))
	if err != nil {
		return nil, "", err
	}
	server := grpc.NewServer()
	impl := &walletGRPCServer{api: s}
	server.RegisterService(s.walletGRPCDescriptor(), impl)
	server.RegisterService(s.walletSolidityGRPCDescriptor(), impl)
	go func() {
		if err := server.Serve(ln); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			s.log.Error("api: grpc serve", "addr", ln.Addr().String(), "err", err)
		}
	}()
	return server, ln.Addr().String(), nil
}

const (
	walletGRPCName         = "protocol.Wallet"
	walletSolidityGRPCName = "protocol.WalletSolidity"
)

var walletGRPCServiceDesc = grpc.ServiceDesc{
	ServiceName: walletGRPCName,
	HandlerType: (*walletGRPCService)(nil),
	Methods: append(walletReadMethods(walletGRPCName),
		grpc.MethodDesc{MethodName: "BroadcastTransaction", Handler: grpcBroadcastTransaction},
		grpc.MethodDesc{MethodName: "GetNodeInfo", Handler: grpcGetNodeInfo},
	),
}

var walletSolidityGRPCServiceDesc = grpc.ServiceDesc{
	ServiceName: walletSolidityGRPCName,
	HandlerType: (*walletGRPCService)(nil),
	Methods:     walletReadMethods(walletSolidityGRPCName),
}

func walletReadMethods(service string) []grpc.MethodDesc {
	return []grpc.MethodDesc{
		walletReadMethod(service, "GetNowBlock", func(w *walletGRPCServer, ctx context.Context, _ *apiProto.EmptyMessage) (*core.Block, error) {
			if service == walletSolidityGRPCName {
				// The descriptor guard already rejected non-legacy Solidity.
				return legacyWalletNowBlock(w.api.backendSnapshot())
			}
			return w.getNowBlock(ctx)
		}),
		walletReadMethod(service, "GetBlockByNum", (*walletGRPCServer).getBlockByNumber),
		walletReadMethod(service, "GetBlockById", (*walletGRPCServer).getBlockByID),
		walletReadMethod(service, "GetTransactionById", (*walletGRPCServer).getTransactionByID),
		walletReadMethod(service, "GetTransactionInfoById", (*walletGRPCServer).getTransactionInfoByID),
		walletReadMethod(service, "GetAccount", (*walletGRPCServer).getAccount),
	}
}

func walletReadMethod[Req, Resp any](service, method string, read func(*walletGRPCServer, context.Context, *Req) (*Resp, error)) grpc.MethodDesc {
	fullMethod := "/" + service + "/" + method
	return grpc.MethodDesc{
		MethodName: method,
		Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
			in := new(Req)
			if err := dec(in); err != nil {
				return nil, err
			}
			handler := func(ctx context.Context, req any) (any, error) {
				w := srv.(*walletGRPCServer)
				if service == walletSolidityGRPCName && !w.allowsLegacySolidityReads() {
					return nil, status.Error(codes.Unavailable, "independent solid state is not available")
				}
				return read(w, ctx, req.(*Req))
			}
			if interceptor == nil {
				return handler(ctx, in)
			}
			return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: fullMethod}, handler)
		},
	}
}

// The existing Solidity aliases are only kept for the non-Nile surface. Nile
// has no independent solid backend here. Match known Nile configuration
// markers before any backend access; a mixed or invalid Nile profile must not
// fall through merely because it fails full identity validation.
func (s *walletGRPCServer) allowsLegacySolidityReads() bool {
	if s.api == nil || s.api.cfg == nil {
		return false
	}
	cfg := s.api.cfg
	net := strings.TrimSpace(cfg.Network)
	chainID := strings.TrimSpace(cfg.ChainID)
	if strings.EqualFold(net, "nile") ||
		strings.EqualFold(net, "mainnet") ||
		strings.EqualFold(chainID, config.NileChainID) ||
		strings.EqualFold(chainID, config.MainnetChainID) ||
		cfg.Net.P2PVersion == config.NileP2PVersion {
		return false
	}
	if cfg.Genesis != nil {
		if id, err := cfg.Genesis.BlockID(); err == nil {
			hexID := hex.EncodeToString(id)
			if hexID == config.NileGenesisID || hexID == config.MainnetGenesisID {
				return false
			}
		}
	}
	return true
}

func grpcBroadcastTransaction(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(core.Transaction)
	if err := dec(in); err != nil {
		return nil, err
	}
	handler := func(ctx context.Context, req interface{}) (interface{}, error) {
		w := srv.(*walletGRPCServer)
		if failure := w.api.transactionSubmissionError(); failure != nil {
			code := codes.FailedPrecondition
			if failure == errRPCNileReadOnly {
				code = codes.PermissionDenied
			}
			return nil, status.Error(code, failure.message)
		}
		return w.broadcastTransaction(ctx, req.(*core.Transaction))
	}
	if interceptor == nil {
		return handler(ctx, in)
	}
	return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: "/protocol.Wallet/BroadcastTransaction"}, handler)
}

func grpcGetNodeInfo(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(apiProto.EmptyMessage)
	if err := dec(in); err != nil {
		return nil, err
	}
	handler := func(ctx context.Context, _ interface{}) (interface{}, error) {
		return srv.(*walletGRPCServer).getNodeInfo(ctx)
	}
	if interceptor == nil {
		return handler(ctx, in)
	}
	return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: "/protocol.Wallet/GetNodeInfo"}, handler)
}

func (s *walletGRPCServer) getNowBlock(context.Context) (*core.Block, error) {
	backend, revision := s.api.backendBinding()
	if head, checked, failure := s.api.readNileWalletNowBlock(backend, revision); checked {
		return head, walletBlockGRPCError(failure)
	}
	return legacyWalletNowBlock(backend)
}

func legacyWalletNowBlock(backend Backend) (*core.Block, error) {
	if backend == nil {
		return nil, status.Error(codes.Unavailable, "node state is not ready")
	}
	if block := backend.HeadBlock(); block != nil {
		return block, nil
	}
	return nil, status.Error(codes.NotFound, "chain head is not initialized")
}

func (s *walletGRPCServer) getBlockByNumber(_ context.Context, req *apiProto.NumberMessage) (*core.Block, error) {
	q, failure := s.api.walletBlockReader()
	if failure != nil {
		return nil, walletBlockGRPCError(failure)
	}
	result, failure := q.byNumber(req.GetNum())
	return result, walletBlockGRPCError(failure)
}

func (s *walletGRPCServer) getBlockByID(_ context.Context, req *apiProto.BytesMessage) (*core.Block, error) {
	q, failure := s.api.walletBlockReader()
	if failure != nil {
		return nil, walletBlockGRPCError(failure)
	}
	result, failure := q.byID(req.GetValue())
	return result, walletBlockGRPCError(failure)
}

func walletBlockGRPCError(failure *walletBlockFailure) error {
	if failure == nil {
		return nil
	}
	code := codes.Unavailable
	switch failure.httpCode {
	case http.StatusBadRequest:
		code = codes.InvalidArgument
	case http.StatusBadGateway:
		code = codes.DataLoss
	case http.StatusNotFound:
		code = codes.NotFound
	}
	return status.Error(code, failure.message)
}

func (s *walletGRPCServer) getAccount(_ context.Context, req *core.Account) (*core.Account, error) {
	q, failure := s.api.walletAccountReader()
	if failure != nil {
		return nil, walletAccountGRPCError(failure)
	}
	account, failure := q.get(req.GetAddress())
	return account, walletAccountGRPCError(failure)
}

func walletAccountGRPCError(failure *walletAccountFailure) error {
	if failure == nil {
		return nil
	}
	code := codes.Unavailable
	switch failure.httpCode {
	case http.StatusBadRequest:
		code = codes.InvalidArgument
	case http.StatusNotFound:
		code = codes.NotFound
	case http.StatusInternalServerError:
		code = codes.Internal
	case http.StatusBadGateway:
		code = codes.DataLoss
	}
	return status.Error(code, failure.message)
}

func (s *walletGRPCServer) getTransactionByID(_ context.Context, req *apiProto.BytesMessage) (*core.Transaction, error) {
	q, failure := s.api.walletTransactionReader()
	if failure != nil {
		return nil, walletTransactionGRPCError(failure)
	}
	tx, failure := q.get(req.GetValue())
	return tx, walletTransactionGRPCError(failure)
}

func walletTransactionGRPCError(failure *walletTransactionFailure) error {
	if failure == nil {
		return nil
	}
	code := codes.Unavailable
	switch failure.httpCode {
	case http.StatusBadRequest:
		code = codes.InvalidArgument
	case http.StatusNotFound:
		code = codes.NotFound
	case http.StatusInternalServerError:
		code = codes.Internal
	case http.StatusBadGateway:
		code = codes.DataLoss
	}
	return status.Error(code, failure.message)
}

func (s *walletGRPCServer) getTransactionInfoByID(_ context.Context, req *apiProto.BytesMessage) (*core.TransactionInfo, error) {
	q, failure := s.api.walletReceiptReader()
	if failure != nil {
		return nil, walletReceiptGRPCError(failure)
	}
	info, failure := q.get(req.GetValue())
	return info, walletReceiptGRPCError(failure)
}

func walletReceiptGRPCError(failure *walletReceiptFailure) error {
	if failure == nil {
		return nil
	}
	code := codes.Unavailable
	switch failure.httpCode {
	case http.StatusBadRequest:
		code = codes.InvalidArgument
	case http.StatusNotFound:
		code = codes.NotFound
	case http.StatusInternalServerError:
		code = codes.Internal
	case http.StatusBadGateway:
		code = codes.DataLoss
	}
	return status.Error(code, failure.message)
}

func (s *walletGRPCServer) broadcastTransaction(_ context.Context, tx *core.Transaction) (*apiProto.Return, error) {
	tb, ok := s.api.backendSnapshot().(transactionBackend)
	if !ok {
		return &apiProto.Return{Result: false, Code: apiProto.Return_OTHER_ERROR, Message: []byte("transaction submission is not available")}, nil
	}
	txID, err := tb.PushTransaction(tx)
	if err != nil {
		return &apiProto.Return{Result: false, Code: apiProto.Return_OTHER_ERROR, Message: []byte(err.Error())}, nil
	}
	return &apiProto.Return{Result: true, Code: apiProto.Return_SUCCESS, Message: txID}, nil
}

func (s *walletGRPCServer) getNodeInfo(_ context.Context) (*core.NodeInfo, error) {
	b, revision := s.api.backendBinding()
	if head, checked, err := s.api.readNileNowHead(b, revision); checked {
		if err != nil {
			return nil, walletBlockGRPCError(walletNowHeadFailure(err))
		}
		return &core.NodeInfo{Block: fmt.Sprintf("%d", head.GetBlockHeader().GetRawData().GetNumber())}, nil
	}
	result := &core.NodeInfo{}
	if b != nil {
		if block := b.HeadBlock(); block != nil {
			result.Block = fmt.Sprintf("%d", block.GetBlockHeader().GetRawData().GetNumber())
		}
	}
	return result, nil
}
