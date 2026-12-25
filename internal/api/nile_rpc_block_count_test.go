package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	countByNumber87 = "eth_getBlockTransactionCountByNumber"
	countByHash87   = "eth_getBlockTransactionCountByHash"
)

type countBackend87 struct {
	head, zero, selected     *core.Block
	targetErr, zeroErr       error
	onHead, onTarget, onZero func()
	mutateRequest            bool
	reads                    []string
}

func (b *countBackend87) HeadBlock() *core.Block {
	b.reads = append(b.reads, "head")
	if b.onHead != nil {
		b.onHead()
	}
	return b.head
}
func (b *countBackend87) BlockByNumber(n int64) (*core.Block, error) {
	b.reads = append(b.reads, fmt.Sprintf("number:%d", n))
	if n == 0 {
		if b.onZero != nil {
			b.onZero()
		}
		return b.zero, b.zeroErr
	}
	if b.onTarget != nil {
		b.onTarget()
	}
	return b.selected, b.targetErr
}
func (b *countBackend87) BlockByID(id []byte) (*core.Block, error) {
	b.reads = append(b.reads, fmt.Sprintf("hash:%x", id))
	if b.mutateRequest && len(id) > 0 {
		id[len(id)-1] ^= 1
	}
	if b.onTarget != nil {
		b.onTarget()
	}
	return b.selected, b.targetErr
}
func (b *countBackend87) Account([]byte) (*core.Account, error) {
	b.reads = append(b.reads, "unexpected account")
	return nil, errors.New("unexpected account read")
}
func (b *countBackend87) TransactionByID([]byte) (*core.Transaction, *core.Block, error) {
	b.reads = append(b.reads, "unexpected transaction")
	return nil, nil, errors.New("unexpected transaction read")
}
func (b *countBackend87) TransactionInfoByID([]byte) (*core.TransactionInfo, error) {
	b.reads = append(b.reads, "unexpected receipt")
	return nil, errors.New("unexpected receipt read")
}

func countReads87(t *testing.T, b *countBackend87, want ...string) {
	t.Helper()
	t.Logf("reads=%v", b.reads)
	if !slices.Equal(b.reads, want) {
		t.Errorf("got reads=%v want=%v", b.reads, want)
	}
	b.reads = nil
}

type countSelector87 struct {
	method, arg string
	reads       []string
}

func countSelectors87(t *testing.T, b *core.Block) []countSelector87 {
	t.Helper()
	h := b.GetBlockHeader().GetRawData()
	byNumber := countSelector87{countByNumber87, fmt.Sprintf("0x%x", h.GetNumber()), []string{"head", fmt.Sprintf("number:%d", h.GetNumber())}}
	if h.GetNumber() > 0 {
		byNumber.reads = append(byNumber.reads, "number:0")
	}
	id := blockID53(t, h)
	return []countSelector87{byNumber, {countByHash87, id, []string{"head", "hash:" + id[2:], "number:0"}}}
}

func TestNileRPCBlockCountOriginal87(t *testing.T) {
	cfg, zero := nile44(t)
	one, historic := firstHistoricalHead63(t), nile45Sample(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, count, id string
		sample          *core.Block
	}{
		{"genesis", "0x3", nileRPCGenesis44, zero},
		{"empty", "0x0", "0x0000000000000001f1b9db4e1f7a39e5bcb4636382f3b24ee38a718e2bd4ddb0", one},
		{"header-only", "", nile45Hash, historic},
	} {
		h := c.sample.GetBlockHeader().GetRawData()
		if blockID53(t, h) != c.id || bytes.Equal(root53(t, c.sample.Transactions), h.GetTxTrieRoot()) != (c.count != "") {
			t.Fatalf("fixture verification failed for %s", c.name)
		}
		for _, q := range countSelectors87(t, c.sample) {
			t.Run(c.name+"/"+q.method, func(t *testing.T) {
				b := &countBackend87{head: c.sample, zero: zero, selected: c.sample}
				s.SetBackend(b)
				readMethod := "eth_getBlockByNumber"
				if q.method == countByHash87 {
					readMethod = "eth_getBlockByHash"
				}
				before := rpc44(t, s, "\"v1-oracle\"", readMethod, fmt.Sprintf("[%q,false]", q.arg))
				var body struct {
					Hash         string
					Transactions json.RawMessage
				}
				if before.Error != nil || json.Unmarshal(before.Result, &body) != nil || body.Hash != c.id {
					t.Fatalf("old v1 selected the wrong block: %s %v", before.Result, before.Error)
				}
				if c.count == "" {
					if string(body.Transactions) != "null" {
						t.Fatalf("expected only a header; got %s", body.Transactions)
					}
				} else {
					want := make([]string, 0, len(c.sample.Transactions))
					for _, tx := range c.sample.Transactions {
						want = append(want, "0x"+hex.EncodeToString(target53(t, tx)))
					}
					var got []string
					if json.Unmarshal(body.Transactions, &got) != nil || got == nil || !slices.Equal(want, got) {
						t.Fatalf("old v1 failed the independent ordered ID oracle: got=%v want=%v", got, want)
					}
				}
				b.reads = nil
				result := rpc44(t, s, "9007199254740993", q.method, fmt.Sprintf("[%q]", q.arg))
				if c.count == "" {
					want44Err(t, result, -32001, "selected local block transaction body is unavailable")
				} else {
					want44String(t, result, c.count)
				}
				countReads87(t, b, q.reads...)
			})
		}
	}
}

func callCount87(t *testing.T, s *Server, q countSelector87) rpc44Reply {
	t.Helper()
	return rpc44(t, s, "\"count\"", q.method, fmt.Sprintf("[%q]", q.arg))
}

func TestNileRPCBlockCountCompleteSnapshots87(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	complete := syntheticBlock86(t)
	b := &countBackend87{head: complete, selected: complete, zero: zero}
	s.SetBackend(b)
	if len(complete.Transactions) != 2 || complete.Transactions[1].Ret[0].GetContractRet() != core.Transaction_Result_REVERT {
		t.Fatal("the two unsigned synthetic transactions must include the failed one")
	}
	for _, q := range countSelectors87(t, complete) {
		readMethod := "eth_getBlockByNumber"
		if q.method == countByHash87 {
			readMethod = "eth_getBlockByHash"
			b.mutateRequest = true
		}
		assertBlockTx55(t, rpc44(t, s, "8", readMethod, fmt.Sprintf("[%q,true]", q.arg)), complete, true)
		countReads87(t, b, q.reads...)
		want44String(t, callCount87(t, s, q), "0x2")
		countReads87(t, b, q.reads...)
	}
	latest := countSelector87{countByNumber87, "latest", nil}
	want44String(t, callCount87(t, s, latest), "0x2")
	countReads87(t, b, "head", "number:0")

	// Selection derives the result before the independent zero read. If a
	// local adapter reuses its selected buffer, it cannot alter the count.
	original := proto.CloneOf(complete)
	b.onZero = func() { complete.Transactions = nil }
	want44String(t, callCount87(t, s, latest), "0x2")
	countReads87(t, b, "head", "number:0")
	b.onZero = nil
	want44Err(t, callCount87(t, s, latest), -32001, "selected local block transaction body is unavailable")
	countReads87(t, b, "head", "number:0")
	b.head, b.selected = original, original
	want44String(t, callCount87(t, s, latest), "0x2")
	countReads87(t, b, "head", "number:0")

	t.Run("genesis-only-one-head", func(t *testing.T) {
		b.head = zero
		want44String(t, callCount87(t, s, latest), "0x3")
		countReads87(t, b, "head", "number:0")
		// The canonical zero read authenticates the source, not a missing
		// body in the selected latest/hash result.
		headerOnly := proto.CloneOf(zero)
		headerOnly.Transactions = nil
		b.head, b.selected = headerOnly, headerOnly
		want44Err(t, callCount87(t, s, latest), -32001, "selected local block transaction body is unavailable")
		countReads87(t, b, "head", "number:0")
		hash := countSelectors87(t, zero)[1]
		want44Err(t, callCount87(t, s, hash), -32001, "selected local block transaction body is unavailable")
		countReads87(t, b, hash.reads...)
		b.head, b.selected = zero, zero
		want44String(t, callCount87(t, s, hash), "0x3")
		countReads87(t, b, hash.reads...)
	})
}

func TestNileRPCBlockCountMalformed87(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	mutate := func(change func(*core.Block)) *core.Block {
		b := syntheticBlock86(t)
		change(b)
		return b
	}
	rowsReordered := mutate(func(b *core.Block) { b.Transactions[0], b.Transactions[1] = b.Transactions[1], b.Transactions[0] })
	badRoot := mutate(func(b *core.Block) { b.BlockHeader.RawData.TxTrieRoot[31] ^= 1 })
	duplicate := mutate(func(b *core.Block) {
		b.Transactions[1].RawData = proto.CloneOf(b.Transactions[0].RawData)
		b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
	})
	badEncoding := mutate(func(b *core.Block) {
		b.Transactions[1].Ret[0].ProtoReflect().SetUnknown([]byte{0x80})
		b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
	})
	badEmptyRoot := mutate(func(b *core.Block) {
		b.Transactions = nil
		b.BlockHeader.RawData.TxTrieRoot = make([]byte, 31)
	})
	noEmptyRoot := mutate(func(b *core.Block) {
		b.Transactions = nil
		b.BlockHeader.RawData.TxTrieRoot = nil
	})
	for _, c := range []struct {
		name, message string
		block         *core.Block
		code          int
	}{
		{"bad-root", "invalid or mismatched local block transaction root", badRoot, -32015},
		{"reordered", "invalid or mismatched local block transaction root", rowsReordered, -32015},
		{"duplicate-with-correct-root", "duplicate local block transaction ID", duplicate, -32016},
		{"bad-nested-wire-with-correct-root", "invalid local transaction data", badEncoding, -32014},
		{"short-empty-root", "invalid or mismatched local block transaction root", badEmptyRoot, -32015},
		{"no-empty-root", "selected local block transaction body is unavailable", noEmptyRoot, -32001},
	} {
		for _, q := range countSelectors87(t, c.block) {
			t.Run(c.name+"/"+q.method, func(t *testing.T) {
				b := &countBackend87{head: c.block, selected: c.block, zero: zero}
				s.SetBackend(b)
				want44Err(t, callCount87(t, s, q), c.code, c.message)
				countReads87(t, b, q.reads...)
			})
		}
	}
}

func TestNileRPCBlockCountSelectorAndSource87(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	block := syntheticBlock86(t)
	b := &countBackend87{head: block, selected: block, zero: zero}
	s.SetBackend(b)
	id := blockID53(t, block.GetBlockHeader().GetRawData())
	wrong := nile45Bytes(t, id[2:])
	wrong[31] ^= 1
	want44Err(t, rpc44(t, s, "1", countByHash87, fmt.Sprintf("[%q]", fmt.Sprintf("0x%x", wrong))),
		-32004, "local block does not match requested height or hash")
	countReads87(t, b, "head", fmt.Sprintf("hash:%x", wrong))
	want44Err(t, rpc44(t, s, "2", countByNumber87, "[\"0x5a\"]"),
		-32004, "local block does not match requested height or hash")
	countReads87(t, b, "head", "number:90")
	alternate := proto.CloneOf(block)
	alternate.BlockHeader.RawData.Timestamp++
	b.selected = alternate
	want44Err(t, rpc44(t, s, "3", countByNumber87, "[\"0x5b\"]"),
		-32004, "selected local block conflicts with the observed Nile head")
	countReads87(t, b, "head", "number:91", "number:0")

	// An adjacent observed head with a different complete parent ID also
	// conflicts; this is not applied to a by-hash side-branch lookup.
	child := proto.CloneOf(block)
	child.BlockHeader.RawData.Number++
	child.BlockHeader.RawData.Timestamp++
	child.BlockHeader.RawData.ParentHash = wrong
	b.head, b.selected = child, block
	want44Err(t, rpc44(t, s, "4", countByNumber87, "[\"0x5b\"]"),
		-32004, "selected local block conflicts with the observed Nile head")
	countReads87(t, b, "head", "number:91", "number:0")
	hash := countSelectors87(t, block)[1]
	want44String(t, callCount87(t, s, hash), "0x2")
	countReads87(t, b, hash.reads...)

	b.head = block
	for _, q := range countSelectors87(t, block) {
		t.Run(q.method, func(t *testing.T) {
			b.targetErr = errors.New("synthetic private storage detail")
			want44Err(t, callCount87(t, s, q), -32603, "could not read selected local block")
			countReads87(t, b, q.reads[:2]...)
			b.targetErr, b.selected = nil, nil
			want44Err(t, callCount87(t, s, q), -32001, "selected local block is unavailable")
			countReads87(t, b, q.reads[:2]...)
			b.selected = block

			conflictingZero := proto.CloneOf(zero)
			conflictingZero.BlockHeader.RawData.Timestamp++
			b.zero = conflictingZero
			want44Err(t, callCount87(t, s, q), -32002, "local block does not match the Nile genesis identity")
			countReads87(t, b, q.reads...)
			b.zero = zero

			other := &countBackend87{head: block, selected: block, zero: zero}
			b.onTarget = func() { s.SetBackend(other); s.SetBackend(b) }
			want44Err(t, callCount87(t, s, q), -32001, "node state source changed; retry")
			countReads87(t, b, q.reads...)
			countReads87(t, other)
			b.onTarget = nil

			s.SetBackend(nil)
			want44Err(t, callCount87(t, s, q), -32001, "selected local block is unavailable")
			countReads87(t, b)
			s.SetBackend(b)
			want44String(t, callCount87(t, s, q), "0x2")
			countReads87(t, b, q.reads...)
		})
	}
}

func TestNileRPCBlockCountStrictParams87(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	block := syntheticBlock86(t)
	b := &countBackend87{head: block, selected: block, zero: zero}
	s.SetBackend(b)
	hash := blockID53(t, block.GetBlockHeader().GetRawData())
	for _, method := range []string{countByNumber87, countByHash87} {
		bad := []string{"[]", "null", "[null]", "[false]", "[123]", "[\"\"]"}
		if method == countByNumber87 {
			bad = append(bad, "[\"latest\",false]", "[\"pending\"]", "[\"finalized\"]", "[\"earliest\"]",
				"[\"5b\"]", "[\"0x05b\"]", "[\"0x+5b\"]", "[\"0x-0\"]", "[\" 0x5b\"]", "[\"0x8000000000000000\"]", "[\"0x0X5b\"]")
		} else {
			for _, value := range []string{hash[2:], "0x0X" + hash[2:], "0x" + hash[3:], hash + "00", hash[:len(hash)-1] + "g", "latest"} {
				bad = append(bad, fmt.Sprintf("[%q]", value))
			}
			bad = append(bad, fmt.Sprintf("[%q,false]", hash))
		}
		for _, params := range bad {
			got := rpc44(t, s, "9007199254740993", method, params)
			if got.Error == nil || got.Error.Code != -32602 || got.Result != nil ||
				!strings.HasPrefix(got.Error.Message, "invalid params:") {
				t.Errorf("method=%s params=%s did not reject before read: %+v", method, params, got.Error)
			}
			countReads87(t, b)
		}
		want44Err(t, rpc44(t, s, "73", method, "{}"), -32600, "invalid JSON-RPC request")
		countReads87(t, b)
	}
	req := fmt.Sprintf("{\"jsonrpc\":\"2.0\",\"id\":9007199254740993,\"method\":%q,\"params\":[\"latest\"],\"Params\":[\"0x5b\"]}", countByNumber87)
	r := httptest.NewRecorder()
	s.jsonRPCHandler().ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(req)))
	t.Logf("%s => %s", req, bytes.TrimSpace(r.Body.Bytes()))
	var got rpc44Reply
	if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &got) != nil || string(got.ID) != "9007199254740993" {
		t.Fatalf("outer decoder changed the request ID or error transport: %s", r.Body)
	}
	want44Err(t, got, -32600, "invalid JSON-RPC request")
	countReads87(t, b)

	for _, q := range []countSelector87{
		{countByNumber87, "0X5B", []string{"head", "number:91", "number:0"}},
		{countByHash87, strings.ToUpper(hash), []string{"head", "hash:" + hash[2:], "number:0"}},
	} {
		want44String(t, callCount87(t, s, q), "0x2")
		countReads87(t, b, q.reads...)
	}
	max := proto.CloneOf(block)
	max.BlockHeader.RawData.Number = 1<<63 - 1
	b.head, b.selected = max, max
	want44String(t, rpc44(t, s, "10", countByNumber87, "[\"0x7FFFFFFFFFFFFFFF\"]"), "0x2")
	countReads87(t, b, "head", "number:9223372036854775807", "number:0")
}

func TestNileRPCBlockCountProfiles87(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	b := &countBackend87{head: zero, zero: zero, selected: zero}
	s.SetBackend(b)
	invalid := *cfg
	invalid.ChainID = "wrong"
	for _, c := range []struct {
		cfg  *config.Config
		code int
	}{
		{&config.Config{}, -32601},
		{nil, -32003},
		{&invalid, -32003},
		{&config.Config{Network: "unknown"}, -32003},
	} {
		s.cfg = c.cfg
		for _, q := range countSelectors87(t, zero) {
			want := "invalid chain identity configuration"
			if c.code == -32601 {
				want = "method not found: " + q.method
			}
			want44Err(t, callCount87(t, s, q), c.code, want)
			countReads87(t, b)
		}
	}
	s.cfg = cfg
	for _, q := range countSelectors87(t, zero) {
		want44String(t, callCount87(t, s, q), "0x3")
		countReads87(t, b, q.reads...)
	}
}
