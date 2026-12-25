package api

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	g66Conflict = "selected local block conflicts with the observed Nile head"
	g66Parent   = "observed local head parent reference is unavailable"
)

func nextHistoricalHead66(t *testing.T) *core.Block {
	t.Helper()
	// G65 pinned raw two-source #73819932 supplement; header only.
	b := &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
		Number: nile45Height + 1, Timestamp: 1798011555000, Version: 41,
		ParentHash:     nile45Bytes(t, nile45Hash[2:]),
		TxTrieRoot:     nile45Bytes(t, "566599ec03f7f02849e91bb5f2ec5e0daff1467e247a44ba46d912254d199648"),
		WitnessAddress: nile45Bytes(t, "41d4492e1c6e4850c11d196d0826be66d1542c44ec"),
	}}}
	if id := blockID53(t, b.GetBlockHeader().GetRawData()); id != "0x000000000466671cb0b6b30d66307f096d2e3417989421ddf61e0309a132da81" {
		t.Fatalf("invalid historical #32 fixture: %s", id)
	}
	return b
}

func byHeight66(t *testing.T, s *Server, n int64, full bool) rpc44Reply {
	t.Helper()
	return rpc44(t, s, "\"height-66\"", "eth_getBlockByNumber", fmt.Sprintf("[\"0x%x\",%t]", n, full))
}

func reads66(t *testing.T, b *rpc45Backend, seq []int64, hashes []string) {
	t.Helper()
	t.Logf("reads head=%d heights=%v hashes=%v", b.headReads, b.numbers, b.hashes)
	if b.headReads != 1 || !reflect.DeepEqual(b.numbers, seq) || !reflect.DeepEqual(b.hashes, hashes) {
		t.Fatal("unexpected backend read count/order")
	}
}

func TestNileRPCHeightHeadHistorical66(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	lo, upper := nile45Sample(t), nextHistoricalHead66(t)
	changed := proto.Clone(lo).(*core.Block)
	changed.BlockHeader.RawData.Timestamp++
	id := blockID53(t, changed.BlockHeader.RawData)
	if blockID53(t, lo.BlockHeader.RawData) != nile45Hash ||
		id != "0x000000000466671b7c13c503dcde6eb3444a4d769ef630eb1c19e9f74054288b" ||
		changed.BlockHeader.RawData.Timestamp/1000 != lo.BlockHeader.RawData.Timestamp/1000 {
		t.Fatal("invalid subsecond control")
	}
	p := []int64{nile45Height, 0}
	for _, full := range []bool{false, true} {
		for _, c := range []struct {
			name string
			head *core.Block
		}{
			{"same-height", lo},
			{"direct-parent", upper},
		} {
			t.Run(fmt.Sprintf("%s/full=%t", c.name, full), func(t *testing.T) {
				b := &rpc45Backend{head: c.head, zero: zero, response: changed}
				s.SetBackend(b)
				want44Err(t, byHeight66(t, s, nile45Height, full), -32004, g66Conflict)
				reads66(t, b, p, nil)
				b.numbers, b.headReads, b.response = nil, 0, lo
				restored := byHeight66(t, s, nile45Height, full)
				if full {
					want44Err(t, restored, -32001, "selected local block transaction body is unavailable")
				} else {
					want45(t, restored, "0x466671b", nile45Hash, nile45Parent, nile45Second, "null")
				}
				reads66(t, b, p, nil)
			})
		}
	}
}

func TestNileRPCHeightHeadInvalidEvidence66(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	lo := nile45Sample(t)
	for _, c := range []struct {
		name, message string
		code          int
		editHead      func(*core.BlockHeaderRaw)
		sameHeight    bool
	}{
		{"last-parent-byte", g66Conflict, -32004,
			func(h *core.BlockHeaderRaw) { h.ParentHash[31] ^= 1 }, false},
		{"parent-missing", g66Parent, -32001,
			func(h *core.BlockHeaderRaw) { h.ParentHash = nil }, false},
		{"parent-short", "invalid local block header", -32005,
			func(h *core.BlockHeaderRaw) { h.ParentHash = h.ParentHash[:31] }, false},
		{"timestamp-equal", g66Conflict, -32004,
			func(h *core.BlockHeaderRaw) { h.Timestamp = nile45MS }, false},
		{"timestamp-decreases", g66Conflict, -32004,
			func(h *core.BlockHeaderRaw) { h.Timestamp = nile45MS - 1 }, false},
		{"adjacent-malformed-head", "invalid local block header", -32005,
			func(h *core.BlockHeaderRaw) { h.ProtoReflect().SetUnknown([]byte{0x80}) }, false},
		{"same-malformed-head", "invalid local block header", -32005,
			func(h *core.BlockHeaderRaw) { h.ProtoReflect().SetUnknown([]byte{0x80}) }, true},
	} {
		for _, full := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/full=%t", c.name, full), func(t *testing.T) {
				h := nextHistoricalHead66(t)
				if c.sameHeight {
					h = nile45Sample(t)
				}
				c.editHead(h.BlockHeader.RawData)
				b := &rpc45Backend{head: h, zero: zero, response: lo}
				s.SetBackend(b)
				want44Err(t, byHeight66(t, s, nile45Height, full), c.code, c.message)
				reads66(t, b, []int64{nile45Height, 0}, nil)
			})
		}
	}
}

func TestNileRPCHeightHeadSnapshotAndSource66(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	lo := nile45Sample(t)
	seq := []int64{nile45Height, 0}
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("reuse-same-object/full=%t", full), func(t *testing.T) {
			h := nile45Sample(t)
			b := &rpc45Backend{head: h, zero: zero, response: h, onRead: func() {
				h.BlockHeader.RawData.Timestamp++ // backend returns the newly populated object
			}}
			s.SetBackend(b)
			want44Err(t, byHeight66(t, s, nile45Height, full), -32004, g66Conflict)
			reads66(t, b, seq, nil)
		})
		t.Run(fmt.Sprintf("reuse-parent-buffer/full=%t", full), func(t *testing.T) {
			h := nextHistoricalHead66(t)
			h.BlockHeader.RawData.ParentHash[31] ^= 1
			b := &rpc45Backend{head: h, zero: zero, response: lo, onRead: func() {
				h.BlockHeader.RawData.ParentHash[31] ^= 1 // now correct, but not the observed bytes
			}}
			s.SetBackend(b)
			want44Err(t, byHeight66(t, s, nile45Height, full), -32004, g66Conflict)
			reads66(t, b, seq, nil)
		})
		t.Run(fmt.Sprintf("reuse-head-time/full=%t", full), func(t *testing.T) {
			h := nextHistoricalHead66(t)
			h.BlockHeader.RawData.Timestamp = nile45MS
			b := &rpc45Backend{head: h, zero: zero, response: lo, onRead: func() {
				h.BlockHeader.RawData.Timestamp++ // now later, but not the observed instant
			}}
			s.SetBackend(b)
			want44Err(t, byHeight66(t, s, nile45Height, full), -32004, g66Conflict)
			reads66(t, b, seq, nil)
		})
		t.Run(fmt.Sprintf("changed-source/full=%t", full), func(t *testing.T) {
			h := nextHistoricalHead66(t)
			h.BlockHeader.RawData.ParentHash[31] ^= 1
			good := &rpc45Backend{head: nextHistoricalHead66(t), zero: zero, response: lo}
			stale := &rpc45Backend{head: h, zero: zero, response: lo, onRead: func() { s.SetBackend(good) }}
			s.SetBackend(stale)
			want44Err(t, byHeight66(t, s, nile45Height, full), -32001, "node state source changed; retry")
			reads66(t, stale, seq, nil)
			if good.headReads != 0 || len(good.numbers) != 0 || len(good.hashes) != 0 {
				t.Fatal("request read through new backend")
			}
			restored := byHeight66(t, s, nile45Height, full)
			if full {
				want44Err(t, restored, -32001, "selected local block transaction body is unavailable")
			} else {
				want45(t, restored, "0x466671b", nile45Hash, nile45Parent, nile45Second, "null")
			}
			reads66(t, good, seq, nil)
		})
	}
}

func TestNileRPCHeightHeadCompleteAndOutOfScope66(t *testing.T) {
	cfg, zero := nile44(t)
	s, legacy := New(cfg, slog.Default()), New(config.Default(), slog.Default())
	for _, c := range []struct {
		name                 string
		number, observed     int64
		referenceWrongParent bool
	}{
		{"near-max-same", math.MaxInt64, math.MaxInt64, false},
		{"near-max-parent", math.MaxInt64 - 1, math.MaxInt64, false},
		{"near-max-nonadjacent", math.MaxInt64 - 2, math.MaxInt64, true},
		{"head-behind", math.MaxInt64, math.MaxInt64 - 1, true},
	} {
		for _, full := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/full=%t", c.name, full), func(t *testing.T) {
				candidate := newTxBlock53(t, []*core.Transaction{newTx53(131), newTx53(163)})
				raw := candidate.BlockHeader.RawData
				raw.Number, raw.Timestamp = c.number, math.MaxInt64-1
				head := proto.Clone(candidate).(*core.Block)
				if c.observed != c.number {
					head.BlockHeader.RawData.Number, head.BlockHeader.RawData.Timestamp = c.observed, math.MaxInt64
					id := blockID53(t, raw)
					head.BlockHeader.RawData.ParentHash = nile45Bytes(t, id[2:])
				}
				if c.referenceWrongParent {
					head.BlockHeader.RawData.ParentHash[31] ^= 1
				}
				b := &rpc45Backend{head: head, zero: zero, response: candidate}
				s.SetBackend(b)
				assertBlockTx55(t, byHeight66(t, s, c.number, full), candidate, full)
				reads66(t, b, []int64{c.number, 0}, nil)
			})
		}
	}
	candidate := newTxBlock53(t, []*core.Transaction{newTx53(131), newTx53(163)})
	head := proto.Clone(candidate).(*core.Block)
	head.BlockHeader.RawData.Timestamp++
	id := blockID53(t, candidate.BlockHeader.RawData)
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("hash-is-not-a-canonical-height-query/full=%t", full), func(t *testing.T) {
			b := &rpc45Backend{head: head, zero: zero, response: candidate}
			s.SetBackend(b)
			rep := rpc44(t, s, "\"hash-66\"", "eth_getBlockByHash", fmt.Sprintf("[%q,%t]", id, full))
			assertBlockTx55(t, rep, candidate, full)
			reads66(t, b, []int64{0}, []string{id[2:]})
		})
	}
	t.Run("legacy-number", func(t *testing.T) {
		b := &rpc45Backend{head: head, zero: zero, response: candidate}
		legacy.SetBackend(b)
		n := candidate.BlockHeader.RawData.Number
		want44Block(t, byHeight66(t, legacy, n, false), fmt.Sprintf("0x%x", n), id)
		reads66(t, b, []int64{n}, nil)
	})
}

func TestNileRPCHeightHeadErrorPriority66(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	lo := nile45Sample(t)
	h := nextHistoricalHead66(t)
	h.BlockHeader.RawData.ParentHash[31] ^= 1
	opaque := errors.New("internal storage diagnostic must not leak")
	for _, c := range []struct {
		name, message    string
		code             int
		response         *core.Block
		readErr, zeroErr error
		reads            []int64
	}{
		{"lookup-error", "could not read selected local block", -32603, lo, opaque, nil, []int64{nile45Height}},
		{"wrong-selector", "local block does not match requested height or hash", -32004, h, nil, nil, []int64{nile45Height}},
		{"nil-candidate", "selected local block is unavailable", -32001, nil, nil, nil, []int64{nile45Height}},
		{"genesis-read-error", "could not read local genesis", -32603, lo, nil, opaque, []int64{nile45Height, 0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &rpc45Backend{head: h, zero: zero, response: c.response, readErr: c.readErr, zeroErr: c.zeroErr}
			s.SetBackend(b)
			want44Err(t, byHeight66(t, s, nile45Height, true), c.code, c.message)
			reads66(t, b, c.reads, nil)
		})
	}
}
