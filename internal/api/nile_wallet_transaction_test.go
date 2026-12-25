package api

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type txWallet54Reply struct {
	http            int
	code            codes.Code
	body, message   string
	protoHTTP, grpc *core.Transaction
}

func queryTxWallet54(t *testing.T, s *Server, id []byte, before func()) txWallet54Reply {
	t.Helper()
	if before != nil {
		before()
	}
	r := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest(http.MethodGet,
		"/wallet/gettransactionbyid?value=0x"+hex.EncodeToString(id), nil))
	got := txWallet54Reply{http: r.Code, body: r.Body.String()}
	if r.Code == http.StatusOK {
		got.protoHTTP = new(core.Transaction)
		if err := protojson.Unmarshal(r.Body.Bytes(), got.protoHTTP); err != nil {
			t.Fatalf("invalid HTTP success protobuf: %v", err)
		}
	}
	if before != nil {
		before()
	}
	res, err := grpcDesc46(t, walletGRPCServiceDesc, "GetTransactionById").Handler(&walletGRPCServer{api: s}, t.Context(), func(dst any) error {
		dst.(*apiProto.BytesMessage).Value = bytes.Clone(id)
		return nil
	}, nil)
	got.grpc, _ = res.(*core.Transaction)
	got.code, got.message = status.Code(err), status.Convert(err).Message()
	return got
}

func txWallet54ID(t *testing.T, tx *core.Transaction) string {
	t.Helper()
	if tx.GetRawData() == nil {
		return "none"
	}
	return hex.EncodeToString(target53(t, tx))
}

func assertTxWallet54(t *testing.T, got txWallet54Reply, httpCode int, grpcCode codes.Code, message string, tx *core.Transaction) {
	t.Helper()
	t.Logf("HTTP=%d httpID=%s gRPC=%s grpcID=%s message=%q body=%s",
		got.http, txWallet54ID(t, got.protoHTTP), got.code, txWallet54ID(t, got.grpc), got.message, bytes.TrimSpace([]byte(got.body)))
	if got.http != httpCode || got.code != grpcCode {
		t.Errorf("wanted HTTP %d and gRPC %s", httpCode, grpcCode)
	}
	if tx != nil {
		if !proto.Equal(got.protoHTTP, tx) || !proto.Equal(got.grpc, tx) {
			t.Error("success must preserve the complete transaction")
		}
		return
	}
	var public map[string]string
	if got.protoHTTP != nil || got.grpc != nil || json.Unmarshal([]byte(got.body), &public) != nil ||
		len(public) != 1 || public["Error"] != message || got.message != message {
		t.Error("error should return only the expected public message, no transaction")
	}
}

func TestNileWalletTransactionOriginal(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, message string
		http          int
		grpc          codes.Code
	}{
		{"second", "", 200, codes.OK},
		{"different-row", "local transaction or block conflicts with lookup", 502, codes.DataLoss},
		{"absent-in-block", "local transaction or block conflicts with lookup", 502, codes.DataLoss},
		{"duplicate", "local transaction or block conflicts with lookup", 502, codes.DataLoss},
		{"different-full-data", "local transaction or block conflicts with lookup", 502, codes.DataLoss},
		{"wrong-root", "local transaction or block conflicts with lookup", 502, codes.DataLoss},
		{"missing", "transaction not found", 404, codes.NotFound},
		{"read-fault", "could not read selected local transaction", 500, codes.Internal},
		{"restored-first", "", 200, codes.OK},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := positiveTxBackend53(t, zero)
			id := target53(t, b.row)
			switch c.name {
			case "different-row":
				b.row = b.containing.Transactions[0]
			case "absent-in-block":
				b.containing = newTxBlock53(t, []*core.Transaction{b.containing.Transactions[0]})
			case "duplicate":
				b.containing = newTxBlock53(t, []*core.Transaction{b.row, b.row})
			case "different-full-data":
				b.row.Ret[0].Fee++
			case "wrong-root":
				b.containing.BlockHeader.RawData.TxTrieRoot[31] ^= 1
			case "missing":
				b.row, b.containing, b.err = nil, nil, fmt.Errorf("private index info: %w", db.ErrNotFound)
			case "read-fault":
				b.row, b.containing, b.err = nil, nil, errors.New("private lookup fault")
			case "restored-first":
				b.containing = newTxBlock53(t, []*core.Transaction{b.row, b.containing.Transactions[0]})
			}
			s.SetBackend(b)
			got := queryTxWallet54(t, s, id, nil)
			t.Logf("case=%s requested=%x http=%d grpc=%s httpObject=%t grpcObject=%t httpID=%s grpcID=%s reads=%d head=%d zero=%d other=%d",
				c.name, id, got.http, got.code, got.protoHTTP != nil, got.grpc != nil, txWallet54ID(t, got.protoHTTP), txWallet54ID(t, got.grpc),
				len(b.targets), b.heads, b.zeros, b.other)
			var want *core.Transaction
			if c.http == 200 {
				want = b.row
			}
			assertTxWallet54(t, got, c.http, c.grpc, c.message, want)
			callsTx53(t, b, id, 2, 0, 0)
		})
	}
}

func TestNileWalletTransactionInsufficientEvidence(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, message string
		http          int
		grpc          codes.Code
		edit          func(*txHash53Backend)
	}{
		{"nil", "selected local transaction or block is unavailable", 503, codes.Unavailable,
			func(b *txHash53Backend) { b.row, b.containing = nil, nil }},
		{"missing-block", "selected local transaction or block is unavailable", 503, codes.Unavailable,
			func(b *txHash53Backend) { b.containing = nil }},
		{"missing-raw-data", "invalid local transaction data", 502, codes.DataLoss,
			func(b *txHash53Backend) { b.row.RawData = nil }},
		{"bad-header", "invalid local block header", 502, codes.DataLoss,
			func(b *txHash53Backend) { b.containing.BlockHeader.RawData.Timestamp = -1 }},
		{"wrong-height-one-parent", "local block does not match the Nile genesis identity", 502, codes.DataLoss,
			func(b *txHash53Backend) { b.containing.BlockHeader.RawData.Number = 1 }},
		{"unencodable-row", "invalid local transaction data", 502, codes.DataLoss,
			func(b *txHash53Backend) { b.row.Ret[0].AssetIssueID = string([]byte{0xff}) }},
		{"ambiguous-root", "original transaction bytes are needed to verify this block root", 503, codes.Unavailable,
			func(b *txHash53Backend) {
				b.containing.Transactions[0].Ret = []*core.Transaction_Result{{CancelUnfreezeV2Amount: map[string]int64{"A": 3, "B": 7}}}
				b.containing.BlockHeader.RawData.TxTrieRoot = root53(t, b.containing.Transactions)
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := positiveTxBackend53(t, zero)
			id := target53(t, b.row)
			c.edit(b)
			s.SetBackend(b)
			assertTxWallet54(t, queryTxWallet54(t, s, id, nil), c.http, c.grpc, c.message, nil)
			callsTx53(t, b, id, 2, 0, 0)
		})
	}
}

func TestNileWalletTransactionErrorKinds(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, message string
		http          int
		grpc          codes.Code
		err           error
		keep          bool
	}{
		{"manager-style", "could not read selected local transaction", 500, codes.Internal,
			errors.New("manager: transaction not retained"), false},
		{"matching-text", "could not read selected local transaction", 500, codes.Internal,
			errors.New(db.ErrNotFound.Error()), false},
		{"joined-fault", "could not read selected local transaction", 500, codes.Internal,
			errors.Join(db.ErrNotFound, io.ErrUnexpectedEOF), false},
		{"closed", "selected local transaction or block is unavailable", 503, codes.Unavailable,
			fmt.Errorf("private store: %w", db.ErrClosed), false},
		{"absence-with-objects", "local transaction or block conflicts with lookup", 502, codes.DataLoss,
			db.ErrNotFound, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := positiveTxBackend53(t, zero)
			id := target53(t, b.row)
			if !c.keep {
				b.row, b.containing = nil, nil
			}
			b.err = c.err
			s.SetBackend(b)
			assertTxWallet54(t, queryTxWallet54(t, s, id, nil), c.http, c.grpc, c.message, nil)
			callsTx53(t, b, id, 2, 0, 0)
		})
	}
}

func TestNileWalletTransactionSelectorProfileAndLegacy(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	b := positiveTxBackend53(t, zero)
	id := target53(t, b.row)
	s.SetBackend(b)
	t.Run("length", func(t *testing.T) {
		for _, bad := range [][]byte{nil, {7}, bytes.Repeat([]byte{7}, 33)} {
			assertTxWallet54(t, queryTxWallet54(t, s, bad, nil), 400, codes.InvalidArgument, "transaction id must be 32 bytes", nil)
		}
		callsTx53(t, b, id, 0, 0, 0)
	})
	t.Run("bad-profile", func(t *testing.T) {
		badCfg, _ := nile44(t)
		badCfg.ChainID = "0x2b6653dc"
		bad := New(badCfg, slog.Default())
		bad.SetBackend(b)
		assertTxWallet54(t, queryTxWallet54(t, bad, id, nil), 503, codes.Unavailable, "invalid chain identity configuration", nil)
		callsTx53(t, b, id, 0, 0, 0)
	})
	t.Run("unavailable-reader", func(t *testing.T) {
		assertTxWallet54(t, queryTxWallet54(t, New(cfg, slog.Default()), id, nil), 503, codes.Unavailable, "transaction lookup is not available", nil)
		headOnly := &headOnly46{head: b.head}
		s.SetBackend(headOnly)
		assertTxWallet54(t, queryTxWallet54(t, s, id, nil), 503, codes.Unavailable, "transaction lookup is not available", nil)
		if headOnly.headReads != 0 || headOnly.acctReads != 0 {
			t.Fatal("no alternate read path is authorized")
		}
	})
	t.Run("legacy", func(t *testing.T) {
		legacy := New(config.Default(), slog.Default())
		legacy.SetBackend(b)
		b.containing = nil // Historically the native endpoint ignored the block.
		assertTxWallet54(t, queryTxWallet54(t, legacy, id, nil), 200, codes.OK, "", b.row)
		b.row, b.err = nil, errors.New("private legacy error")
		assertTxWallet54(t, queryTxWallet54(t, legacy, id, nil), 404, codes.NotFound, "transaction not found", nil)
		callsTx53(t, b, id, 4, 0, 0)
	})
}

func TestNileWalletTransactionBufferAndRebind(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	good := positiveTxBackend53(t, zero)
	id := target53(t, good.row)
	t.Run("buffer-reuse", func(t *testing.T) {
		b := positiveTxBackend53(t, zero)
		b.row = b.containing.Transactions[0]
		other := target53(t, b.row)
		b.onRead = func(lookup []byte) { copy(lookup, other) }
		s.SetBackend(b)
		assertTxWallet54(t, queryTxWallet54(t, s, id, nil), 502, codes.DataLoss, "local transaction or block conflicts with lookup", nil)
		callsTx53(t, b, id, 2, 0, 0)
	})
	for _, name := range []string{"stale-success", "stale-absence"} {
		t.Run(name, func(t *testing.T) {
			stale := positiveTxBackend53(t, zero)
			if name == "stale-absence" {
				stale.row, stale.containing, stale.err = nil, nil, db.ErrNotFound
			}
			stale.onRead = func([]byte) { s.SetBackend(good) }
			got := queryTxWallet54(t, s, id, func() { s.SetBackend(stale) })
			assertTxWallet54(t, got, 503, codes.Unavailable, "node state source changed during transaction lookup", nil)
			callsTx53(t, stale, id, 2, 0, 0)
			callsTx53(t, good, id, 0, 0, 0)
		})
	}
	// A native success returns the queried transaction, including its failed
	// execution code. It does not manufacture a payment success.
	if good.row.GetRet()[0].GetContractRet() != core.Transaction_Result_REVERT {
		t.Fatal("expected failed-execution control")
	}
	assertTxWallet54(t, queryTxWallet54(t, s, id, nil), 200, codes.OK, "", good.row)
	callsTx53(t, good, id, 2, 0, 0)
	// The JSON-RPC endpoint still does its additional source reads and returns
	// the actual position, not the native protobuf.
	assertTx53(t, requestTx53(t, s, id), good.row, good.containing, 1)
	callsTx53(t, good, id, 3, 1, 1)
}

func TestNileWalletTransactionSolidityGuardUnchanged(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	b := positiveTxBackend53(t, zero)
	id := target53(t, b.row)
	s.SetBackend(b)
	var path string
	res, err := grpcDesc46(t, walletSolidityGRPCServiceDesc, "GetTransactionById").Handler(&walletGRPCServer{api: s}, t.Context(), func(dst any) error {
		dst.(*apiProto.BytesMessage).Value = bytes.Clone(id)
		return nil
	}, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		path = info.FullMethod
		return next(ctx, req)
	})
	t.Logf("solid path=%s code=%s has-result=%t", path, status.Code(err), res != nil)
	if path != "/protocol.WalletSolidity/GetTransactionById" || res != nil || status.Code(err) != codes.Unavailable {
		t.Fatal("missing solid view must refuse the transaction query")
	}
	callsTx53(t, b, id, 0, 0, 0)
}
