package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	fullByNumber92 = "eth_getBlockByNumber"
	fullByHash92   = "eth_getBlockByHash"
	rpcID92        = "9007199254740993"
	blockArity92   = "invalid params: expected at most a block selector and a full transactions flag"
	blockHash92    = "invalid params: block hash must be 32-byte hex"
)

type fullBlockBackend92 struct {
	*blockTargetBackend80
	head  *core.Block
	reads []string
}

func (b *fullBlockBackend92) HeadBlock() *core.Block {
	b.reads = append(b.reads, "head")
	return b.head
}

func (b *fullBlockBackend92) BlockByNumber(n int64) (*core.Block, error) {
	b.reads = append(b.reads, fmt.Sprintf("number:%d", n))
	return b.blockTargetBackend80.BlockByNumber(n)
}

func (b *fullBlockBackend92) BlockByID(id []byte) (*core.Block, error) {
	b.reads = append(b.reads, fmt.Sprintf("hash:%x", id))
	return b.blockTargetBackend80.BlockByID(id)
}

type blockFixture92 struct {
	s                     *Server
	backend               *fullBlockBackend92
	one, two, three, side *core.Block
	id1, id2, id3, sideID string
}

func newBlockFixture92(t *testing.T) blockFixture92 {
	t.Helper()
	cfg, zero := nile44(t)
	archive := historicalBlocks80(t)
	one, two, three := archive[0], archive[1], archive[2]
	for _, b := range archive {
		if !bytes.Equal(root53(t, nil), b.GetBlockHeader().GetRawData().GetTxTrieRoot()) {
			t.Fatal("archive must have a verified empty commitment")
		}
	}
	side := proto.CloneOf(one)
	side.Transactions = []*core.Transaction{newTx53(922)}
	side.BlockHeader.RawData.TxTrieRoot = root53(t, side.Transactions)
	side.BlockHeader.RawData.Timestamp++
	id := func(b *core.Block) string { return blockID53(t, b.GetBlockHeader().GetRawData()) }
	id1, id2, id3, sideID := id(one), id(two), id(three), id(side)
	if id1 == sideID || id1[:18] != sideID[:18] || !bytes.Equal(side.BlockHeader.RawData.ParentHash, one.BlockHeader.RawData.ParentHash) {
		t.Fatal("synthetic fork must have a distinct full ID at height one, anchored to the same genesis")
	}
	t.Logf("archive #1=%s (0 rows); unsigned synthetic fork #1=%s (1 row %x); #2=%s #3=%s", id1, sideID,
		target53(t, side.Transactions[0]), id2, id3)
	backend := &fullBlockBackend92{
		blockTargetBackend80: &blockTargetBackend80{
			byNum:  map[int64]*core.Block{0: zero, 1: one, 2: two, 3: three},
			byHash: map[string]*core.Block{id(zero)[2:]: zero, id1[2:]: one, id2[2:]: two, id3[2:]: three, sideID[2:]: side},
		},
		head: three,
	}
	s := New(cfg, slog.Default())
	s.SetBackend(backend)
	return blockFixture92{s, backend, one, two, three, side, id1, id2, id3, sideID}
}

func (f blockFixture92) gotReads(t *testing.T, want ...string) {
	t.Helper()
	b := f.backend
	t.Logf("backend reads=%v other=%d", b.reads, b.other)
	if !slices.Equal(b.reads, want) || b.other != 0 {
		t.Errorf("wanted reads=%v other=0", want)
	}
	b.reads, b.numbers, b.ids, b.other = nil, nil, nil, 0
}

func (f blockFixture92) call(t *testing.T, method, params string) rpc44Reply {
	t.Helper()
	return rpc44(t, f.s, rpcID92, method, params)
}

func (f blockFixture92) bad(t *testing.T, method, params string, code int, message string) {
	t.Helper()
	reply := f.call(t, method, params)
	f.gotReads(t)
	want44Err(t, reply, code, message)
}

func (f blockFixture92) good(t *testing.T, method, params string, b *core.Block, full bool, reads ...string) {
	t.Helper()
	reply := f.call(t, method, params)
	f.gotReads(t, reads...)
	assertBlockTx55(t, reply, b, full)
}

func TestNileRPCFullBlockSelectorOriginal92(t *testing.T) {
	f := newBlockFixture92(t)
	for _, c := range []struct{ name, method, params, message string }{
		{"two-heights", fullByNumber92, "[\"0x1\",false,\"0x2\"]", blockArity92},
		{"reversed-heights", fullByNumber92, "[\"0x2\",false,\"0x1\"]", blockArity92},
		{"height-repeated", fullByNumber92, "[\"0x1\",false,\"0x1\"]", blockArity92},
		{"latest-extra", fullByNumber92, "[\"latest\",true,\"0x1\"]", blockArity92},
		{"two-hashes", fullByHash92, fmt.Sprintf("[%q,false,%q]", f.id1, f.id2), blockArity92},
		{"two-forks", fullByHash92, fmt.Sprintf("[%q,true,%q]", f.id1, f.sideID), blockArity92},
		{"reversed-fork", fullByHash92, fmt.Sprintf("[%q,true,%q]", f.sideID, f.id1), blockArity92},
		{"double-prefix", fullByHash92, fmt.Sprintf("[%q,true]", "0x0X"+f.sideID[2:]), blockHash92},
		{"full-repeated", fullByHash92, fmt.Sprintf("[%q,true,true]", f.sideID), blockArity92},
		{"multiple-extra", fullByHash92, fmt.Sprintf("[%q,false,%q,null]", f.id2, f.id1), blockArity92},
	} {
		t.Run(c.name, func(t *testing.T) { f.bad(t, c.method, c.params, -32602, c.message) })
	}
	for _, c := range []struct {
		name, method, params string
		block                *core.Block
		full                 bool
		reads                []string
	}{
		{"single-height", fullByNumber92, "[\"0x1\"]", f.one, false, []string{"head", "number:1", "number:0"}},
		{"empty-vector", fullByNumber92, "[]", f.three, false, []string{"head", "number:0"}},
		{"bare-hash", fullByHash92, fmt.Sprintf("[%q,false]", f.id1[2:]), f.one, false, []string{"head", "hash:" + f.id1[2:], "number:0"}},
		{"prefixed-hash", fullByHash92, fmt.Sprintf("[%q,false]", f.id2), f.two, false, []string{"head", "hash:" + f.id2[2:], "number:0"}},
		{"uppercase-prefix", fullByHash92, fmt.Sprintf("[%q,true]", "0X"+strings.ToUpper(f.sideID[2:])), f.side, true, []string{"head", "hash:" + f.sideID[2:], "number:0"}},
	} {
		t.Run(c.name, func(t *testing.T) { f.good(t, c.method, c.params, c.block, c.full, c.reads...) })
	}
}

func TestNileRPCFullBlockSelectorMalformed92(t *testing.T) {
	f := newBlockFixture92(t)
	const fullType = "invalid params: full transactions must be a boolean"
	for _, c := range []struct{ name, method, selector string }{
		{"height", fullByNumber92, "\"0x1\""},
		{"hash", fullByHash92, fmt.Sprintf("%q", f.sideID)},
	} {
		for _, extra := range []string{"null", "true", "[]", "{}", "\"extra\""} {
			t.Run(c.name+"/extra-"+extra, func(t *testing.T) {
				f.bad(t, c.method, "["+c.selector+",false,"+extra+"]", -32602, blockArity92)
			})
		}
		for _, badFull := range []string{"null", "1", "\"true\"", "[]", "{}"} {
			t.Run(c.name+"/bad-full-"+badFull, func(t *testing.T) {
				f.bad(t, c.method, "["+c.selector+","+badFull+"]", -32602, fullType)
				f.bad(t, c.method, "["+c.selector+","+badFull+",null]", -32602, fullType)
			})
		}
		f.bad(t, c.method, "{}", -32600, "invalid JSON-RPC request")
	}
	for _, c := range []struct{ value, message string }{
		{"null", "invalid params: block number is not a quantity"},
		{"123", "invalid params: block number must be a string"},
		{"[]", "invalid params: block number must be a string"},
		{"\"0x01\"", "invalid params: block number is not a quantity"},
		{"\"0x0X1\"", "invalid params: block number is not a quantity"},
		{"\"0x8000000000000000\"", "invalid params: block number is not a quantity"},
	} {
		f.bad(t, fullByNumber92, "["+c.value+",false]", -32602, c.message)
	}
	for _, params := range []string{"[]", "null"} {
		f.bad(t, fullByHash92, params, -32602, "invalid params: missing block hash")
	}
	for _, value := range []string{"null", "42", "false", "{}", "[]"} {
		msg := "invalid params: block hash must be a string"
		if value == "null" {
			msg = blockHash92
		}
		f.bad(t, fullByHash92, "["+value+"]", -32602, msg)
	}
	for _, value := range []string{
		"", "0x", "0X0x" + f.sideID[2:], "0x0x" + f.sideID[2:], "0X0X" + f.sideID[2:],
		" " + f.sideID, f.sideID + " ", f.sideID[:8] + " " + f.sideID[8:], f.sideID + "\t",
		f.sideID[:len(f.sideID)-1], f.sideID + "00", f.sideID[:len(f.sideID)-1] + "g",
		f.sideID[:len(f.sideID)-1] + "０",
	} {
		params, err := json.Marshal([]string{value})
		if err != nil {
			t.Fatal(err)
		}
		f.bad(t, fullByHash92, string(params), -32602, blockHash92)
	}
}

func callRawBlock92(t *testing.T, f blockFixture92, raw string) rpc44Reply {
	t.Helper()
	rec := httptest.NewRecorder()
	f.s.jsonRPCHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(raw)))
	t.Logf("%s => %s", raw, bytes.TrimSpace(rec.Body.Bytes()))
	var reply rpc44Reply
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &reply) != nil ||
		reply.JSONRPC != "2.0" || string(reply.ID) != rpcID92 || (reply.Result == nil) == (reply.Error == nil) {
		t.Fatalf("bad response envelope: %s", rec.Body)
	}
	return reply
}

func TestNileRPCFullBlockSelectorCompatibility92(t *testing.T) {
	f := newBlockFixture92(t)
	omitted := fmt.Sprintf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"method\":%q}", rpcID92, fullByNumber92)
	assertBlockTx55(t, callRawBlock92(t, f, omitted), f.three, false)
	f.gotReads(t, "head", "number:0")
	for _, c := range []struct {
		params string
		full   bool
	}{
		{"null", false},
		{"[\"latest\"]", false},
		{"[\"pending\"]", false},
		{"[\"latest\",true]", true},
		{"[\"pending\",false]", false},
	} {
		f.good(t, fullByNumber92, c.params, f.three, c.full, "head", "number:0")
	}
	duplicate := fmt.Sprintf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"method\":%q,\"params\":[%q,true],\"Params\":[%q,true]}",
		rpcID92, fullByHash92, f.id1, f.sideID)
	want44Err(t, callRawBlock92(t, f, duplicate), -32600, "invalid JSON-RPC request")
	f.gotReads(t)

	for _, id := range []string{f.id1, f.sideID} {
		b := f.one
		if id == f.sideID {
			b = f.side
		}
		// After rejecting an ambiguous query, recover the independently
		// chosen block and verify both original transaction projections.
		f.good(t, fullByHash92, fmt.Sprintf("[%q,false]", id), b, false, "head", "hash:"+id[2:], "number:0")
		f.good(t, fullByHash92, fmt.Sprintf("[%q,true]", id), b, true, "head", "hash:"+id[2:], "number:0")
	}
	f.good(t, fullByNumber92, "[\"0X2\",true]", f.two, true, "head", "number:2", "number:0")

	// The new whole-block tightening must not broaden the independent G87
	// number/hash count or G90 position selector contracts.
	const prefixed = "invalid params: block hash must be a prefixed 32-byte hex value"
	const quantityOrLatest = "invalid params: expected a block quantity or latest"
	f.bad(t, countByHash87, fmt.Sprintf("[%q]", f.sideID[2:]), -32602, prefixed)
	f.bad(t, txByBlockHash90, fmt.Sprintf("[%q,\"0x0\"]", f.sideID[2:]), -32602, prefixed)
	f.bad(t, countByNumber87, "[\"pending\"]", -32602, quantityOrLatest)
	f.bad(t, txByBlockNum90, "[\"pending\",\"0x0\"]", -32602, quantityOrLatest)
}

func TestNileRPCFullBlockSelectorScope92(t *testing.T) {
	f := newBlockFixture92(t)
	nile := f.s.cfg
	bad := *nile
	bad.ChainID = "wrong"
	for _, cfg := range []*config.Config{&bad, {Network: "unknown"}} {
		f.s.cfg = cfg
		f.bad(t, fullByNumber92, "[\"0x1\",false]", -32003, "invalid chain identity configuration")
		f.bad(t, fullByHash92, fmt.Sprintf("[%q,true]", f.sideID), -32003, "invalid chain identity configuration")
	}

	// Legacy remains permissive and still uses the original unbound
	// projection (an empty transactions field and native milliseconds).
	for _, legacy := range []*config.Config{nil, {}} {
		f.s.cfg = legacy
		reply := f.call(t, fullByNumber92, "[\"0x1\",false,\"0x2\"]")
		h := f.one.BlockHeader.RawData
		want45(t, reply, "0x1", f.id1, "0x"+config.NileGenesisID, fmt.Sprintf("0x%x", h.GetTimestamp()), "[]")
		f.gotReads(t, "head", "number:1")
		reply = f.call(t, fullByHash92, fmt.Sprintf("[%q,true,%q]", "0x0X"+f.sideID[2:], f.id1))
		h = f.side.BlockHeader.RawData
		want45(t, reply, "0x1", f.sideID, "0x"+config.NileGenesisID, fmt.Sprintf("0x%x", h.GetTimestamp()), "[]")
		f.gotReads(t, "hash:"+f.sideID[2:])
	}

	f.s.cfg = nile
	f.good(t, fullByNumber92, "[\"0x1\",false]", f.one, false, "head", "number:1", "number:0")
	f.good(t, fullByHash92, fmt.Sprintf("[%q,true]", f.sideID), f.side, true, "head", "hash:"+f.sideID[2:], "number:0")
}
