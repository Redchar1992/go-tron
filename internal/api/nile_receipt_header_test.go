package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type receiptHeader73Backend struct {
	receipt48Backend
	header      *core.BlockHeaderRaw
	snapshotIDs []string
	onSnapshot  func([]byte)
}

func (b *receiptHeader73Backend) TransactionInfoWithHeaderByID(id []byte) (*core.TransactionInfo, *core.BlockHeaderRaw, error) {
	b.snapshotIDs = append(b.snapshotIDs, hex.EncodeToString(id))
	if b.onSnapshot != nil {
		b.onSnapshot(id)
	}
	return b.row, b.header, b.err
}

func newReceiptHeader73(t *testing.T) *receiptHeader73Backend {
	t.Helper()
	raw := childBlock60(t).GetBlockHeader().GetRawData()
	info := receipt48Row()
	info.BlockNumber, info.BlockTimeStamp = raw.GetNumber(), raw.GetTimestamp()
	return &receiptHeader73Backend{receipt48Backend: receipt48Backend{row: info}, header: raw}
}

func receiptHeaderReads73(t *testing.T, b *receiptHeader73Backend, id []byte, same, old int) {
	t.Helper()
	t.Logf("same-read=%d info-only=%d other=%d", len(b.snapshotIDs), len(b.lookupIDs), b.otherCalls)
	if len(b.snapshotIDs) != same || len(b.lookupIDs) != old || b.otherCalls != 0 {
		t.Errorf("wanted same-read=%d info-only=%d and no additional lookups", same, old)
	}
	for _, trace := range [][]string{b.snapshotIDs, b.lookupIDs} {
		for _, lookup := range trace {
			if lookup != hex.EncodeToString(id) {
				t.Errorf("wrong target: %s", lookup)
			}
		}
	}
}

func assertReceiptOutcome73(t *testing.T, got rpc44Reply, info *core.TransactionInfo, outcome string) {
	t.Helper()
	var fields map[string]string
	if got.Error != nil || json.Unmarshal(got.Result, &fields) != nil || len(fields) != 3 ||
		fields["status"] != outcome || fields["transactionHash"] != "0x"+hex.EncodeToString(info.GetId()) ||
		fields["blockNumber"] != fmt.Sprintf("0x%x", info.GetBlockNumber()) {
		t.Errorf("unexpected receipt projection: result=%s err=%+v", got.Result, got.Error)
	}
}

func TestNileReceiptHeaderOriginal73(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	otherZero := proto.Clone(zero.GetBlockHeader().GetRawData()).(*core.BlockHeaderRaw)
	otherZero.Timestamp++
	otherParent := nile45Bytes(t, blockID53(t, otherZero)[2:])
	for _, c := range []struct {
		name, message string
		code          int
		edit          func(*core.BlockHeaderRaw)
	}{
		{name: "known"},
		{"other-genesis", "local block does not match the Nile genesis identity", -32002,
			func(raw *core.BlockHeaderRaw) { raw.ParentHash = otherParent }},
		{"negative-version", "invalid local block header", -32005,
			func(raw *core.BlockHeaderRaw) { raw.Version = -1 }},
		{"negative-witness", "invalid local block header", -32005,
			func(raw *core.BlockHeaderRaw) { raw.WitnessId = -1 }},
		{"wrong-address-prefix", "invalid local block header", -32005,
			func(raw *core.BlockHeaderRaw) { raw.WitnessAddress = make([]byte, 21); raw.WitnessAddress[0] = 0x42 }},
		{"short-state-root", "invalid local block header", -32005,
			func(raw *core.BlockHeaderRaw) { raw.AccountStateRoot = make([]byte, 31) }},
		{name: "restore"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newReceiptHeader73(t)
			if c.edit != nil {
				c.edit(b.header)
			}
			t.Logf("independent head=%s parent=%x", blockID53(t, b.header), b.header.GetParentHash())
			s.SetBackend(b)
			id := b.row.GetId()
			native := queryReceipt51(t, s, id)
			rpc := rpc44(t, s, "73", "eth_getTransactionReceipt", receipt48Param(id))
			t.Logf("HTTP=%d gRPC=%s native=%t rpc-result=%s rpc-error=%+v",
				native.httpCode, native.grpcCode, native.json != nil || native.grpc != nil, rpc.Result, rpc.Error)
			t.Logf("same-read=%d info-only=%d other=%d", len(b.snapshotIDs), len(b.lookupIDs), b.otherCalls)
			if len(b.snapshotIDs)+len(b.lookupIDs) != 3 || b.otherCalls != 0 {
				t.Error("expected one lookup on each surface")
			}
			if c.code != 0 {
				want44Err(t, rpc, c.code, c.message)
				assertReceipt51(t, native, 502, codes.DataLoss, c.message, nil)
				return
			}
			assertReceiptOutcome73(t, rpc, b.row, "0x1")
			assertReceipt51(t, native, 200, codes.OK, "", b.row)
		})
	}
}

func TestNileReceiptHeaderLocationAndErrors73(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, message     string
		rpcCode, httpCode int
		grpcCode          codes.Code
		edit              func(*receiptHeader73Backend)
	}{
		{"height-conflict", "local receipt location disagrees with its containing block header", -32009, 502, codes.DataLoss,
			func(b *receiptHeader73Backend) { b.row.BlockNumber++ }},
		{"millisecond-conflict", "local receipt location disagrees with its containing block header", -32009, 502, codes.DataLoss,
			func(b *receiptHeader73Backend) { b.row.BlockTimeStamp++ }},
		{"missing-advertised-header", "transaction receipt block location is unavailable", -32007, 503, codes.Unavailable,
			func(b *receiptHeader73Backend) { b.header = nil }},
		{"default-outcome-still-unavailable", "explicit transaction execution result is unavailable", -32007, 503, codes.Unavailable,
			func(b *receiptHeader73Backend) { b.row.Receipt.Result = core.Transaction_Result_DEFAULT }},
		{"opaque-read-error", "could not read selected local receipt", -32603, 500, codes.Internal,
			func(b *receiptHeader73Backend) { b.err = errors.New("private reader details") }},
		{"typed-absence", "transaction info not found", -32603, 404, codes.NotFound,
			func(b *receiptHeader73Backend) { b.row, b.header, b.err = nil, nil, db.ErrNotFound }},
		{"contradictory-absence", "conflicting local receipt read result", -32603, 502, codes.DataLoss,
			func(b *receiptHeader73Backend) { b.row, b.err = nil, db.ErrNotFound }},
		{"request-buffer-reuse", "local receipt does not match requested transaction", -32006, 502, codes.DataLoss,
			func(b *receiptHeader73Backend) {
				b.onSnapshot = func(lookup []byte) { lookup[31] ^= 1 }
				b.row.Id[31] ^= 1
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newReceiptHeader73(t)
			id := bytes.Clone(b.row.Id)
			c.edit(b)
			s.SetBackend(b)
			native := queryReceipt51(t, s, id)
			json := rpc44(t, s, "73", "eth_getTransactionReceipt", receipt48Param(id))
			rpcMessage := c.message
			if c.rpcCode == -32603 {
				rpcMessage = "could not read selected local receipt"
			}
			want44Err(t, json, c.rpcCode, rpcMessage)
			assertReceipt51(t, native, c.httpCode, c.grpcCode, c.message, nil)
			receiptHeaderReads73(t, b, id, 3, 0)
		})
	}
}

func TestNileReceiptHeaderSourceAndCompatibility73(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	good := newReceiptHeader73(t)
	good.row.Result, good.row.Receipt.Result = core.TransactionInfo_FAILED, core.Transaction_Result_REVERT
	id := good.row.Id
	t.Run("rebind-before-header-check-and-restore", func(t *testing.T) {
		stale := newReceiptHeader73(t)
		stale.header = nil
		stale.onSnapshot = func([]byte) { s.SetBackend(good) }
		attach := func() { s.SetBackend(stale) }
		assertReceipt51(t, queryReceipt51(t, s, id, attach), 503, codes.Unavailable,
			"node state source changed during receipt lookup", nil)
		attach()
		want44Err(t, rpc44(t, s, "73", "eth_getTransactionReceipt", receipt48Param(id)), -32001,
			"node state source changed during receipt lookup")
		receiptHeaderReads73(t, stale, id, 3, 0)
		receiptHeaderReads73(t, good, id, 0, 0)
		assertReceipt51(t, queryReceipt51(t, s, id), 200, codes.OK, "", good.row)
		assertReceiptOutcome73(t, rpc44(t, s, "73", "eth_getTransactionReceipt", receipt48Param(id)), good.row, "0x0")
		receiptHeaderReads73(t, good, id, 3, 0)
	})
	t.Run("info-only-compatibility", func(t *testing.T) {
		b := &receipt48Backend{row: receipt48Row()}
		s.SetBackend(b)
		assertReceipt51(t, queryReceipt51(t, s, id), 200, codes.OK, "", b.row)
		assertReceiptOutcome73(t, rpc44(t, s, "73", "eth_getTransactionReceipt", receipt48Param(id)), b.row, "0x1")
		assertReceiptCalls51(t, b, id, 3)
	})
	t.Run("legacy-ignores-new-capability", func(t *testing.T) {
		b := newReceiptHeader73(t)
		b.header.Version = -1
		legacy := New(config.Default(), slog.Default())
		legacy.SetBackend(b)
		assertReceipt51(t, queryReceipt51(t, legacy, id), 200, codes.OK, "", b.row)
		rpc := rpc44(t, legacy, "73", "eth_getTransactionReceipt", receipt48Param(id))
		var fields map[string]string
		if rpc.Error != nil || json.Unmarshal(rpc.Result, &fields) != nil || len(fields) != 4 ||
			fields["status"] != "0x1" || fields["blockNumber"] != "0x1" ||
			fields["transactionHash"] != "0x"+hex.EncodeToString(id) || fields["cumulativeGasUsed"] != "0x16" {
			t.Fatalf("legacy receipt changed: %s %+v", rpc.Result, rpc.Error)
		}
		receiptHeaderReads73(t, b, id, 0, 3)
	})
	t.Run("solidity-still-not-ready", func(t *testing.T) {
		b := newReceiptHeader73(t)
		s.SetBackend(b)
		res, err := grpcDesc46(t, walletSolidityGRPCServiceDesc, "GetTransactionInfoById").Handler(
			&walletGRPCServer{api: s}, t.Context(), func(dst any) error {
				dst.(*apiProto.BytesMessage).Value = bytes.Clone(id)
				return nil
			}, nil)
		if res != nil || status.Code(err) != codes.Unavailable {
			t.Fatalf("Solidity exposed the optional head: %v %v", res, err)
		}
		receiptHeaderReads73(t, b, id, 0, 0)
	})
}
