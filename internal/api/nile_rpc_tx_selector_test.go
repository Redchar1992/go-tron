package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
	rpcTx89        = "eth_getTransactionByHash"
	rpcReceipt89   = "eth_getTransactionReceipt"
	rpcNumberID89  = "9007199254740993"
	hashCardinal89 = "invalid params: expected one transaction hash"
	hashFormat89   = "invalid params: transaction hash: want 32-byte hex"
	hashType89     = "invalid params: transaction hash must be a string"
	hashMissing89  = "invalid params: missing transaction hash"
)

type rpcTxBackend89 struct {
	*txTargetBackend79
	zero    *core.Block
	heads   int
	heights []int64
}

func (b *rpcTxBackend89) HeadBlock() *core.Block {
	b.heads++
	return b.block
}

func (b *rpcTxBackend89) BlockByNumber(height int64) (*core.Block, error) {
	b.heights = append(b.heights, height)
	if height != 0 {
		return nil, fmt.Errorf("unexpected height %d", height)
	}
	return b.zero, nil
}

type fixture89 struct {
	*txTargetFixture79
	b *rpcTxBackend89
}

func newFixture89(t *testing.T) fixture89 {
	t.Helper()
	f := newTxTargetFixture79(t)
	zero, err := f.cfg.Genesis.Block()
	if err != nil {
		t.Fatal(err)
	}
	b := &rpcTxBackend89{txTargetBackend79: f.b, zero: zero}
	f.server.SetBackend(b)
	txs := b.block.GetTransactions()
	if len(txs) != 2 || hex.EncodeToString(target53(t, txs[0])) != f.a ||
		hex.EncodeToString(target53(t, txs[1])) != f.winner || f.a == f.winner ||
		txs[0].GetRet()[0].GetContractRet() != core.Transaction_Result_REVERT ||
		txs[1].GetRet()[0].GetContractRet() != core.Transaction_Result_SUCCESS ||
		!bytes.Equal(root53(t, txs), b.block.GetBlockHeader().GetRawData().GetTxTrieRoot()) {
		t.Fatal("synthetic source does not agree with independent A/B order, IDs, outcomes and root")
	}
	t.Logf("unsigned synthetic A=%s (REVERT) B=%s (SUCCESS) block=%s",
		f.a, f.winner, blockID53(t, b.block.GetBlockHeader().GetRawData()))
	return fixture89{f, b}
}

func (f fixture89) reads(t *testing.T, tx, info, legacy []string, heads int, heights ...int64) {
	t.Helper()
	b := f.b
	t.Logf("reads transaction=%v same-receipt=%v legacy-receipt=%v heads=%d heights=%v other=%d",
		b.txIDs, b.infoIDs, b.oldInfoIDs, b.heads, b.heights, b.other)
	if !slices.Equal(b.txIDs, tx) || !slices.Equal(b.infoIDs, info) ||
		!slices.Equal(b.oldInfoIDs, legacy) || b.heads != heads || !slices.Equal(b.heights, heights) || b.other != 0 {
		t.Errorf("unexpected backend reads; want transaction=%v same-receipt=%v legacy=%v heads=%d heights=%v other=0",
			tx, info, legacy, heads, heights)
	}
	b.txIDs, b.infoIDs, b.oldInfoIDs, b.heights = nil, nil, nil, nil
	b.heads, b.other = 0, 0
}

func (f fixture89) success(t *testing.T, method, params, id string) {
	t.Helper()
	got := rpc44(t, f.server, rpcNumberID89, method, params)
	index, outcome := 0, "0x0"
	if id == f.winner {
		index, outcome = 1, "0x1"
	}
	if method == rpcTx89 {
		assertTx53(t, got, f.b.block.Transactions[index], f.b.block, index)
		f.reads(t, []string{id}, nil, nil, 1, 0)
		return
	}
	var receipt map[string]string
	if got.Error != nil || json.Unmarshal(got.Result, &receipt) != nil || len(receipt) != 3 ||
		receipt["transactionHash"] != "0x"+id || receipt["status"] != outcome ||
		receipt["blockNumber"] != fmt.Sprintf("0x%x", f.b.block.GetBlockHeader().GetRawData().GetNumber()) {
		t.Errorf("wrong receipt for ID=%s outcome=%s: %s %+v", id, outcome, got.Result, got.Error)
	}
	f.reads(t, nil, []string{id}, nil, 0)
}

func (f fixture89) failure(t *testing.T, method, params string, code int, message string) {
	t.Helper()
	got := rpc44(t, f.server, rpcNumberID89, method, params)
	f.reads(t, nil, nil, nil, 0)
	if got.Error == nil || got.Error.Code != code || got.Error.Message != message || got.Result != nil {
		t.Errorf("want error %d %q and no result, got %s %+v", code, message, got.Result, got.Error)
	}
}

func TestNileRPCTxSelectorOriginal89(t *testing.T) {
	f := newFixture89(t)
	a, b := "0x"+f.a, "0x"+f.winner
	for _, method := range []string{rpcReceipt89, rpcTx89} {
		t.Run(method, func(t *testing.T) {
			f.success(t, method, fmt.Sprintf("[%q]", a), f.a)
			f.success(t, method, fmt.Sprintf("[%q]", b), f.winner)
			for _, c := range []struct{ name, params, message string }{
				{"A-B", fmt.Sprintf("[%q,%q]", a, b), hashCardinal89},
				{"B-A", fmt.Sprintf("[%q,%q]", b, a), hashCardinal89},
				{"B-B", fmt.Sprintf("[%q,%q]", b, b), hashCardinal89},
				{"B-null", fmt.Sprintf("[%q,null]", b), hashCardinal89},
				{"B-false", fmt.Sprintf("[%q,false]", b), hashCardinal89},
				{"double-prefix", fmt.Sprintf("[%q]", "0x0X"+f.winner), hashFormat89},
				{"trimmed", fmt.Sprintf("[%q]", " "+b+" "), hashFormat89},
			} {
				t.Run(c.name, func(t *testing.T) {
					f.failure(t, method, c.params, -32602, c.message)
				})
			}
			f.success(t, method, fmt.Sprintf("[%q]", f.a), f.a)
			f.success(t, method, fmt.Sprintf("[%q]", "0X"+strings.ToUpper(f.winner)), f.winner)
			f.success(t, method, fmt.Sprintf("[%q]", b), f.winner)
		})
	}
}

func TestNileRPCTxSelectorStrictShape89(t *testing.T) {
	f := newFixture89(t)
	b := f.winner
	for _, method := range []string{rpcTx89, rpcReceipt89} {
		t.Run(method, func(t *testing.T) {
			for _, c := range []struct{ name, params, message string }{
				{"missing", "[]", hashMissing89},
				{"null-params", "null", hashMissing89},
				{"null-value", "[null]", hashFormat89},
				{"number", "[42]", hashType89},
				{"boolean", "[false]", hashType89},
				{"nested-array", "[[]]", hashType89},
				{"nested-object", "[{}]", hashType89},
				{"nil-first-extra", "[null,false]", hashCardinal89},
				{"empty", "[\"\"]", hashFormat89},
				{"empty-prefixed", "[\"0x\"]", hashFormat89},
				{"too-short", fmt.Sprintf("[%q]", b[1:]), hashFormat89},
				{"too-long", fmt.Sprintf("[%q]", b+"00"), hashFormat89},
				{"non-hex", fmt.Sprintf("[%q]", b[:len(b)-1]+"g"), hashFormat89},
				{"prefix-0X0x", fmt.Sprintf("[%q]", "0X0x"+b), hashFormat89},
				{"prefix-0x0x", fmt.Sprintf("[%q]", "0x0x"+b), hashFormat89},
				{"left-space", fmt.Sprintf("[%q]", " "+"0x"+b), hashFormat89},
				{"right-tab", fmt.Sprintf("[%q]", "0x"+b+"\t"), hashFormat89},
				{"inside-space", fmt.Sprintf("[%q]", b[:3]+" "+b[3:]), hashFormat89},
				{"unicode-space", "[\"\\u00a0" + b + "\"]", hashFormat89},
				{"non-ascii-digit", "[\"" + b[1:] + "\\uff10\"]", hashFormat89},
			} {
				t.Run(c.name, func(t *testing.T) {
					f.failure(t, method, c.params, -32602, c.message)
				})
			}
			f.failure(t, method, "{}", -32600, "invalid JSON-RPC request")
			req := fmt.Sprintf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"method\":%q,\"params\":[%q],\"Params\":[%q]}",
				rpcNumberID89, method, f.a, b)
			rec := httptest.NewRecorder()
			f.server.jsonRPCHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(req)))
			t.Logf("%s => %s", req, bytes.TrimSpace(rec.Body.Bytes()))
			var reply rpc44Reply
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &reply) != nil || string(reply.ID) != rpcNumberID89 {
				t.Fatalf("outer decoder changed response or request ID: %s", rec.Body)
			}
			want44Err(t, reply, -32600, "invalid JSON-RPC request")
			f.reads(t, nil, nil, nil, 0)

			f.success(t, method, fmt.Sprintf("[%q]", strings.ToUpper(f.a)), f.a)
			f.success(t, method, fmt.Sprintf("[%q]", "0x"+b), b)
		})
	}
}

func TestNileRPCTxSelectorProfilesAndLegacy89(t *testing.T) {
	f := newFixture89(t)
	b := f.winner
	invalid := *f.cfg
	invalid.ChainID = "wrong"
	for _, cfg := range []*config.Config{&invalid, {Network: "unknown"}} {
		f.server.cfg = cfg
		for _, method := range []string{rpcReceipt89, rpcTx89} {
			f.failure(t, method, fmt.Sprintf("[%q]", "0x"+b), -32003, "invalid chain identity configuration")
		}
	}
	// With no explicit profile, legacy still selects the first parameter,
	// normalizes the old spelling and uses the non-header receipt method.
	f.server.cfg = &config.Config{}
	legacy := fmt.Sprintf("[%q,%q]", " 0x0X"+b+" ", f.a)
	oldReceipt := rpc44(t, f.server, rpcNumberID89, rpcReceipt89, legacy)
	var parsed map[string]string
	if oldReceipt.Error != nil || json.Unmarshal(oldReceipt.Result, &parsed) != nil ||
		parsed["transactionHash"] != "0x"+b || parsed["status"] != "0x1" {
		t.Fatalf("unbound receipt projection changed: %s %+v", oldReceipt.Result, oldReceipt.Error)
	}
	f.reads(t, nil, nil, []string{b}, 0)
	oldTx := rpc44(t, f.server, rpcNumberID89, rpcTx89, legacy)
	assertTx53(t, oldTx, f.b.block.Transactions[1], f.b.block, 0) // Legacy index is zero.
	f.reads(t, []string{b}, nil, nil, 0)

	f.server.cfg = f.cfg
	for _, method := range []string{rpcReceipt89, rpcTx89} {
		f.failure(t, method, legacy, -32602, hashCardinal89)
		f.success(t, method, fmt.Sprintf("[%q]", f.a), f.a)
		f.success(t, method, fmt.Sprintf("[%q]", b), b)
	}
}

func TestNileRPCTxSelectorBoundEvidence89(t *testing.T) {
	f := newFixture89(t)
	a := f.a
	query := fmt.Sprintf("[%q]", "0x"+a)
	original := f.b.rows[a]
	f.b.rows[a] = f.b.rows[f.winner]
	want44Err(t, rpc44(t, f.server, rpcNumberID89, rpcTx89, query), -32013, "local transaction or block conflicts with lookup")
	f.reads(t, []string{a}, nil, nil, 0)
	want44Err(t, rpc44(t, f.server, rpcNumberID89, rpcReceipt89, query), -32006, "local receipt does not match requested transaction")
	f.reads(t, nil, []string{a}, nil, 0)

	noOutcome := proto.CloneOf(original.info)
	noOutcome.Receipt = nil
	f.b.rows[a] = txTargetRecord79{original.tx, noOutcome}
	want44Err(t, rpc44(t, f.server, rpcNumberID89, rpcReceipt89, query), -32007, "explicit transaction execution result is unavailable")
	f.reads(t, nil, []string{a}, nil, 0)

	delete(f.b.rows, a)
	got := rpc44(t, f.server, rpcNumberID89, rpcTx89, query)
	if got.Error != nil || string(got.Result) != "null" {
		t.Fatalf("typed transaction absence should remain null: %s %+v", got.Result, got.Error)
	}
	f.reads(t, []string{a}, nil, nil, 1, 0)
	want44Err(t, rpc44(t, f.server, rpcNumberID89, rpcReceipt89, query), -32603, "could not read selected local receipt")
	f.reads(t, nil, []string{a}, nil, 0)

	f.b.rows[a] = original
	f.b.onRead = func() { f.server.SetBackend(nil); f.server.SetBackend(f.b) }
	want44Err(t, rpc44(t, f.server, rpcNumberID89, rpcTx89, query), -32001, "node state source changed during transaction lookup")
	f.reads(t, []string{a}, nil, nil, 0)
	want44Err(t, rpc44(t, f.server, rpcNumberID89, rpcReceipt89, query), -32001, "node state source changed during receipt lookup")
	f.reads(t, nil, []string{a}, nil, 0)
	f.b.onRead = nil
	for _, method := range []string{rpcTx89, rpcReceipt89} {
		f.success(t, method, query, a)
		f.success(t, method, fmt.Sprintf("[%q]", f.winner), f.winner)
	}
}
