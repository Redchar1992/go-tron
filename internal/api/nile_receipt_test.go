package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type receipt48Backend struct {
	row        *core.TransactionInfo
	err        error
	onLookup   func([]byte)
	lookupIDs  []string
	otherCalls int
}

func (b *receipt48Backend) HeadBlock() *core.Block {
	b.otherCalls++
	return nil
}

func (b *receipt48Backend) Account([]byte) (*core.Account, error) {
	b.otherCalls++
	return nil, errors.New("not an account inquiry")
}

func (b *receipt48Backend) TransactionByID([]byte) (*core.Transaction, *core.Block, error) {
	b.otherCalls++
	return nil, nil, errors.New("not a transaction inquiry")
}

func (b *receipt48Backend) TransactionInfoByID(id []byte) (*core.TransactionInfo, error) {
	b.lookupIDs = append(b.lookupIDs, hex.EncodeToString(id))
	if b.onLookup != nil {
		b.onLookup(id)
	}
	return b.row, b.err
}

func receipt48Row() *core.TransactionInfo {
	return &core.TransactionInfo{
		Id: bytes.Repeat([]byte{0x07}, 32), BlockNumber: 73819931, BlockTimeStamp: 1798011552000,
		Receipt: &core.ResourceReceipt{Result: core.Transaction_Result_SUCCESS, EnergyUsageTotal: 22},
	}
}

func receipt48Param(id []byte) string { return "[\"0x" + hex.EncodeToString(id) + "\"]" }

func TestNileRPCReceiptOriginal(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	b := &receipt48Backend{}
	s.SetBackend(b)
	request := bytes.Repeat([]byte{0x07}, 32)
	params := receipt48Param(request)
	for _, tc := range []struct {
		name, want string
		edit       func(*core.TransactionInfo) *core.TransactionInfo
	}{
		{"ok", "0x1", nil},
		{"nil", "", func(*core.TransactionInfo) *core.TransactionInfo { return nil }},
		{"manager-no-ret", "", func(r *core.TransactionInfo) *core.TransactionInfo { r.Receipt = nil; return r }},
		{"id-diff", "", func(r *core.TransactionInfo) *core.TransactionInfo { r.Id = bytes.Repeat([]byte{0x08}, 32); return r }},
		{"revert-conflict", "", func(r *core.TransactionInfo) *core.TransactionInfo {
			r.Receipt.Result = core.Transaction_Result_REVERT
			return r
		}},
		{"unknown", "", func(r *core.TransactionInfo) *core.TransactionInfo { r.Result = core.TransactionInfoCode(81); return r }},
		{"failed", "0x0", func(r *core.TransactionInfo) *core.TransactionInfo {
			r.Result = core.TransactionInfo_FAILED
			r.Receipt.Result = core.Transaction_Result_REVERT
			return r
		}},
		{"restored", "0x1", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b.row = receipt48Row()
			if tc.edit != nil {
				b.row = tc.edit(b.row)
			}
			n := len(b.lookupIDs)
			rep := rpc44(t, s, "8", "eth_getTransactionReceipt", params)
			calls := b.lookupIDs[n:]
			t.Logf("original case=%s method=eth_getTransactionReceipt reader=TransactionInfoByID calls=%d other=%d", tc.name, len(calls), b.otherCalls)
			if len(calls) != 1 || calls[0] != hex.EncodeToString(request) || b.otherCalls != 0 {
				t.Fatalf("unexpected read path: %v", calls)
			}
			if tc.want == "" {
				if rep.Error == nil || rep.Result != nil {
					t.Errorf("unproven receipt was reported as a result: %s", rep.Result)
				}
				return
			}
			var data struct{ TransactionHash, Status string }
			if rep.Error != nil || json.Unmarshal(rep.Result, &data) != nil || data.Status != tc.want ||
				data.TransactionHash != "0x"+hex.EncodeToString(request) {
				t.Errorf("wanted matched transaction status %s, got %s %v", tc.want, rep.Result, rep.Error)
			}
		})
	}
}

func read48(t *testing.T, s *Server, b *receipt48Backend, label, params, id string, wantCalls int) rpc44Reply {
	t.Helper()
	n := len(b.lookupIDs)
	resp := rpc44(t, s, "\"receipt\"", "eth_getTransactionReceipt", params)
	ids := b.lookupIDs[n:]
	t.Logf("matrix case=%s method=eth_getTransactionReceipt reader=TransactionInfoByID calls=%d other=%d", label, len(ids), b.otherCalls)
	if len(ids) != wantCalls || (wantCalls == 1 && ids[0] != id) || b.otherCalls != 0 {
		t.Fatalf("wrong bound lookup: ids=%v other=%d", ids, b.otherCalls)
	}
	return resp
}

func statusOnly48(t *testing.T, reply rpc44Reply, id, outcome string) {
	t.Helper()
	var fields map[string]string
	if reply.Error != nil || json.Unmarshal(reply.Result, &fields) != nil || len(fields) != 3 ||
		fields["status"] != outcome || fields["transactionHash"] != "0x"+id || fields["blockNumber"] != "0x466671b" {
		t.Fatalf("expected only transaction id, block number and proved outcome: %s %+v", reply.Result, reply.Error)
	}
}

func TestNileRPCReceiptExplicitOutcomeWithoutAccounting(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	row := receipt48Row()
	// The Manager-shaped receipt carries the explicit ret, not energy or a full bill.
	row.Receipt = &core.ResourceReceipt{Result: core.Transaction_Result_SUCCESS}
	b := &receipt48Backend{row: row}
	s.SetBackend(b)
	params, id := receipt48Param(row.Id), hex.EncodeToString(row.Id)
	statusOnly48(t, read48(t, s, b, "ret-only-success", params, id, 1), id, "0x1")
	row.Receipt.EnergyUsageTotal = 22 // per-transaction, not substantiated cumulative usage
	row.Fee = 14
	statusOnly48(t, read48(t, s, b, "non-cumulative-synthetic-fields", params, id, 1), id, "0x1")
	row.Receipt = &core.ResourceReceipt{Result: core.Transaction_Result_OUT_OF_ENERGY}
	row.Result = core.TransactionInfo_FAILED
	statusOnly48(t, read48(t, s, b, "explicit-out-of-energy", params, id, 1), id, "0x0")
}

func TestNileRPCReceiptRejectsInsufficientOrContradictoryEvidence(t *testing.T) {
	cfg, _ := nile44(t)
	for _, c := range []struct {
		name    string
		edit    func(*core.TransactionInfo)
		code    int
		message string
	}{
		{"default-execution", func(r *core.TransactionInfo) { r.Receipt = &core.ResourceReceipt{} }, -32007, "explicit transaction execution result is unavailable"},
		{"bare-failed-aggregate", func(r *core.TransactionInfo) { r.Receipt = nil; r.Result = core.TransactionInfo_FAILED }, -32007, "explicit transaction execution result is unavailable"},
		{"unknown-execution", func(r *core.TransactionInfo) {
			r.Receipt.Result = core.Transaction_Result_UNKNOWN
			r.Result = core.TransactionInfo_FAILED
		}, -32008, "transaction receipt outcome is unknown"},
		{"out-of-range-execution", func(r *core.TransactionInfo) { r.Receipt.Result = core.Transaction_ResultContractResult(88) }, -32008, "transaction receipt outcome is unknown"},
		{"out-of-range-aggregate", func(r *core.TransactionInfo) { r.Result = core.TransactionInfoCode(81) }, -32008, "transaction receipt outcome is unknown"},
		{"revert-vs-success", func(r *core.TransactionInfo) { r.Receipt.Result = core.Transaction_Result_REVERT }, -32009, "transaction and execution outcomes disagree"},
		{"success-vs-failed", func(r *core.TransactionInfo) { r.Result = core.TransactionInfo_FAILED }, -32009, "transaction and execution outcomes disagree"},
		{"location-not-observed", func(r *core.TransactionInfo) { r.BlockNumber = 0 }, -32007, "transaction receipt block location is unavailable"},
		{"invalid-height", func(r *core.TransactionInfo) { r.BlockNumber = -1 }, -32009, "invalid local receipt metadata"},
		{"invalid-clock", func(r *core.TransactionInfo) { r.BlockTimeStamp = -1 }, -32009, "invalid local receipt metadata"},
		{"invalid-energy", func(r *core.TransactionInfo) { r.Receipt.EnergyUsageTotal = -1 }, -32009, "invalid local receipt metadata"},
		{"missing-returned-id", func(r *core.TransactionInfo) { r.Id = nil }, -32006, "local receipt does not match requested transaction"},
		{"wrong-returned-id", func(r *core.TransactionInfo) { r.Id[31] = 0x08 }, -32006, "local receipt does not match requested transaction"},
	} {
		t.Run(c.name, func(t *testing.T) {
			row := receipt48Row()
			params, id := receipt48Param(row.Id), hex.EncodeToString(row.Id)
			c.edit(row)
			s := New(cfg, slog.Default())
			b := &receipt48Backend{row: row}
			s.SetBackend(b)
			want44Err(t, read48(t, s, b, c.name, params, id, 1), c.code, c.message)
		})
	}
}

func TestNileRPCReceiptLookupUnavailableAndInvalid(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	row := receipt48Row()
	params, id := receipt48Param(row.Id), hex.EncodeToString(row.Id)
	b := &receipt48Backend{row: row, err: errors.New("private receipt storage error")}
	s.SetBackend(b)
	want44Err(t, read48(t, s, b, "opaque-reader-error", params, id, 1), -32603, "could not read selected local receipt")
	b.row, b.err = nil, nil
	want44Err(t, read48(t, s, b, "nil-from-reader", params, id, 1), -32001, "selected local receipt is unavailable")
	for _, c := range []struct{ name, params, message string }{
		{"missing-parameter", "[]", "invalid params: missing transaction hash"},
		{"wrong-parameter-type", "[42]", "invalid params: transaction hash must be a string"},
		{"short-id", "[\"0x07\"]", "invalid params: transaction hash: want 32-byte hex"},
	} {
		want44Err(t, read48(t, s, b, c.name, c.params, id, 0), -32602, c.message)
	}
	s.SetBackend(nil)
	want44Err(t, read48(t, s, b, "no-backend", params, id, 0), -32001, "selected local receipt is unavailable")
	cfg.ChainID = "0x2b6653dc"
	s.SetBackend(b)
	want44Err(t, read48(t, s, b, "mixed-config", params, id, 0), -32003, "invalid chain identity configuration")
}

func TestNileRPCReceiptShieldsSelectorAndSource(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	valid := receipt48Row()
	params, id := receipt48Param(valid.Id), hex.EncodeToString(valid.Id)
	wrong := receipt48Row()
	wrong.Id[31] = 0x08
	mutating := &receipt48Backend{row: wrong, onLookup: func(h []byte) { h[31] = 0x08 }}
	s.SetBackend(mutating)
	want44Err(t, read48(t, s, mutating, "backend-mutated-request", params, id, 1), -32006, "local receipt does not match requested transaction")
	good := &receipt48Backend{row: valid}
	s.SetBackend(good)
	statusOnly48(t, read48(t, s, good, "before-rebind", params, id, 1), id, "0x1")
	other := &receipt48Backend{row: wrong}
	stale := &receipt48Backend{row: valid, onLookup: func([]byte) { s.SetBackend(other) }}
	s.SetBackend(stale)
	want44Err(t, read48(t, s, stale, "rebound-in-lookup", params, id, 1), -32001, "node state source changed during receipt lookup")
	want44Err(t, read48(t, s, other, "new-backend-wrong-id", params, id, 1), -32006, "local receipt does not match requested transaction")
	s.SetBackend(good)
	statusOnly48(t, read48(t, s, good, "recovered-same-instance", params, id, 1), id, "0x1")
}

func TestNileRPCReceiptLegacyProjectionUnchanged(t *testing.T) {
	s := New(config.Default(), slog.Default())
	row := receipt48Row()
	params, id := receipt48Param(row.Id), hex.EncodeToString(row.Id)
	b := &receipt48Backend{row: row}
	s.SetBackend(b)
	rep := read48(t, s, b, "legacy-existing-fields", params, id, 1)
	var fields map[string]string
	if rep.Error != nil || json.Unmarshal(rep.Result, &fields) != nil || len(fields) != 4 ||
		fields["transactionHash"] != "0x"+id || fields["cumulativeGasUsed"] != "0x16" ||
		fields["blockNumber"] != "0x466671b" || fields["status"] != "0x1" {
		t.Fatalf("legacy projection changed: %s %+v", rep.Result, rep.Error)
	}
	b.err = errors.New("legacy control read error")
	rep = read48(t, s, b, "legacy-read-error", params, id, 1)
	if rep.Error != nil || string(rep.Result) != "null" {
		t.Fatalf("legacy read-error shape changed: %s %+v", rep.Result, rep.Error)
	}
}
