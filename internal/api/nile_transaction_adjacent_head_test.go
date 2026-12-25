package api

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const txConflict67 = "local transaction or block conflicts with lookup"

func nextTxHead67(t *testing.T, containing *core.Block) *core.Block {
	t.Helper()
	h := containing.GetBlockHeader().GetRawData()
	return &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
		Number: h.GetNumber() + 1, Timestamp: h.GetTimestamp() + 1,
		ParentHash: nile45Bytes(t, blockID53(t, h)[2:]),
	}}}
}

func assertTx67(t *testing.T, rep rpc44Reply, tx *core.Transaction, block *core.Block, index int) {
	t.Helper()
	assertTx53(t, rep, tx, block, index)
	if rep.Error != nil {
		return
	}
	var body struct{ Input string }
	if err := json.Unmarshal(rep.Result, &body); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(body.Input, "0x") {
		t.Fatalf("input is not a native wire projection: %s", body.Input)
	}
	wire, err := hex.DecodeString(body.Input[2:])
	var decoded core.Transaction
	if err != nil || proto.Unmarshal(wire, &decoded) != nil || !proto.Equal(&decoded, tx) {
		t.Fatalf("input does not decode to the selected transaction: %s", body.Input)
	}
}

func TestNileRPCTransactionAdjacentOriginal67(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	b := positiveTxBackend53(t, zero)
	id := target53(t, b.row)
	raw := b.containing.GetBlockHeader().GetRawData()
	const wantID = "0x000000000000005bbbcf33a614dba7e7a81be23549b9f9e01e62daf650fb5d75"
	if blockID53(t, raw) != wantID || raw.GetTimestamp() != 273875 {
		t.Fatal("wrong #91 fixture")
	}
	for _, c := range []struct {
		name                     string
		heightCode, txCode       int
		heightMessage, txMessage string
	}{
		{name: "parent"},
		{"wrong-parent", -32004, -32013, g66Conflict, txConflict67},
		{"no-parent", -32001, -32001, g66Parent, g66Parent},
		{"equal-time", -32004, -32013, g66Conflict, txConflict67},
		{name: "restore"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b.head = nextTxHead67(t, b.containing)
			top := b.head.GetBlockHeader().GetRawData()
			if top.GetTimestamp()/1000 != raw.GetTimestamp()/1000 {
				t.Fatal("positive control must link within the same second")
			}
			switch c.name {
			case "wrong-parent":
				top.ParentHash[31] ^= 1
			case "no-parent":
				top.ParentHash = nil
			case "equal-time":
				top.Timestamp = raw.GetTimestamp()
			}
			br := &rpc45Backend{head: b.head, zero: zero, response: b.containing}
			s.SetBackend(br)
			byHeight := byHeight66(t, s, raw.GetNumber(), false)
			if c.heightCode == 0 {
				assertBlockTx55(t, byHeight, b.containing, false)
			} else {
				want44Err(t, byHeight, c.heightCode, c.heightMessage)
			}
			reads66(t, br, []int64{raw.GetNumber(), 0}, nil)
			b.targets, b.heads, b.zeros = nil, 0, 0
			s.SetBackend(b)
			byTx := requestTx53(t, s, id)
			callsTx53(t, b, id, 1, 1, 1)
			if c.txCode == 0 {
				assertTx67(t, byTx, b.row, b.containing, 1)
			} else {
				assertTxError53(t, byTx, c.txCode, c.txMessage)
			}
		})
	}
}

func TestNileRPCTransactionAdjacentBounds67(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, message string
		code, zeros   int
		edit          func(*txHash53Backend)
	}{
		{"parent-31-bytes", "invalid local block header", -32005, 1, func(b *txHash53Backend) {
			b.head.BlockHeader.RawData.ParentHash = b.head.BlockHeader.RawData.ParentHash[:31]
		}},
		{"parent-33-bytes", "invalid local block header", -32005, 1, func(b *txHash53Backend) {
			h := b.head.BlockHeader.RawData
			h.ParentHash = append(h.ParentHash, 0)
		}},
		{"time-backward-by-one-millisecond", txConflict67, -32013, 1, func(b *txHash53Backend) {
			b.head.BlockHeader.RawData.Timestamp -= 2
		}},
		{"corrupt-head-wire", "invalid local block header", -32005, 1, func(b *txHash53Backend) {
			b.head.BlockHeader.RawData.ProtoReflect().SetUnknown([]byte{0x80})
		}},
		{"same-height", "", 0, 1, func(b *txHash53Backend) { b.head = b.containing }},
		{"same-height-conflict", txConflict67, -32013, 0, func(b *txHash53Backend) {
			b.head = proto.Clone(b.containing).(*core.Block)
			b.head.BlockHeader.RawData.Timestamp++
		}},
		{"nonadjacent-not-checked", "", 0, 1, func(b *txHash53Backend) {
			h := b.head.BlockHeader.RawData
			h.Number++
			h.ParentHash = nil
		}},
		{"reported-location-ahead", txConflict67, -32013, 0, func(b *txHash53Backend) {
			b.head.BlockHeader.RawData.Number -= 2
		}},
		{"max-head", "", 0, 1, func(b *txHash53Backend) {
			h := b.containing.BlockHeader.RawData
			h.Number, h.Timestamp = math.MaxInt64-1, math.MaxInt64-1
		}},
		{"max-containing-same-height", "", 0, 1, func(b *txHash53Backend) {
			h := b.containing.BlockHeader.RawData
			h.Number, h.Timestamp = math.MaxInt64, math.MaxInt64
		}},
		{"max-head-other-parent", txConflict67, -32013, 1, func(b *txHash53Backend) {
			h := b.containing.BlockHeader.RawData
			h.Number, h.Timestamp = math.MaxInt64-1, math.MaxInt64-1
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := positiveTxBackend53(t, zero)
			b.head = nextTxHead67(t, b.containing)
			c.edit(b)
			switch c.name {
			case "max-head", "max-head-other-parent":
				b.head = nextTxHead67(t, b.containing)
				if c.name == "max-head-other-parent" {
					b.head.BlockHeader.RawData.ParentHash[31] ^= 1
				}
			case "max-containing-same-height":
				b.head = b.containing
			}
			id := target53(t, b.row)
			s.SetBackend(b)
			reply := requestTx53(t, s, id)
			callsTx53(t, b, id, 1, 1, c.zeros)
			if c.code == 0 {
				assertTx67(t, reply, b.row, b.containing, 1)
			} else {
				assertTxError53(t, reply, c.code, c.message)
			}
		})
	}
}

func TestNileRPCTransactionAdjacentSnapshot67(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, name := range []string{"reuse-containing-and-row", "reuse-cannot-hide-time-conflict",
		"reuse-head-after-good-check", "reuse-head-cannot-hide-parent-conflict"} {
		t.Run(name, func(t *testing.T) {
			b := positiveTxBackend53(t, zero)
			b.head = nextTxHead67(t, b.containing)
			wantTx := proto.Clone(b.row).(*core.Transaction)
			wantBlock := proto.Clone(b.containing).(*core.Block)
			id := target53(t, wantTx)
			conflict := false
			switch name {
			case "reuse-containing-and-row":
				b.onHead = func() {
					raw := b.containing.BlockHeader.RawData
					raw.Timestamp++
					raw.Number++
					b.containing.Transactions[0], b.containing.Transactions[1] = b.containing.Transactions[1], b.containing.Transactions[0]
					b.row.RawData.Timestamp++
				}
			case "reuse-cannot-hide-time-conflict":
				conflict = true
				b.head.BlockHeader.RawData.Timestamp--
				b.onHead = func() { b.containing.BlockHeader.RawData.Timestamp-- }
			case "reuse-head-after-good-check":
				b.onZero = func() {
					h := b.head.BlockHeader.RawData
					h.ParentHash[31] ^= 1
					h.Timestamp--
				}
			case "reuse-head-cannot-hide-parent-conflict":
				conflict = true
				b.head.BlockHeader.RawData.ParentHash[31] ^= 1
				b.onZero = func() { b.head.BlockHeader.RawData.ParentHash[31] ^= 1 }
			}
			s.SetBackend(b)
			got := requestTx53(t, s, id)
			callsTx53(t, b, id, 1, 1, 1)
			if conflict {
				assertTxError53(t, got, -32013, txConflict67)
			} else {
				assertTx67(t, got, wantTx, wantBlock, 1)
			}
		})
	}
}

func TestNileRPCTransactionAdjacentSourceAndAbsence67(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, name := range []string{"change-at-head", "change-at-zero", "rebind-same-at-zero"} {
		t.Run(name, func(t *testing.T) {
			good := positiveTxBackend53(t, zero)
			good.head = nextTxHead67(t, good.containing)
			stale := positiveTxBackend53(t, zero)
			stale.head = nextTxHead67(t, stale.containing)
			stale.head.BlockHeader.RawData.ParentHash[31] ^= 1
			zeros := 1
			switch name {
			case "change-at-head":
				zeros = 0
				stale.onHead = func() { s.SetBackend(good) }
			case "change-at-zero":
				stale.onZero = func() { s.SetBackend(good) }
			case "rebind-same-at-zero":
				stale.onZero = func() { s.SetBackend(stale) }
			}
			id := target53(t, good.row)
			s.SetBackend(stale)
			assertTxError53(t, requestTx53(t, s, id), -32001, "node state source changed during transaction lookup")
			callsTx53(t, stale, id, 1, 1, zeros)
			callsTx53(t, good, id, 0, 0, 0)
			s.SetBackend(good)
			assertTx67(t, requestTx53(t, s, id), good.row, good.containing, 1)
			callsTx53(t, good, id, 1, 1, 1)
		})
	}
	foreign := proto.Clone(zero).(*core.Block)
	foreign.BlockHeader.RawData.Timestamp++
	for _, c := range []struct {
		name, message string
		code          int
		edit          func(*txHash53Backend)
	}{
		{"optional-zero-absent", "", 0, func(b *txHash53Backend) { b.zero, b.zeroErr = nil, db.ErrNotFound }},
		{"optional-zero-absent-conflict-still-rejected", txConflict67, -32013, func(b *txHash53Backend) {
			b.zero, b.zeroErr = nil, status.Error(codes.NotFound, "private")
			b.head.BlockHeader.RawData.ParentHash[31] ^= 1
		}},
		{"zero-lookup-priority", "could not read local genesis", -32603, func(b *txHash53Backend) {
			b.zero, b.zeroErr = nil, errors.Join(db.ErrNotFound, io.ErrUnexpectedEOF)
			b.head.BlockHeader.RawData.ParentHash[31] ^= 1
		}},
		{"zero-identity-priority", "local block does not match the Nile genesis identity", -32002, func(b *txHash53Backend) {
			b.zero = foreign
			b.head.BlockHeader.RawData.ParentHash[31] ^= 1
		}},
		{"transaction-absence-with-no-parent", "", 0, func(b *txHash53Backend) {
			b.row, b.containing, b.err = nil, nil, db.ErrNotFound
			b.head.BlockHeader.RawData.ParentHash = nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := positiveTxBackend53(t, zero)
			b.head = nextTxHead67(t, b.containing)
			id := target53(t, b.row)
			c.edit(b)
			s.SetBackend(b)
			got := requestTx53(t, s, id)
			callsTx53(t, b, id, 1, 1, 1)
			switch {
			case c.code != 0:
				assertTxError53(t, got, c.code, c.message)
			case b.row != nil:
				assertTx67(t, got, b.row, b.containing, 1)
			case got.Error != nil || string(got.Result) != "null":
				t.Fatalf("typed transaction absence changed: %s %+v", got.Result, got.Error)
			}
		})
	}
}

func TestNileRPCTransactionAdjacentGenesis67(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	row := zero.GetTransactions()[1]
	id := target53(t, row)
	b := &txHash53Backend{
		head: nextTxHead67(t, zero), zero: zero, containing: zero, row: proto.Clone(row).(*core.Transaction),
	}
	s.SetBackend(b)
	assertTx67(t, requestTx53(t, s, id), row, zero, 1)
	callsTx53(t, b, id, 1, 1, 1)

	// The adjacent link cannot substitute for the required canonical-zero proof.
	b.targets, b.heads, b.zeros, b.zero = nil, 0, 0, nil
	b.zeroErr = db.ErrNotFound
	assertTxError53(t, requestTx53(t, s, id), -32001, "node state is not ready for chain identity")
	callsTx53(t, b, id, 1, 1, 1)
}
