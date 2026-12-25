package api

import (
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const g97ID = "9007199254740993"

func withTime97(b *core.Block, timestamp int64) *core.Block {
	copy := proto.CloneOf(b)
	copy.BlockHeader.RawData.Timestamp = timestamp
	return copy
}

type heightProjection97 struct {
	name, numberMethod, hashMethod, args string
}

func (q heightProjection97) call(t *testing.T, s *Server, selector string, byHash bool) rpc44Reply {
	t.Helper()
	method := q.numberMethod
	if byHash {
		method = q.hashMethod
	}
	return rpc44(t, s, g97ID, method, fmt.Sprintf("[%q%s]", selector, q.args))
}

var heightProjections97 = []heightProjection97{
	{"block-hashes", "eth_getBlockByNumber", "eth_getBlockByHash", ",false"},
	{"block-full", "eth_getBlockByNumber", "eth_getBlockByHash", ",true"},
	{"count", countByNumber87, countByHash87, ""},
	{"position", txByBlockNum90, txByBlockHash90, `,"0x0"`},
}

func (q heightProjection97) want(t *testing.T, r rpc44Reply, b *core.Block) {
	t.Helper()
	switch q.numberMethod {
	case "eth_getBlockByNumber":
		assertBlockTx55(t, r, b, q.args == ",true")
	case countByNumber87:
		want44String(t, r, fmt.Sprintf("0x%x", len(b.Transactions)))
	case txByBlockNum90:
		assertTxPosition90(t, r, b, 0)
	}
}

func TestNileNumericHeightTimeProjections97(t *testing.T) {
	cfg, zero := nile44(t)
	history := historicalBlocks80(t) // Pins fixture SHA, complete IDs and parent links.
	one, three := history[0], history[2]
	const oneMS, headMS = 1572510117000, 1572510129000
	if one.GetBlockHeader().GetRawData().GetTimestamp() != oneMS ||
		three.GetBlockHeader().GetRawData().GetTimestamp() != headMS {
		t.Fatal("unexpected historical times")
	}
	s := New(cfg, slog.Default())
	b := &countBackend87{head: three, zero: zero}
	s.SetBackend(b)

	for _, q := range heightProjections97 {
		for _, c := range []struct {
			name     string
			ms       int64
			conflict bool
		}{
			{"archive", oneMS, false},
			{"earlier-1ms", headMS - 1, false},
			{"equal-ms", headMS, true},
			{"later-1ms", headMS + 1, true},
			{"later-3000ms", headMS + 3000, true},
		} {
			t.Run(q.name+"/"+c.name, func(t *testing.T) {
				b.selected = withTime97(one, c.ms)
				// Full SHA-256/height ID is independently recomputed; the
				// only fixture delta is the candidate's timestamp.
				t.Logf("head=#3 id=%s ms=%d target=#1 id=%s ms=%d",
					blockID53(t, three.GetBlockHeader().GetRawData()), headMS,
					blockID53(t, b.selected.GetBlockHeader().GetRawData()), c.ms)
				r := q.call(t, s, "0x1", false)
				countReads87(t, b, "head", "number:1", "number:0")
				if !c.conflict {
					q.want(t, r, b.selected)
					return
				}
				if r.Error == nil {
					t.Log("unexpected success for conflicting time")
					q.want(t, r, b.selected)
				}
				b.selected = one
				q.want(t, q.call(t, s, "0x1", false), one)
				countReads87(t, b, "head", "number:1", "number:0")
				want44Err(t, r, -32004, g66Conflict)
			})
		}
	}
}

func TestNileNumericHeightTimeScope97(t *testing.T) {
	cfg, zero := nile44(t)
	history := historicalBlocks80(t)
	one, three := history[0], history[2]
	// Independent synthetic branch at #1 with a complete body. Its time is
	// even later than the #3 head, but exact-hash reads do not select ancestry.
	branch := withTime97(one, three.GetBlockHeader().GetRawData().GetTimestamp()+3000)
	branch.Transactions = []*core.Transaction{newTx53(971)}
	branch.BlockHeader.RawData.TxTrieRoot = root53(t, branch.Transactions)
	id := blockID53(t, branch.GetBlockHeader().GetRawData())
	for _, q := range heightProjections97 {
		t.Run(q.name, func(t *testing.T) {
			s := New(cfg, slog.Default())
			b := &countBackend87{head: three, zero: zero, selected: branch}
			s.SetBackend(b)
			rejected := q.call(t, s, "0x1", false)
			countReads87(t, b, "head", "number:1", "number:0")
			allowed := q.call(t, s, id, true)
			countReads87(t, b, "head", "hash:"+id[2:], "number:0")
			q.want(t, allowed, branch)
			want44Err(t, rejected, -32004, g66Conflict)
		})
	}
}

func TestNileNumericHeightTimeSnapshot97(t *testing.T) {
	cfg, zero := nile44(t)
	history := historicalBlocks80(t)
	one, three := history[0], history[2]
	headMS := three.GetBlockHeader().GetRawData().GetTimestamp()
	q := heightProjections97[1]
	for _, c := range []struct {
		name, kind string
		reject     bool
	}{
		{"rewritten-head-cannot-mask-conflict", "raised", true},
		{"same-buffer-lower-time-succeeds", "reused", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := New(cfg, slog.Default())
			buffer := proto.CloneOf(three)
			b := &countBackend87{head: buffer, zero: zero, selected: one}
			if c.kind == "raised" {
				b.selected = withTime97(one, headMS)
				b.onTarget = func() { buffer.BlockHeader.RawData.Timestamp = headMS + 1 }
			} else {
				b.selected = buffer
				b.onTarget = func() {
					// Simulate one decoded header overwritten in place.
					raw := buffer.BlockHeader.RawData
					proto.Reset(raw)
					proto.Merge(raw, one.BlockHeader.RawData)
				}
			}
			s.SetBackend(b)
			r := q.call(t, s, "0x1", false)
			countReads87(t, b, "head", "number:1", "number:0")
			if c.reject {
				want44Err(t, r, -32004, g66Conflict)
			} else {
				q.want(t, r, one)
			}
			b.head, b.selected, b.onTarget = three, one, nil
			q.want(t, q.call(t, s, "0x1", false), one)
			countReads87(t, b, "head", "number:1", "number:0")
		})
	}
}

func TestNileNumericHeightTimePriority97(t *testing.T) {
	cfg, zero := nile44(t)
	history := historicalBlocks80(t)
	one, two, three := history[0], history[1], history[2]
	headMS := three.GetBlockHeader().GetRawData().GetTimestamp()
	late := withTime97(one, headMS)
	missing := proto.CloneOf(late)
	missing.BlockHeader.RawData.TxTrieRoot = root53(t, []*core.Transaction{newTx53(972)})
	opaque := errors.New("synthetic private read failure")
	other := &countBackend87{head: three, zero: zero, selected: one}
	s := New(cfg, slog.Default())
	q := heightProjections97[1]
	for _, c := range []struct {
		name, message       string
		code                int
		candidate           *core.Block
		targetErr, zeroErr  error
		rebind, includeZero bool
	}{
		{"target-read-error", "could not read selected local block", -32603, late, opaque, nil, false, false},
		{"wrong-selected-height", "local block does not match requested height or hash", -32004, withTime97(two, headMS), nil, nil, false, false},
		{"nil-candidate", "selected local block is unavailable", -32001, nil, nil, nil, false, false},
		{"genesis-read-error", "could not read local genesis", -32603, late, nil, opaque, false, true},
		{"rebind-precedes-time-conflict", "node state source changed; retry", -32001, late, nil, nil, true, true},
		{"time-conflict-precedes-missing-body", g66Conflict, -32004, missing, nil, nil, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &countBackend87{head: three, zero: zero, selected: c.candidate, targetErr: c.targetErr, zeroErr: c.zeroErr}
			if c.rebind {
				b.onTarget = func() { s.SetBackend(other); s.SetBackend(b) }
			}
			s.SetBackend(b)
			r := q.call(t, s, "0x1", false)
			reads := []string{"head", "number:1"}
			if c.includeZero {
				reads = append(reads, "number:0")
			}
			countReads87(t, b, reads...)
			countReads87(t, other)
			want44Err(t, r, c.code, c.message)
			b.selected, b.targetErr, b.zeroErr, b.onTarget = one, nil, nil, nil
			q.want(t, q.call(t, s, "0x1", false), one)
			countReads87(t, b, "head", "number:1", "number:0")
		})
	}
}
