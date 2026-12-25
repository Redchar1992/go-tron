package api

import (
	"bytes"
	"context"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

var nileWalletGRPCServiceDesc = func() grpc.ServiceDesc {
	desc := walletGRPCServiceDesc
	desc.Methods = append([]grpc.MethodDesc(nil), desc.Methods...)
	desc.Methods = append(desc.Methods,
		nileWalletReadMethod("GetNowBlock2", (*walletGRPCServer).getNowBlock2),
		nileWalletReadMethod("GetBlockByNum2", (*walletGRPCServer).getBlockByNumber2),
		nileWalletReadMethod("GetTransactionCountByBlockNum", (*walletGRPCServer).getTransactionCountByBlockNum),
	)
	return desc
}()

// The shared unary adapter boxes *Resp into any. For the explicit Nile
// additions, a failed typed response must be nil even inside interceptors.
func nileWalletReadMethod[Req, Resp any](name string, read func(*walletGRPCServer, context.Context, *Req) (*Resp, error)) grpc.MethodDesc {
	method := walletReadMethod(walletGRPCName, name, read)
	handler := method.Handler
	method.Handler = func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
		return handler(srv, ctx, dec, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
			read := func(ctx context.Context, req any) (any, error) {
				response, err := next(ctx, req)
				if err != nil {
					return nil, err
				}
				return response, nil
			}
			if interceptor == nil {
				return read(ctx, req)
			}
			return interceptor(ctx, req, info, read)
		})
	}
	return method
}

func (s *Server) walletGRPCDescriptor() *grpc.ServiceDesc {
	if identity, err := s.rpcNetworkIdentity(); err == nil && identity != nil {
		return &nileWalletGRPCServiceDesc
	}
	return &walletGRPCServiceDesc
}

func (w *walletGRPCServer) getNowBlock2(_ context.Context, _ *apiProto.EmptyMessage) (*apiProto.BlockExtention, error) {
	s := w.api
	b, revision := s.backendBinding()
	snapshot, checked, err := s.readNileNowSnapshot(b, revision)
	if !checked {
		return nil, walletBlockGRPCError(walletBlockBadConfig)
	}
	if err != nil {
		return nil, walletBlockGRPCError(walletNowHeadFailure(err))
	}
	candidate, failure := s.checkNileWalletBlockBody(snapshot.head, revision)
	if failure != nil {
		return nil, walletBlockGRPCError(failure)
	}
	return s.nileWalletBlockExtension(candidate, snapshot.id, revision)
}

func (w *walletGRPCServer) getBlockByNumber2(_ context.Context, req *apiProto.NumberMessage) (*apiProto.BlockExtention, error) {
	candidate, revision, err := w.api.readNileWalletBlockByNumber(req.GetNum())
	if err != nil {
		return nil, err
	}
	return w.api.nileWalletBlockExtension(candidate, nil, revision)
}

func (w *walletGRPCServer) getTransactionCountByBlockNum(_ context.Context, req *apiProto.NumberMessage) (*apiProto.NumberMessage, error) {
	s := w.api
	candidate, revision, err := s.readNileWalletBlockByNumber(req.GetNum())
	if err != nil {
		return nil, err
	}
	txs, err := s.nileWalletCompleteBlockRows(candidate, revision)
	if err != nil {
		return nil, err
	}
	reply := &apiProto.NumberMessage{Num: int64(len(txs))}
	if err := s.checkNileWalletBlockRevision(revision); err != nil {
		return nil, err
	}
	return reply, nil
}

func (s *Server) readNileWalletBlockByNumber(height int64) (*core.Block, uint64, error) {
	q, failure := s.walletBlockReader()
	if failure != nil {
		return nil, 0, walletBlockGRPCError(failure)
	}
	if !q.checked {
		return nil, 0, walletBlockGRPCError(walletBlockBadConfig)
	}
	candidate, failure := q.byNumber(height)
	return candidate, q.revision, walletBlockGRPCError(failure)
}

func (s *Server) checkNileWalletBlockRevision(revision uint64) error {
	if _, current := s.backendBinding(); current != revision {
		return walletBlockGRPCError(walletBlockRebound)
	}
	return nil
}

// The candidate has passed the ordinary Nile header/body checks. V1 accepts
// header-only snapshots; the v2 projection and count both need either a
// validated body or the empty root.
func (s *Server) nileWalletCompleteBlockRows(candidate *core.Block, revision uint64) ([]*core.Transaction, error) {
	if err := s.checkNileWalletBlockRevision(revision); err != nil {
		return nil, err
	}
	txs := candidate.GetTransactions()
	if len(txs) == 0 && !bytes.Equal(candidate.GetBlockHeader().GetRawData().GetTxTrieRoot(), block.ZeroHash()) {
		return nil, walletBlockGRPCError(&walletBlockFailure{
			httpCode: walletBlockUnavailable.httpCode,
			message:  "complete local block body is not available",
		})
	}
	return txs, nil
}

func (s *Server) nileWalletBlockExtension(candidate *core.Block, id []byte, revision uint64) (*apiProto.BlockExtention, error) {
	txs, err := s.nileWalletCompleteBlockRows(candidate, revision)
	if err != nil {
		return nil, err
	}
	raw := candidate.GetBlockHeader().GetRawData()
	if id == nil {
		var err error
		id, err = block.IDFromHeaderRaw(raw)
		if err != nil {
			return nil, walletBlockGRPCError(walletBlockBadHeader)
		}
	}
	result := &apiProto.BlockExtention{
		BlockHeader: proto.CloneOf(candidate.GetBlockHeader()),
		Blockid:     id,
	}
	if len(txs) > 0 {
		result.Transactions = make([]*apiProto.TransactionExtention, 0, len(txs))
	}
	for _, tx := range txs {
		detached := proto.CloneOf(tx)
		result.Transactions = append(result.Transactions, &apiProto.TransactionExtention{
			Transaction: detached,
			Txid:        actuator.TxID(detached),
			// Packaging success is not an execution result. The original
			// transaction (including any REVERT) is preserved unchanged.
			Result: &apiProto.Return{Result: true, Code: apiProto.Return_SUCCESS},
		})
	}
	if err := s.checkNileWalletBlockRevision(revision); err != nil {
		return nil, err
	}
	return result, nil
}
