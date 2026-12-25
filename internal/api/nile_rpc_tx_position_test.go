package api

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	txByBlockNum90  = "eth_getTransactionByBlockNumberAndIndex"
	txByBlockHash90 = "eth_getTransactionByBlockHashAndIndex"
)

type positionQuery90 struct {
	method, arg string
	reads       []string
}

func positionQueries90(t *testing.T, selected *core.Block) []positionQuery90 {
	t.Helper()
	selectors := countSelectors87(t, selected)
	return []positionQuery90{
		{txByBlockNum90, selectors[0].arg, selectors[0].reads},
		{txByBlockHash90, selectors[1].arg, selectors[1].reads},
	}
}

func (q positionQuery90) call(t *testing.T, s *Server, index string) rpc44Reply {
	t.Helper()
	return rpc44(t, s, "9007199254740993", q.method, fmt.Sprintf("[%q,%q]", q.arg, index))
}

func assertTxPosition90(t *testing.T, reply rpc44Reply, b *core.Block, index int) {
	t.Helper()
	if index >= len(b.Transactions) {
		if reply.Error != nil || string(reply.Result) != "null" {
			t.Errorf("complete block out-of-range must return null, got %s %+v", reply.Result, reply.Error)
		}
		return
	}
	assertTx53(t, reply, b.Transactions[index], b, index)
}

func TestNileRPCTxPositionOriginal90(t *testing.T) {
	f := newFixture89(t)
	s, candidate := f.server, f.b.block
	// Independent TxID queries prove both the original bytes and the zero-
	// based positions of the same A=REVERT and B=SUCCESS fixture.
	f.success(t, rpcTx89, fmt.Sprintf("[%q]", f.a), f.a)
	f.success(t, rpcTx89, fmt.Sprintf("[%q]", f.winner), f.winner)
	b := &countBackend87{head: candidate, selected: candidate, zero: f.b.zero}
	s.SetBackend(b)
	for i, q := range positionQueries90(t, candidate) {
		blockMethod, countMethod := "eth_getBlockByNumber", countByNumber87
		if i == 1 {
			blockMethod, countMethod = "eth_getBlockByHash", countByHash87
		}
		assertBlockTx55(t, rpc44(t, s, "10", blockMethod, fmt.Sprintf("[%q,true]", q.arg)), candidate, true)
		countReads87(t, b, q.reads...)
		want44String(t, rpc44(t, s, "11", countMethod, fmt.Sprintf("[%q]", q.arg)), "0x2")
		countReads87(t, b, q.reads...)
		for index := range candidate.Transactions {
			t.Run(fmt.Sprintf("%s/index-%d", q.method, index), func(t *testing.T) {
				got := q.call(t, s, fmt.Sprintf("0x%x", index))
				assertTxPosition90(t, got, candidate, index)
				countReads87(t, b, q.reads...)
			})
		}
	}
}

func TestNileRPCTxPositionGenesisAndHistory90(t *testing.T) {
	cfg, zero := nile44(t)
	one, header := firstHistoricalHead63(t), nile45Sample(t)
	archiveAnchors88(t, zero, one)
	if id := blockID53(t, header.GetBlockHeader().GetRawData()); id != nile45Hash ||
		len(header.Transactions) != 0 || bytes.Equal(header.GetBlockHeader().GetRawData().GetTxTrieRoot(), root53(t, nil)) {
		t.Fatal("pinned historical header is not a proven empty block")
	}
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name       string
		block      *core.Block
		index      []int
		headerOnly bool
	}{
		{"genesis", zero, []int{0, 2, 3, 0x7fffffff}, false},
		{"archived-empty", one, []int{0}, false},
		{"archived-header", header, []int{0, 0x7fffffff}, true},
	} {
		b := &countBackend87{head: c.block, zero: zero, selected: c.block}
		s.SetBackend(b)
		for _, q := range append(positionQueries90(t, c.block), positionQuery90{txByBlockNum90, "latest", []string{"head", "number:0"}}) {
			for _, index := range c.index {
				t.Run(fmt.Sprintf("%s/%s-%s/%d", c.name, q.method, q.arg, index), func(t *testing.T) {
					got := q.call(t, s, fmt.Sprintf("0x%x", index))
					if c.headerOnly {
						want44Err(t, got, -32001, "selected local block transaction body is unavailable")
					} else {
						assertTxPosition90(t, got, c.block, index)
					}
					countReads87(t, b, q.reads...)
				})
			}
		}
	}
	// A canonical zero proves identity, not a missing body of the selected
	// hash/head result, even for an obviously out-of-range index.
	missing := &core.Block{BlockHeader: zero.BlockHeader}
	b := &countBackend87{head: missing, zero: zero, selected: missing}
	s.SetBackend(b)
	for _, q := range []positionQuery90{positionQueries90(t, zero)[1], {txByBlockNum90, "latest", []string{"head", "number:0"}}} {
		want44Err(t, q.call(t, s, "0x7fffffff"), -32001, "selected local block transaction body is unavailable")
		countReads87(t, b, q.reads...)
	}
}

func TestNileRPCTxPositionSideBranch90(t *testing.T) {
	cfg, zero := nile44(t)
	canonical := syntheticBlock86(t)
	side := newTxBlock53(t, []*core.Transaction{newTx53(10000), newTx53(10001)})
	headID, sideID := blockID53(t, canonical.GetBlockHeader().GetRawData()), blockID53(t, side.GetBlockHeader().GetRawData())
	if headID == sideID || headID[:18] != sideID[:18] || bytes.Equal(target53(t, canonical.Transactions[0]), target53(t, side.Transactions[0])) {
		t.Fatal("side branch must have the same height but a different ID and transaction")
	}
	t.Logf("same height canonical=%s side=%s", headID, sideID)
	b := &countBackend87{head: canonical, zero: zero, selected: side}
	s := New(cfg, slog.Default())
	s.SetBackend(b)
	byNumber, byHash := positionQueries90(t, side)[0], positionQueries90(t, side)[1]
	// The backend rewrites its copy of the requested hash. Validation and
	// projection must still refer to the requested side branch.
	b.mutateRequest = true
	for i := range side.Transactions {
		assertTxPosition90(t, byHash.call(t, s, fmt.Sprintf("0x%x", i)), side, i)
		countReads87(t, b, byHash.reads...)
	}
	want44Err(t, byNumber.call(t, s, "0x0"), -32004, "selected local block conflicts with the observed Nile head")
	countReads87(t, b, byNumber.reads...)
	b.selected = canonical
	assertTxPosition90(t, byNumber.call(t, s, "0x0"), canonical, 0)
	countReads87(t, b, byNumber.reads...)
	latest := positionQuery90{txByBlockNum90, "latest", []string{"head", "number:0"}}
	assertTxPosition90(t, latest.call(t, s, "0x1"), canonical, 1)
	countReads87(t, b, latest.reads...)
	want44Err(t, byHash.call(t, s, "0x7fffffff"), -32004, "local block does not match requested height or hash")
	countReads87(t, b, byHash.reads[:2]...)
}

func TestNileRPCTxPositionUnverifiedBody90(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	valid := syntheticBlock86(t)
	mutate := func(change func(*core.Block)) *core.Block {
		b := proto.CloneOf(valid)
		change(b)
		return b
	}
	for _, c := range []struct {
		name, message string
		block         *core.Block
		code          int
	}{
		{"duplicate-non-target", "duplicate local block transaction ID", mutate(func(b *core.Block) {
			b.Transactions = append(b.Transactions, proto.CloneOf(b.Transactions[1]))
			b.Transactions[2].Ret[0].Fee++
			b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
		}), -32016},
		{"bad-non-target-wire", "invalid local transaction data", mutate(func(b *core.Block) {
			b.Transactions[1].Ret[0].ProtoReflect().SetUnknown([]byte{0x80})
			b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
		}), -32014},
		{"bad-root", "invalid or mismatched local block transaction root", mutate(func(b *core.Block) {
			b.BlockHeader.RawData.TxTrieRoot[0] ^= 1
		}), -32015},
		{"no-root-or-body", "selected local block transaction body is unavailable", mutate(func(b *core.Block) {
			b.BlockHeader.RawData.TxTrieRoot, b.Transactions = nil, nil
		}), -32001},
	} {
		for i, q := range positionQueries90(t, c.block) {
			t.Run(c.name+"/"+q.method, func(t *testing.T) {
				b := &countBackend87{head: c.block, zero: zero, selected: c.block}
				s.SetBackend(b)
				for _, index := range []string{"0x0", "0x7fffffff"} {
					want44Err(t, q.call(t, s, index), c.code, c.message)
					countReads87(t, b, q.reads...)
				}
				b.head, b.selected = valid, valid
				restored := positionQueries90(t, valid)[i]
				assertTxPosition90(t, restored.call(t, s, "0x0"), valid, 0)
				countReads87(t, b, restored.reads...)
			})
		}
	}
}

func TestNileRPCTxPositionReadEvidence90(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	b := &countBackend87{zero: zero}
	s.SetBackend(b)
	good := syntheticBlock86(t)
	for _, q := range positionQueries90(t, good) {
		t.Run(q.method, func(t *testing.T) {
			b.head, b.selected = good, nil
			want44Err(t, q.call(t, s, "0x7fffffff"), -32001, "selected local block is unavailable")
			countReads87(t, b, q.reads[:2]...)
			b.targetErr = errors.New("synthetic private storage error")
			want44Err(t, q.call(t, s, "0x7fffffff"), -32603, "could not read selected local block")
			countReads87(t, b, q.reads[:2]...)
			b.targetErr, b.selected = nil, good
			b.zeroErr = errors.New("synthetic private zero read error")
			want44Err(t, q.call(t, s, "0x7fffffff"), -32603, "could not read local genesis")
			countReads87(t, b, q.reads...)
			b.zeroErr = nil

			next := &countBackend87{head: good, zero: zero, selected: good}
			b.onZero = func() { s.SetBackend(next); s.SetBackend(b) }
			want44Err(t, q.call(t, s, "0x7fffffff"), -32001, "node state source changed; retry")
			countReads87(t, b, q.reads...)
			countReads87(t, next)
			b.onZero = nil
			assertTxPosition90(t, q.call(t, s, "0x1"), good, 1)
			countReads87(t, b, q.reads...)

			// The #0 identity lookup is a separate call which may reuse a
			// returned buffer. The selected row must already be detached.
			mutable := proto.CloneOf(good)
			b.head, b.selected = mutable, mutable
			b.onZero = func() { mutable.Transactions[0].Ret[0].Fee++; mutable.BlockHeader.RawData.Timestamp++ }
			assertTxPosition90(t, q.call(t, s, "0x0"), good, 0)
			countReads87(t, b, q.reads...)
			b.onZero = nil
		})
	}
	b.head, b.selected = rpc44Head(90), good
	byNumber := positionQueries90(t, good)[0]
	byNumber.arg = "0x5a"
	want44Err(t, byNumber.call(t, s, "0x7fffffff"), -32004, "local block does not match requested height or hash")
	countReads87(t, b, "head", "number:90")
	s.SetBackend(nil)
	want44Err(t, positionQueries90(t, good)[1].call(t, s, "0x7fffffff"), -32001, "selected local block is unavailable")
	countReads87(t, b)

	// Height-one source errors still take precedence over position result or
	// out-of-range null. The independent genesis read is kept on recovery.
	b.head, b.selected = wrongParent88(firstHistoricalHead63(t)), zero
	s.SetBackend(b)
	hashZero := positionQueries90(t, zero)[1]
	want44Err(t, hashZero.call(t, s, "0x7fffffff"), -32002, "local block does not match the Nile genesis identity")
	countReads87(t, b, "head")
	b.head = firstHistoricalHead63(t)
	assertTxPosition90(t, hashZero.call(t, s, "0x0"), zero, 0)
	countReads87(t, b, hashZero.reads...)
}

func TestNileRPCTxPositionParameters90(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	block := syntheticBlock86(t)
	b := &countBackend87{head: block, zero: zero, selected: block}
	s.SetBackend(b)
	for _, q := range positionQueries90(t, block) {
		t.Run(q.method, func(t *testing.T) {
			bad := []string{"[]", "null", fmt.Sprintf("[%q]", q.arg), fmt.Sprintf("[%q,\"0x0\",false]", q.arg)}
			for _, value := range []string{"null", "0", "false", "{}", "[]"} {
				bad = append(bad, "["+value+",\"0x0\"]", fmt.Sprintf("[%q,%s]", q.arg, value))
			}
			for _, index := range []string{"", "0", "0x", "0x00", "0x+1", "0x-1", "0X1", "0x0X1", "0x80000000", "0x100000000", "0x01ffffff", " 0x1", "0x1 ", "0x1\t", "0xg", "0x_1"} {
				bad = append(bad, fmt.Sprintf("[%q,%q]", q.arg, index))
			}
			badSelectors := []string{"", "pending", "latest ", "safe", "0x05b", "5b", "0x8000000000000000", "0x0X5b", "0x+5b"}
			if q.method == txByBlockHash90 {
				badSelectors = []string{"", "latest", q.arg[2:], "0x0X" + q.arg[2:], q.arg + "00", q.arg[:len(q.arg)-1], " " + q.arg,
					q.arg[:len(q.arg)-1] + "g"}
			}
			for _, selector := range badSelectors {
				bad = append(bad, fmt.Sprintf("[%q,\"0x0\"]", selector))
			}
			for _, params := range bad {
				got := rpc44(t, s, "9007199254740993", q.method, params)
				if got.Error == nil || got.Error.Code != -32602 || got.Result != nil ||
					!strings.HasPrefix(got.Error.Message, "invalid params:") {
					t.Errorf("params=%s did not reject with -32602: %s %+v", params, got.Result, got.Error)
				}
				countReads87(t, b)
			}
			q.arg = strings.ToUpper(q.arg) // Block number and hash retain G87's 0X compatibility.
			assertTxPosition90(t, q.call(t, s, "0x1"), block, 1)
			countReads87(t, b, q.reads...)
			assertTxPosition90(t, q.call(t, s, "0x7FFFFFFF"), block, 0x7fffffff)
			countReads87(t, b, q.reads...)

			badConfig := *cfg
			badConfig.ChainID = "mismatch"
			s.cfg = &badConfig
			want44Err(t, q.call(t, s, "0x0"), -32003, "invalid chain identity configuration")
			countReads87(t, b)
			s.cfg = &config.Config{}
			want44Err(t, q.call(t, s, "0x0"), -32601, "method not found: "+q.method)
			countReads87(t, b)
			s.cfg = cfg
			assertTxPosition90(t, q.call(t, s, "0x0"), block, 0)
			countReads87(t, b, q.reads...)
		})
	}
}
