package api

import (
	"context"
	"log/slog"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestNileSolidV2TimeOrdering96(t *testing.T) {
	cfg, zero := nile44(t)
	history := historicalBlocks80(t) // Digest, full IDs and archive parent links.
	one, two, three := history[0], history[1], history[2]
	const (
		oneMS   = 1572510117000
		twoMS   = 1572510126000
		solidMS = 1572510129000
		badView = "invalid independent Nile solid snapshot"
	)
	if zero.GetBlockHeader().GetRawData().GetTimestamp() != 0 ||
		one.GetBlockHeader().GetRawData().GetTimestamp() != oneMS ||
		two.GetBlockHeader().GetRawData().GetTimestamp() != twoMS ||
		three.GetBlockHeader().GetRawData().GetTimestamp() != solidMS {
		t.Fatal("unexpected historical block times")
	}
	atTime := func(original *core.Block, ts int64) *core.Block {
		variant := proto.CloneOf(original)
		variant.BlockHeader.RawData.Timestamp = ts
		return variant
	}
	s := New(cfg, slog.Default())
	b := &solidBackend95{blockV2Backend86: &blockV2Backend86{block: rpc44Head(999)}}
	s.SetBackend(b)
	d := s.walletSolidityGRPCDescriptor()
	call := func(t *testing.T, method string, height int64) (any, error) {
		t.Helper()
		path := ""
		r, err := invokeSolid95(t, s, d, t.Context(), method, height,
			func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				path = info.FullMethod
				if method == num86 && req.(*apiProto.NumberMessage).GetNum() != height {
					t.Fatal("wrong request height in interceptor")
				}
				return next(ctx, req)
			})
		if path != "/protocol.WalletSolidity/"+method {
			t.Fatalf("wrong method path: %q", path)
		}
		return r, err
	}
	for _, c := range []struct {
		name, method string
		height       int64
		target       *core.Block
		code         codes.Code
		message      string
	}{
		{"latest", now86, 0, three, codes.OK, ""},
		{"exact-solid-height", num86, 3, three, codes.OK, ""},
		{"genesis", num86, 0, zero, codes.OK, ""},
		{"exact-direct-parent", num86, 2, two, codes.OK, ""},
		{"lower-nonadjacent", num86, 1, one, codes.OK, ""},
		{"lower-nonadjacent-earlier-by-one-ms", num86, 1, atTime(one, solidMS-1), codes.OK, ""},
		{"lower-nonadjacent-equal-time", num86, 1, atTime(one, solidMS), codes.DataLoss, badView},
		{"lower-nonadjacent-later-time", num86, 1, atTime(one, solidMS+3000), codes.DataLoss, badView},
		{"wrong-direct-parent", num86, 2, atTime(two, twoMS+1), codes.DataLoss, badView},
		{"above-solid-height", num86, 4, one, codes.OutOfRange, "requested height exceeds the verified solid point"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// proof95 independently computes SHA-256 of the complete protobuf
			// raw head, with the big-endian height prefix. The timestamp-only
			// variants have matching IDs; the provider returns no error.
			b.proof = proof95(t, three, c.target)
			h := c.target.GetBlockHeader().GetRawData()
			t.Logf("provided anchor=3 id=%x ms=%d target=%d id=%x ms=%d", b.proof.solidID, solidMS,
				h.GetNumber(), b.proof.targetID, h.GetTimestamp())
			r, err := call(t, c.method, c.height)
			selector := c.height
			if c.method == now86 {
				selector = -1
			}
			solidReads95(t, b, selector)
			if c.code == codes.OK {
				wantSolid95(t, r, err, c.target)
				return
			}

			// Preserve any erroneous successful response before asserting the
			// rejection, then recover on the same server and backend instance.
			if status.Code(err) == codes.OK {
				t.Log("unexpected successful protobuf response:")
				wantSolid95(t, r, err, c.target)
			}
			b.proof = proof95(t, three, one)
			fixed, fixedErr := call(t, num86, 1)
			wantSolid95(t, fixed, fixedErr, one)
			solidReads95(t, b, 1)
			assertFailure86(t, r, err, c.code, c.message)
		})
	}

	t.Run("ordinary-head-has-no-solid-capability", func(t *testing.T) {
		s.SetBackend(b.blockV2Backend86)
		r, err := call(t, num86, 1)
		assertFailure86(t, r, err, codes.Unavailable, "independent solid state is not available")
		solidReads95(t, b)
		s.SetBackend(b)
		b.proof = proof95(t, three, one)
		r, err = call(t, num86, 1)
		wantSolid95(t, r, err, one)
		solidReads95(t, b, 1)
	})
}
