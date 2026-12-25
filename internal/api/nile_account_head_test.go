package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type accountHead77Backend struct {
	// Neither the old reads nor the fee API may be called in the new path.
	balance49Backend
	proof        *feeSnapshot76
	read         func([]byte) (*core.Account, error)
	beforeReturn func()
	headReads    int
}

func (b *accountHead77Backend) LocalAccountAtHead(addr []byte) (*core.Account, *core.BlockHeaderRaw, [block.HashLen]byte, [block.HashLen]byte, error) {
	b.headReads++
	account, err := b.read(addr)
	if b.beforeReturn != nil {
		b.beforeReturn()
	}
	return account, b.proof.header, b.proof.headID, b.proof.genesisID, err
}

func newAccountHead77(t *testing.T, raw *core.BlockHeaderRaw, balance int64) *accountHead77Backend {
	t.Helper()
	return &accountHead77Backend{
		balance49Backend: balance49Backend{read: balance49Account(balance)},
		proof:            cleanPriceSnapshot76(t, raw),
		read:             balance49Account(balance),
	}
}

func accountHeadQueries77(t *testing.T, s *Server) (rpc44Reply, nativeAccountReply50) {
	t.Helper()
	rep := rpc44(t, s, "9007199254740993", "eth_getBalance", "[\""+balance49ABI+"\",\"latest\"]")
	out := queryAccount50(t, s, balance49Native, nile45Bytes(t, balance49Native))
	t.Logf("HTTP=%d reply=%s gRPC=%s account=%s message=%q", out.httpCode, out.body, out.grpcCode, accountSummary50(out.grpc), out.grpcMessage)
	return rep, out
}

func assertAccountHead77(t *testing.T, s *Server, b *accountHead77Backend, rpcCode, httpCode int, grpcCode codes.Code, httpMsg string, want *core.Account, wantQuantity string) {
	t.Helper()
	old := b.headReads
	rep, out := accountHeadQueries77(t, s)
	t.Logf("optional=%d fallback=%d other=%d", b.headReads-old, len(b.lookupIDs), b.otherCalls)
	if out.httpCode != httpCode || out.grpcCode != grpcCode {
		t.Errorf("HTTP or gRPC status changed: HTTP=%d gRPC=%s", out.httpCode, out.grpcCode)
	}
	if rpcCode != 0 {
		if rep.Error == nil || rep.Error.Code != rpcCode || rep.Result != nil {
			t.Errorf("expected JSON-RPC error %d only; error=%+v result=%s", rpcCode, rep.Error, rep.Result)
		}
		var body map[string]string
		if json.Unmarshal([]byte(out.body), &body) != nil || len(body) != 1 || body["Error"] != httpMsg ||
			out.grpcMessage != httpMsg || out.json != nil || out.grpc != nil {
			t.Errorf("native rejection leaked or changed data: %s / %q", out.body, out.grpcMessage)
		}
	} else {
		want44String(t, rep, wantQuantity)
		if !proto.Equal(out.json, want) || !proto.Equal(out.grpc, want) {
			t.Error("lost native account content")
		}
	}
	if b.headReads != old+3 || len(b.lookupIDs)+b.otherCalls != 0 {
		t.Fatal("did not make exactly one same-view call per endpoint, without fallback")
	}
}

func TestNileAccountSameHead77(t *testing.T) {
	cfg, _ := nile44(t)
	raw := firstHistoricalHead63(t).GetBlockHeader().GetRawData()
	const rejected = "conflicting local account read result"
	for _, c := range []struct {
		name    string
		alter   func(*accountHead77Backend)
		code    int
		http    int
		grpc    codes.Code
		message string
	}{
		{"ledger-clock-minus-1ms", func(b *accountHead77Backend) {
			b.proof.header = nil
			b.read = func([]byte) (*core.Account, error) { return nil, errors.New("private ledger clock conflict") }
		}, -32603, 500, codes.Internal, "could not read selected local account"},
		{"same-height-wrong-complete-id", func(b *accountHead77Backend) { b.proof.headID[31] ^= 1 }, -32005, 502, codes.DataLoss, rejected},
		{"different-genesis-same-suffix", func(b *accountHead77Backend) { b.proof.genesisID[11] ^= 1 }, -32002, 502, codes.DataLoss, rejected},
		{"synthetic-root-no-local-genesis", func(b *accountHead77Backend) {
			b.proof.header = nil
			b.read = func([]byte) (*core.Account, error) { return nil, nil }
		}, -32001, 503, codes.Unavailable, "selected local account state is unavailable"},
		{"no-clock", func(b *accountHead77Backend) { b.proof.header = nil }, -32001, 503, codes.Unavailable, "selected local account state is unavailable"},
		{"bad-anchor", func(b *accountHead77Backend) {
			b.proof.header.ParentHash[31] ^= 1
			b.proof.headID = priceHeadID76(t, b.proof.header)
		}, -32002, 502, codes.DataLoss, rejected},
		{"malformed-head", func(b *accountHead77Backend) { b.proof.header.ProtoReflect().SetUnknown([]byte{0x80}) }, -32005, 502, codes.DataLoss, rejected},
		{"not-found-with-invalid-head", func(b *accountHead77Backend) {
			b.proof.headID[31] ^= 1
			b.read = func([]byte) (*core.Account, error) { return nil, db.ErrNotFound }
		}, -32005, 502, codes.DataLoss, rejected},
		{"not-found-without-evidence", func(b *accountHead77Backend) {
			b.proof.header = nil
			b.read = func([]byte) (*core.Account, error) { return nil, db.ErrNotFound }
		}, -32603, 500, codes.Internal, "could not read selected local account"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := New(cfg, slog.Default())
			b := newAccountHead77(t, raw, 123)
			c.alter(b)
			s.SetBackend(b)
			assertAccountHead77(t, s, b, c.code, c.http, c.grpc, c.message, nil, "")
			b.proof, b.read = cleanPriceSnapshot76(t, raw), balance49Account(123)
			want := &core.Account{Address: nile45Bytes(t, balance49Native), Balance: 123}
			assertAccountHead77(t, s, b, 0, 200, codes.OK, "", want, "0x7b")
		})
	}
}

func TestNileAccountSameHeadErrorsAndBinding77(t *testing.T) {
	cfg, _ := nile44(t)
	raw := firstHistoricalHead63(t).GetBlockHeader().GetRawData()
	addr := nile45Bytes(t, balance49Native)
	for _, c := range []struct {
		name    string
		read    func([]byte) (*core.Account, error)
		code    int
		http    int
		grpc    codes.Code
		message string
	}{
		{"valid-absence", func([]byte) (*core.Account, error) { return nil, db.ErrNotFound }, -32603, 404, codes.NotFound, "account not found"},
		{"valid-view-read-error", func([]byte) (*core.Account, error) { return nil, errors.New("private record failure") }, -32603, 500, codes.Internal, "could not read selected local account"},
		{"wrong-address-input-reused", func(in []byte) (*core.Account, error) {
			in[20] ^= 1
			return &core.Account{Address: in, Balance: 123}, nil
		}, -32011, 502, codes.DataLoss, "local account does not match requested address"},
		{"negative-balance", balance49Account(-1), -32012, 502, codes.DataLoss, "invalid local account balance"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := New(cfg, slog.Default())
			b := newAccountHead77(t, raw, 123)
			b.read = c.read
			s.SetBackend(b)
			assertAccountHead77(t, s, b, c.code, c.http, c.grpc, c.message, nil, "")
			if !bytes.Equal(addr, nile45Bytes(t, balance49Native)) {
				t.Fatal("backend changed the caller's address")
			}
		})
	}
	t.Run("same-source-after-rebind", func(t *testing.T) {
		s := New(cfg, slog.Default())
		b, other := newAccountHead77(t, raw, 123), newAccountHead77(t, raw, 124)
		b.beforeReturn = func() { s.SetBackend(other); s.SetBackend(b) }
		s.SetBackend(b)
		assertAccountHead77(t, s, b, -32001, 503, codes.Unavailable, "node state source changed during account lookup", nil, "")
		if other.headReads+other.otherCalls+len(other.lookupIDs) != 0 {
			t.Fatal("consulted a replacement source")
		}
		b.beforeReturn = nil
		b.read = balance49Account(0)
		assertAccountHead77(t, s, b, 0, 200, codes.OK, "", &core.Account{Address: addr}, "0x0")
	})
}
