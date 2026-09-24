package api

import (
	"context"
	"errors"
	"fmt"
	"net"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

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
	ln, err := net.Listen("tcp", net.JoinHostPort("", fmt.Sprint(s.cfg.GRPC.Port)))
	if err != nil {
		return nil, "", err
	}
	server := grpc.NewServer()
	impl := &walletGRPCServer{api: s}
	server.RegisterService(&walletGRPCServiceDesc, impl)
	server.RegisterService(&walletSolidityGRPCServiceDesc, impl)
	go func() {
		if err := server.Serve(ln); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			s.log.Error("api: grpc serve", "addr", ln.Addr().String(), "err", err)
		}
	}()
	return server, ln.Addr().String(), nil
}

var walletGRPCServiceDesc = grpc.ServiceDesc{
	ServiceName: "protocol.Wallet",
	HandlerType: (*walletGRPCService)(nil),
	Methods: []grpc.MethodDesc{
		{MethodName: "GetNowBlock", Handler: grpcGetNowBlock},
		{MethodName: "GetBlockByNum", Handler: grpcGetBlockByNum},
		{MethodName: "GetBlockById", Handler: grpcGetBlockByID},
		{MethodName: "GetTransactionById", Handler: grpcGetTransactionByID},
		{MethodName: "GetTransactionInfoById", Handler: grpcGetTransactionInfoByID},
		{MethodName: "GetAccount", Handler: grpcGetAccount},
		{MethodName: "BroadcastTransaction", Handler: grpcBroadcastTransaction},
		{MethodName: "GetNodeInfo", Handler: grpcGetNodeInfo},
	},
}

var walletSolidityGRPCServiceDesc = grpc.ServiceDesc{
	ServiceName: "protocol.WalletSolidity",
	HandlerType: (*walletGRPCService)(nil),
	Methods: []grpc.MethodDesc{
		{MethodName: "GetNowBlock", Handler: grpcGetNowBlock},
		{MethodName: "GetBlockByNum", Handler: grpcGetBlockByNum},
		{MethodName: "GetBlockById", Handler: grpcGetBlockByID},
		{MethodName: "GetTransactionById", Handler: grpcGetTransactionByID},
		{MethodName: "GetTransactionInfoById", Handler: grpcGetTransactionInfoByID},
		{MethodName: "GetAccount", Handler: grpcGetAccount},
	},
}

func grpcGetNowBlock(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(apiProto.EmptyMessage)
	if err := dec(in); err != nil {
		return nil, err
	}
	handler := func(ctx context.Context, _ interface{}) (interface{}, error) {
		return srv.(*walletGRPCServer).getNowBlock(ctx)
	}
	if interceptor == nil {
		return handler(ctx, in)
	}
	return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: "/protocol.Wallet/GetNowBlock"}, handler)
}

func grpcGetBlockByNum(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(apiProto.NumberMessage)
	if err := dec(in); err != nil {
		return nil, err
	}
	handler := func(ctx context.Context, req interface{}) (interface{}, error) {
		return srv.(*walletGRPCServer).getBlockByNumber(ctx, req.(*apiProto.NumberMessage))
	}
	if interceptor == nil {
		return handler(ctx, in)
	}
	return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: "/protocol.Wallet/GetBlockByNum"}, handler)
}

func grpcGetBlockByID(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(apiProto.BytesMessage)
	if err := dec(in); err != nil {
		return nil, err
	}
	handler := func(ctx context.Context, req interface{}) (interface{}, error) {
		return srv.(*walletGRPCServer).getBlockByID(ctx, req.(*apiProto.BytesMessage))
	}
	if interceptor == nil {
		return handler(ctx, in)
	}
	return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: "/protocol.Wallet/GetBlockById"}, handler)
}

func grpcGetAccount(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(core.Account)
	if err := dec(in); err != nil {
		return nil, err
	}
	handler := func(ctx context.Context, req interface{}) (interface{}, error) {
		return srv.(*walletGRPCServer).getAccount(ctx, req.(*core.Account))
	}
	if interceptor == nil {
		return handler(ctx, in)
	}
	return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: "/protocol.Wallet/GetAccount"}, handler)
}

func grpcGetTransactionByID(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(apiProto.BytesMessage)
	if err := dec(in); err != nil {
		return nil, err
	}
	handler := func(ctx context.Context, req interface{}) (interface{}, error) {
		return srv.(*walletGRPCServer).getTransactionByID(ctx, req.(*apiProto.BytesMessage))
	}
	if interceptor == nil {
		return handler(ctx, in)
	}
	return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: "/protocol.Wallet/GetTransactionById"}, handler)
}

func grpcGetTransactionInfoByID(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(apiProto.BytesMessage)
	if err := dec(in); err != nil {
		return nil, err
	}
	handler := func(ctx context.Context, req interface{}) (interface{}, error) {
		return srv.(*walletGRPCServer).getTransactionInfoByID(ctx, req.(*apiProto.BytesMessage))
	}
	if interceptor == nil {
		return handler(ctx, in)
	}
	return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: "/protocol.Wallet/GetTransactionInfoById"}, handler)
}

func grpcBroadcastTransaction(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(core.Transaction)
	if err := dec(in); err != nil {
		return nil, err
	}
	handler := func(ctx context.Context, req interface{}) (interface{}, error) {
		return srv.(*walletGRPCServer).broadcastTransaction(ctx, req.(*core.Transaction))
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
	backend := s.api.backendSnapshot()
	if backend == nil {
		return nil, status.Error(codes.Unavailable, "node state is not ready")
	}
	if block := backend.HeadBlock(); block != nil {
		return block, nil
	}
	return nil, status.Error(codes.NotFound, "chain head is not initialized")
}

func (s *walletGRPCServer) getBlockByNumber(_ context.Context, req *apiProto.NumberMessage) (*core.Block, error) {
	reader, ok := s.api.backendSnapshot().(blockBackend)
	if !ok {
		return nil, status.Error(codes.Unavailable, "block lookup is not available")
	}
	block, err := reader.BlockByNumber(req.GetNum())
	if err != nil {
		return nil, status.Error(codes.NotFound, "block not found")
	}
	return block, nil
}

func (s *walletGRPCServer) getBlockByID(_ context.Context, req *apiProto.BytesMessage) (*core.Block, error) {
	reader, ok := s.api.backendSnapshot().(blockBackend)
	if !ok {
		return nil, status.Error(codes.Unavailable, "block lookup is not available")
	}
	block, err := reader.BlockByID(req.GetValue())
	if err != nil {
		return nil, status.Error(codes.NotFound, "block not found")
	}
	return block, nil
}

func (s *walletGRPCServer) getAccount(_ context.Context, req *core.Account) (*core.Account, error) {
	backend := s.api.backendSnapshot()
	if backend == nil {
		return nil, status.Error(codes.Unavailable, "node state is not ready")
	}
	account, err := backend.Account(req.GetAddress())
	if err != nil {
		return nil, status.Error(codes.NotFound, "account not found")
	}
	return account, nil
}

func (s *walletGRPCServer) getTransactionByID(_ context.Context, req *apiProto.BytesMessage) (*core.Transaction, error) {
	reader, ok := s.api.backendSnapshot().(transactionReader)
	if !ok {
		return nil, status.Error(codes.Unavailable, "transaction lookup is not available")
	}
	if len(req.GetValue()) != 32 {
		return nil, status.Error(codes.InvalidArgument, "transaction id must be 32 bytes")
	}
	tx, _, err := reader.TransactionByID(req.GetValue())
	if err != nil {
		return nil, status.Error(codes.NotFound, "transaction not found")
	}
	return tx, nil
}

func (s *walletGRPCServer) getTransactionInfoByID(_ context.Context, req *apiProto.BytesMessage) (*core.TransactionInfo, error) {
	reader, ok := s.api.backendSnapshot().(transactionReader)
	if !ok {
		return nil, status.Error(codes.Unavailable, "transaction lookup is not available")
	}
	if len(req.GetValue()) != 32 {
		return nil, status.Error(codes.InvalidArgument, "transaction id must be 32 bytes")
	}
	info, err := reader.TransactionInfoByID(req.GetValue())
	if err != nil {
		return nil, status.Error(codes.NotFound, "transaction info not found")
	}
	return info, nil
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
	result := &core.NodeInfo{}
	if head := s.api.backendSnapshot(); head != nil {
		if block := head.HeadBlock(); block != nil {
			result.Block = fmt.Sprintf("%d", block.GetBlockHeader().GetRawData().GetNumber())
		}
	}
	return result, nil
}
