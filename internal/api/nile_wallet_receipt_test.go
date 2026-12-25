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

type nativeReceiptReply51 struct {
	httpCode    int
	body        string
	json, grpc  *core.TransactionInfo
	grpcCode    codes.Code
	grpcMessage string
}

func queryReceipt51(t *testing.T, s *Server, id []byte, before ...func()) nativeReceiptReply51 {
	t.Helper()
	if len(before) != 0 {
		before[0]()
	}
	w := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet,
		"/wallet/gettransactioninfobyid?value="+hex.EncodeToString(id), nil))
	reply := nativeReceiptReply51{httpCode: w.Code, body: w.Body.String()}
	if w.Code == 200 {
		reply.json = new(core.TransactionInfo)
		if err := protojson.Unmarshal(w.Body.Bytes(), reply.json); err != nil {
			t.Fatalf("native JSON: %v", err)
		}
	}
	if len(before) != 0 {
		before[0]()
	}
	res, err := grpcDesc46(t, walletGRPCServiceDesc, "GetTransactionInfoById").Handler(&walletGRPCServer{api: s}, t.Context(), func(dst any) error {
		dst.(*apiProto.BytesMessage).Value = bytes.Clone(id)
		return nil
	}, nil)
	reply.grpc, _ = res.(*core.TransactionInfo)
	reply.grpcCode = status.Code(err)
	reply.grpcMessage = status.Convert(err).Message()
	return reply
}

func receiptSummary51(a *core.TransactionInfo) string {
	if a == nil {
		return "none"
	}
	return fmt.Sprintf("%x:%d:%d:%s:%s", a.GetId(), a.GetBlockNumber(), a.GetBlockTimeStamp(), a.GetResult(), a.GetReceipt().GetResult())
}

func TestNileWalletReceiptOriginal(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	b := &receipt48Backend{}
	s.SetBackend(b)
	id := bytes.Repeat([]byte{0x07}, 32)
	for _, c := range []struct {
		name     string
		httpCode int
		code     codes.Code
		rpcCode  int
	}{
		{"ok", 200, codes.OK, 0},
		{"other", 502, codes.DataLoss, -32006},
		{"missing-rc", 503, codes.Unavailable, -32007},
		{"unknown", 502, codes.DataLoss, -32008},
		{"conflict", 502, codes.DataLoss, -32009},
		{"negative-fee", 502, codes.DataLoss, -32009},
		{"nil", 503, codes.Unavailable, -32001},
		{"read-failed", 500, codes.Internal, -32603},
		{"explicit-absence", 404, codes.NotFound, -32603},
		{"real-revert", 200, codes.OK, 0},
		{"restored", 200, codes.OK, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			b.row, b.err = receipt48Row(), nil
			switch c.name {
			case "other":
				b.row.Id[31]++
			case "missing-rc":
				b.row.Receipt = nil
			case "unknown":
				b.row.Result = core.TransactionInfoCode(81)
			case "conflict":
				b.row.Receipt.Result = core.Transaction_Result_REVERT
			case "negative-fee":
				b.row.Fee = -1
			case "nil":
				b.row = nil
			case "read-failed":
				b.row = nil
				b.err = errors.New("private receipt storage detail")
			case "explicit-absence":
				b.row = nil
				b.err = db.ErrNotFound
			case "real-revert":
				b.row.Result = core.TransactionInfo_FAILED
				b.row.Receipt.Result = core.Transaction_Result_REVERT
			}
			n := len(b.lookupIDs)
			got := queryReceipt51(t, s, id)
			q := rpc44(t, s, "8", "eth_getTransactionReceipt", receipt48Param(id))
			t.Logf("original case=%s http=%d json=%s grpc=%s protobuf=%s rpcError=%t calls=%d other=%d body=%s",
				c.name, got.httpCode, receiptSummary51(got.json), got.grpcCode, receiptSummary51(got.grpc), q.Error != nil, len(b.lookupIDs)-n, b.otherCalls, got.body)
			if got.httpCode != c.httpCode || got.grpcCode != c.code {
				t.Errorf("want HTTP %d and gRPC %s", c.httpCode, c.code)
			}
			if c.code == codes.OK {
				if !proto.Equal(got.json, b.row) || !proto.Equal(got.grpc, b.row) {
					t.Errorf("native receipt changed")
				}
				outcome := "0x1"
				if c.name == "real-revert" {
					outcome = "0x0"
				}
				statusOnly48(t, q, hex.EncodeToString(id), outcome)
			} else if got.json != nil || got.grpc != nil {
				t.Errorf("invalid read returned receipt")
			}
			if c.rpcCode != 0 && (q.Error == nil || q.Result != nil || q.Error.Code != c.rpcCode) {
				t.Errorf("changed G48 statement: %s %+v", q.Result, q.Error)
			}
			if len(b.lookupIDs[n:]) != 3 || b.otherCalls != 0 {
				t.Fatalf("wrong number of target reads")
			}
			for _, lookup := range b.lookupIDs[n:] {
				if lookup != hex.EncodeToString(id) {
					t.Fatalf("wrong target %s", lookup)
				}
			}
		})
	}
}

func assertReceipt51(t *testing.T, got nativeReceiptReply51, httpCode int, grpcCode codes.Code, message string, want *core.TransactionInfo) {
	t.Helper()
	t.Logf("native http=%d body=%s grpc=%s message=%q protobuf=%s",
		got.httpCode, got.body, got.grpcCode, got.grpcMessage, receiptSummary51(got.grpc))
	if got.httpCode != httpCode || got.grpcCode != grpcCode {
		t.Fatalf("want HTTP %d and gRPC %s", httpCode, grpcCode)
	}
	if want != nil {
		if !proto.Equal(got.json, want) || !proto.Equal(got.grpc, want) {
			t.Fatal("native receipt did not preserve the input protobuf")
		}
		return
	}
	var body map[string]string
	if got.json != nil || got.grpc != nil || json.Unmarshal([]byte(got.body), &body) != nil ||
		len(body) != 1 || body["Error"] != message || got.grpcMessage != message {
		t.Fatal("wanted only the stable public diagnostic, without a receipt or internal details")
	}
}

func assertReceiptCalls51(t *testing.T, b *receipt48Backend, id []byte, want int) {
	t.Helper()
	t.Logf("reads=%d other=%d target=%x", len(b.lookupIDs), b.otherCalls, id)
	if len(b.lookupIDs) != want || b.otherCalls != 0 {
		t.Fatalf("wanted %d receipt reads and no fallback", want)
	}
	for _, lookup := range b.lookupIDs {
		if lookup != hex.EncodeToString(id) {
			t.Fatalf("wrong target %s", lookup)
		}
	}
}

func TestNileWalletReceiptEvidenceAndErrorKinds(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	id := bytes.Repeat([]byte{0x07}, 32)
	for _, c := range []struct {
		name, message string
		http          int
		grpc          codes.Code
		err           error
		omit          bool
		edit          func(*core.TransactionInfo)
	}{
		{"default-execution", "explicit transaction execution result is unavailable", 503, codes.Unavailable, nil, false,
			func(r *core.TransactionInfo) { r.Receipt.Result = core.Transaction_Result_DEFAULT }},
		{"failed-without-execution", "explicit transaction execution result is unavailable", 503, codes.Unavailable, nil, false,
			func(r *core.TransactionInfo) { r.Result = core.TransactionInfo_FAILED; r.Receipt = nil }},
		{"unknown-execution", "transaction receipt outcome is unknown", 502, codes.DataLoss, nil, false,
			func(r *core.TransactionInfo) { r.Receipt.Result = core.Transaction_Result_UNKNOWN }},
		{"unrecognized-execution", "transaction receipt outcome is unknown", 502, codes.DataLoss, nil, false,
			func(r *core.TransactionInfo) { r.Receipt.Result = core.Transaction_ResultContractResult(99) }},
		{"failed-with-success", "transaction and execution outcomes disagree", 502, codes.DataLoss, nil, false,
			func(r *core.TransactionInfo) { r.Result = core.TransactionInfo_FAILED }},
		{"no-location", "transaction receipt block location is unavailable", 503, codes.Unavailable, nil, false,
			func(r *core.TransactionInfo) { r.BlockNumber = 0 }},
		{"negative-height", "invalid local receipt metadata", 502, codes.DataLoss, nil, false,
			func(r *core.TransactionInfo) { r.BlockNumber = -1 }},
		{"negative-time", "invalid local receipt metadata", 502, codes.DataLoss, nil, false,
			func(r *core.TransactionInfo) { r.BlockTimeStamp = -1 }},
		{"negative-counter", "invalid local receipt metadata", 502, codes.DataLoss, nil, false,
			func(r *core.TransactionInfo) { r.Receipt.EnergyPenaltyTotal = -1 }},
		{"wrapped-not-found", "transaction info not found", 404, codes.NotFound, fmt.Errorf("private lookup: %w", db.ErrNotFound), true, nil},
		{"lookalike-not-found", "could not read selected local receipt", 500, codes.Internal, errors.New(db.ErrNotFound.Error()), true, nil},
		{"mixed-absence-and-fault", "could not read selected local receipt", 500, codes.Internal,
			errors.Join(db.ErrNotFound, io.ErrUnexpectedEOF), true, nil},
		{"opaque-manager-style-error", "could not read selected local receipt", 500, codes.Internal,
			fmt.Errorf("manager: transaction %x not retained", id), true, nil},
		{"closed", "selected local receipt is unavailable", 503, codes.Unavailable, fmt.Errorf("private lookup: %w", db.ErrClosed), true, nil},
		{"capsule-with-absence", "conflicting local receipt read result", 502, codes.DataLoss, db.ErrNotFound, false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &receipt48Backend{err: c.err}
			if !c.omit {
				b.row = receipt48Row()
				if c.edit != nil {
					c.edit(b.row)
				}
			}
			s.SetBackend(b)
			assertReceipt51(t, queryReceipt51(t, s, id), c.http, c.grpc, c.message, nil)
			assertReceiptCalls51(t, b, id, 2)
		})
	}
}

func TestNileWalletReceiptSelectors(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	t.Run("length", func(t *testing.T) {
		for _, id := range [][]byte{nil, {7}, bytes.Repeat([]byte{7}, 33)} {
			b := &receipt48Backend{row: receipt48Row()}
			s.SetBackend(b)
			assertReceipt51(t, queryReceipt51(t, s, id), 400, codes.InvalidArgument, "transaction id must be 32 bytes", nil)
			assertReceiptCalls51(t, b, id, 0)
		}
	})
	t.Run("buffer-reuse", func(t *testing.T) {
		id := bytes.Repeat([]byte{0x07}, 32)
		b := &receipt48Backend{row: receipt48Row()}
		b.onLookup = func(lookup []byte) {
			lookup[31]++
			b.row.Id = lookup // Echo the overwritten buffer as the result.
		}
		s.SetBackend(b)
		assertReceipt51(t, queryReceipt51(t, s, id), 502, codes.DataLoss, "local receipt does not match requested transaction", nil)
		rep := rpc44(t, s, "8", "eth_getTransactionReceipt", receipt48Param(id))
		if rep.Error == nil || rep.Error.Code != -32006 || rep.Result != nil {
			t.Fatalf("G48 must also reject the overwritten lookup key")
		}
		assertReceiptCalls51(t, b, id, 3)
	})
}

func TestNileWalletReceiptConfigurationAndLegacy(t *testing.T) {
	id := bytes.Repeat([]byte{0x07}, 32)
	for _, name := range []string{"mismatched-profile", "copied-genesis", "unbound-source", "no-receipt-reader", "legacy"} {
		t.Run(name, func(t *testing.T) {
			cfg, _ := nile44(t)
			b := &receipt48Backend{row: receipt48Row()}
			acct := &headOnly46{}
			var backend Backend = b
			code, grpcCode, message := 503, codes.Unavailable, "invalid chain identity configuration"
			switch name {
			case "mismatched-profile":
				cfg.ChainID = "0x2b6653dc"
			case "copied-genesis":
				cfg.Network, cfg.ChainID, cfg.Net.P2PVersion = "", "", 0
			case "unbound-source":
				backend, message = nil, "transaction lookup is not available"
			case "no-receipt-reader":
				backend, message = acct, "transaction lookup is not available"
			case "legacy":
				cfg = config.Default()
				b.row.Receipt = nil // No strict result rule in legacy mode.
			}
			s := New(cfg, slog.Default())
			s.SetBackend(backend)
			if name == "legacy" {
				assertReceipt51(t, queryReceipt51(t, s, id), 200, codes.OK, "", b.row)
				b.row, b.err = nil, errors.New("private legacy read error")
				assertReceipt51(t, queryReceipt51(t, s, id), 404, codes.NotFound, "transaction info not found", nil)
				assertReceiptCalls51(t, b, id, 4)
			} else {
				assertReceipt51(t, queryReceipt51(t, s, id), code, grpcCode, message, nil)
				assertReceiptCalls51(t, b, id, 0)
			}
			if acct.headReads != 0 || acct.acctReads != 0 {
				t.Fatal("unavailable receipt attempted a different read")
			}
		})
	}
}

func TestNileWalletReceiptRebindAndRecover(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	id := bytes.Repeat([]byte{0x07}, 32)
	good := &receipt48Backend{row: receipt48Row()}
	good.row.Result, good.row.Receipt.Result = core.TransactionInfo_FAILED, core.Transaction_Result_REVERT
	good.row.BlockTimeStamp += 875 // Retain millisecond precision in both native protocols.
	good.row.Fee, good.row.Receipt.EnergyFee = 818, 812
	for _, name := range []string{"stale-valid-result", "stale-explicit-absence"} {
		t.Run(name, func(t *testing.T) {
			stale := &receipt48Backend{row: receipt48Row(), onLookup: func([]byte) { s.SetBackend(good) }}
			if name == "stale-explicit-absence" {
				stale.row, stale.err = nil, db.ErrNotFound
			}
			assertReceipt51(t, queryReceipt51(t, s, id, func() { s.SetBackend(stale) }), 503, codes.Unavailable,
				"node state source changed during receipt lookup", nil)
			assertReceiptCalls51(t, stale, id, 2)
			assertReceiptCalls51(t, good, id, 0)
		})
	}
	assertReceipt51(t, queryReceipt51(t, s, id), 200, codes.OK, "", good.row)
	statusOnly48(t, rpc44(t, s, "8", "eth_getTransactionReceipt", receipt48Param(id)), hex.EncodeToString(id), "0x0")
	assertReceiptCalls51(t, good, id, 3)
}

func TestNileWalletReceiptSolidityGuardUnchanged(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	b := &receipt48Backend{row: receipt48Row()}
	s.SetBackend(b)
	var path string
	id := bytes.Repeat([]byte{0x07}, 32)
	reply, err := grpcDesc46(t, walletSolidityGRPCServiceDesc, "GetTransactionInfoById").Handler(&walletGRPCServer{api: s}, t.Context(), func(dst any) error {
		dst.(*apiProto.BytesMessage).Value = bytes.Clone(id)
		return nil
	}, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		path = info.FullMethod
		return next(ctx, req)
	})
	t.Logf("solid path=%s code=%s has-result=%t", path, status.Code(err), reply != nil)
	if path != "/protocol.WalletSolidity/GetTransactionInfoById" || reply != nil || status.Code(err) != codes.Unavailable {
		t.Fatal("WalletSolidity exposed non-solid data or the wrong method")
	}
	assertReceiptCalls51(t, b, id, 0)
}
