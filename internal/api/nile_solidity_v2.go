package api

import (
	"bytes"
	"context"
	"encoding/hex"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Redchar1992/go-tron/internal/block"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const latestNileSolidHeight int64 = -1

// Implement only with an independently verified solid ledger. All values
// must be detached from one such view: its full genesis ID, solid anchor and
// exact canonical target in that view (not merely a block with that height).
// A height of -1 requests the solid anchor itself. Even when the target is
// not adjacent, its ancestry up to that anchor is the provider's obligation.
// A live head, claimed height, peer report or external observation is not
// this capability. Manager does not implement it.
type verifiedNileSolidBlockReader interface {
	ReadVerifiedNileSolidBlock(ctx context.Context, height int64) (genesisID [block.HashLen]byte,
		solid *core.BlockHeaderRaw, solidID [block.HashLen]byte, target *core.Block, targetID [block.HashLen]byte, err error)
}

var nileWalletSolidityGRPCServiceDesc = func() grpc.ServiceDesc {
	desc := walletSolidityGRPCServiceDesc
	desc.Methods = append([]grpc.MethodDesc(nil), desc.Methods...)
	desc.Methods = append(desc.Methods,
		nileSolidV2ReadMethod("GetNowBlock2", func(w *walletGRPCServer, ctx context.Context, _ *apiProto.EmptyMessage) (*apiProto.BlockExtention, error) {
			return w.api.readNileSolidBlock(ctx, latestNileSolidHeight)
		}),
		nileSolidV2ReadMethod("GetBlockByNum2", func(w *walletGRPCServer, ctx context.Context, req *apiProto.NumberMessage) (*apiProto.BlockExtention, error) {
			if req.GetNum() < 0 {
				return nil, walletBlockGRPCError(walletBlockBadNumber)
			}
			return w.api.readNileSolidBlock(ctx, req.GetNum())
		}),
	)
	return desc
}()

func (s *Server) walletSolidityGRPCDescriptor() *grpc.ServiceDesc {
	if identity, err := s.rpcNetworkIdentity(); err == nil && identity != nil {
		return &nileWalletSolidityGRPCServiceDesc
	}
	return &walletSolidityGRPCServiceDesc
}

// The original WalletSolidity adapter intentionally rejects Nile aliases.
// These reads implement no alias and have their own independent-view gate.
func nileSolidV2ReadMethod[Req any](name string, read func(*walletGRPCServer, context.Context, *Req) (*apiProto.BlockExtention, error)) grpc.MethodDesc {
	fullMethod := "/" + walletSolidityGRPCName + "/" + name
	return grpc.MethodDesc{MethodName: name, Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
		in := new(Req)
		if err := dec(in); err != nil {
			return nil, err
		}
		handle := func(ctx context.Context, req any) (any, error) {
			reply, err := read(srv.(*walletGRPCServer), ctx, req.(*Req))
			if err != nil {
				return nil, err // Do not box a typed nil.
			}
			return reply, nil
		}
		if interceptor == nil {
			return handle(ctx, in)
		}
		reply, err := interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: fullMethod}, handle)
		if err != nil {
			return nil, err
		}
		return reply, nil
	}}
}

var (
	errNileSolidUnavailable = status.Error(codes.Unavailable, "independent solid state is not available")
	errNileSolidRead        = status.Error(codes.Unavailable, "could not read independent solid state")
	errNileSolidConflict    = status.Error(codes.DataLoss, "invalid independent Nile solid snapshot")
	errNileSolidOutOfRange  = status.Error(codes.OutOfRange, "requested height exceeds the verified solid point")
)

func (s *Server) readNileSolidBlock(ctx context.Context, requested int64) (*apiProto.BlockExtention, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	identity, err := s.rpcNetworkIdentity()
	if err != nil || identity == nil {
		return nil, walletBlockGRPCError(walletBlockBadConfig)
	}
	backend, revision := s.backendBinding()
	reader, ok := backend.(verifiedNileSolidBlockReader)
	if !ok {
		return nil, errNileSolidUnavailable
	}
	if err := s.checkNileWalletBlockRevision(revision); err != nil {
		return nil, err
	}
	genesis, solid, solidID, candidate, targetID, err := reader.ReadVerifiedNileSolidBlock(ctx, requested)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, status.FromContextError(ctxErr).Err()
	}
	if err := s.checkNileWalletBlockRevision(revision); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, errNileSolidRead
	}
	if genesis == ([block.HashLen]byte{}) || solid == nil {
		return nil, errNileSolidUnavailable
	}
	if hex.EncodeToString(genesis[:]) != identity.GenesisID || !solidHeaderMatches(solid, solidID, identity.GenesisID) {
		return nil, errNileSolidConflict
	}

	height := requested
	if height == latestNileSolidHeight {
		height = solid.GetNumber()
	}
	if height > solid.GetNumber() {
		return nil, errNileSolidOutOfRange
	}
	raw := candidate.GetBlockHeader().GetRawData()
	if raw == nil {
		return nil, errNileSolidUnavailable
	}
	if raw.GetNumber() != height || !solidHeaderMatches(raw, targetID, identity.GenesisID) {
		return nil, errNileSolidConflict
	}
	if height < solid.GetNumber() && raw.GetTimestamp() >= solid.GetTimestamp() {
		return nil, errNileSolidConflict
	}
	switch solid.GetNumber() - height {
	case 0:
		if solidID != targetID {
			return nil, errNileSolidConflict
		}
	case 1:
		if !bytes.Equal(solid.GetParentHash(), targetID[:]) {
			return nil, errNileSolidConflict
		}
	}
	checked, failure := s.checkNileWalletBlockBody(candidate, revision)
	if failure != nil {
		return nil, walletBlockGRPCError(failure)
	}
	reply, err := s.nileWalletBlockExtension(checked, targetID[:], revision)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, status.FromContextError(ctxErr).Err()
	}
	return reply, err
}

func solidHeaderMatches(raw *core.BlockHeaderRaw, reported [block.HashLen]byte, genesisID string) bool {
	id, err := checkedNileHeaderID(raw)
	return err == nil && bytes.Equal(id, reported[:]) && checkHeaderAnchor(raw, id, genesisID) == nil
}
