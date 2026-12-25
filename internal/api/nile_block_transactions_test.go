package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type blockTx55Backend struct {
	rpc45Backend
	lookupBlock *core.Block
	lookupTx    *core.Transaction
	lookupID    []byte
	txReads     int
	infoReads   int
	beforeZero  func()
}

func (b *blockTx55Backend) BlockByNumber(n int64) (*core.Block, error) {
	if n == 0 && b.beforeZero != nil {
		b.beforeZero()
	}
	return b.rpc45Backend.BlockByNumber(n)
}

func (b *blockTx55Backend) TransactionByID(id []byte) (*core.Transaction, *core.Block, error) {
	b.txReads++
	if !bytes.Equal(id, b.lookupID) {
		return nil, nil, errors.New("unexpected transaction selector")
	}
	return b.lookupTx, b.lookupBlock, nil
}

func (b *blockTx55Backend) TransactionInfoByID([]byte) (*core.TransactionInfo, error) {
	b.infoReads++
	return nil, errors.New("unexpected receipt lookup")
}

type blockQuery55 struct {
	name, method, selector string
	wantNumbers            []int64
	wantHashes             []string
}

func selectors55(id string, height int64) []blockQuery55 {
	return []blockQuery55{
		{"latest", "eth_getBlockByNumber", "latest", []int64{0}, nil},
		{"height", "eth_getBlockByNumber", fmt.Sprintf("0x%x", height), []int64{height, 0}, nil},
		{"hash", "eth_getBlockByHash", id, []int64{0}, []string{id[2:]}},
	}
}

func (q blockQuery55) call(t *testing.T, s *Server, option string) rpc44Reply {
	t.Helper()
	params := fmt.Sprintf("[%q]", q.selector)
	if option != "" {
		params = fmt.Sprintf("[%q,%s]", q.selector, option)
	}
	return rpc44(t, s, "55", q.method, params)
}

func blocksOnly55(t *testing.T, b *blockTx55Backend, heads int, numbers []int64, hashes []string) {
	t.Helper()
	t.Logf("reads head=%d number=%v hash=%v transaction=%d receipt=%d", b.headReads, b.numbers, b.hashes, b.txReads, b.infoReads)
	if b.headReads != heads || !reflect.DeepEqual(b.numbers, numbers) || !reflect.DeepEqual(b.hashes, hashes) ||
		b.txReads != 0 || b.infoReads != 0 {
		t.Error("unexpected block or transaction reads")
	}
}

func decodeBlock55(t *testing.T, rep rpc44Reply, candidate *core.Block, ts int64) json.RawMessage {
	t.Helper()
	if rep.Error != nil {
		t.Fatalf("want block but got error %+v", rep.Error)
	}
	var got struct {
		Hash, ParentHash, Number, Timestamp string
		Transactions                        json.RawMessage
	}
	raw := candidate.GetBlockHeader().GetRawData()
	if json.Unmarshal(rep.Result, &got) != nil || got.Hash != blockID53(t, raw) ||
		got.ParentHash != "0x"+hex.EncodeToString(raw.GetParentHash()) ||
		got.Number != fmt.Sprintf("0x%x", raw.GetNumber()) || got.Timestamp != fmt.Sprintf("0x%x", ts) ||
		got.Transactions == nil {
		t.Fatalf("wrong block header or missing transactions field: %s", rep.Result)
	}
	return got.Transactions
}

func ids55(t *testing.T, txs []*core.Transaction) []string {
	t.Helper()
	ids := make([]string, len(txs))
	for i, tx := range txs {
		ids[i] = "0x" + hex.EncodeToString(target53(t, tx))
	}
	return ids
}

func assertBlockTx55(t *testing.T, rep rpc44Reply, candidate *core.Block, full bool) []json.RawMessage {
	t.Helper()
	raw := decodeBlock55(t, rep, candidate, candidate.GetBlockHeader().GetRawData().GetTimestamp()/1000)
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil || rows == nil || len(rows) != len(candidate.Transactions) {
		t.Errorf("want %d ordered transactions full=%t, got %s", len(candidate.Transactions), full, raw)
		return rows
	}
	for i, tx := range candidate.Transactions {
		if full {
			assertTx53(t, rpc44Reply{Result: rows[i]}, tx, candidate, i)
			continue
		}
		var got string
		if err := json.Unmarshal(rows[i], &got); err != nil || got != "0x"+hex.EncodeToString(target53(t, tx)) {
			t.Errorf("position %d includes wrong transaction ID: %s", i, rows[i])
		}
	}
	return rows
}

func TestNileRPCBlockTransactionsOriginal(t *testing.T) {
	cfg, zero := nile44(t)
	first, second := newTx53(131), newTx53(163)
	candidate := newTxBlock53(t, []*core.Transaction{first, second})
	id := blockID53(t, candidate.GetBlockHeader().GetRawData())
	s := New(cfg, slog.Default())
	b := &blockTx55Backend{rpc45Backend: rpc45Backend{head: candidate, zero: zero, response: candidate},
		lookupTx: second, lookupBlock: candidate, lookupID: target53(t, second)}
	s.SetBackend(b)
	single := requestTx53(t, s, b.lookupID)
	assertTx53(t, single, second, candidate, 1)
	if b.txReads != 1 || b.infoReads != 0 {
		t.Fatal("single-transaction control failed")
	}
	ids := ids55(t, zero.Transactions)
	if len(ids) != 3 || !bytes.Equal(root53(t, zero.Transactions), zero.GetBlockHeader().GetRawData().TxTrieRoot) {
		t.Fatal("configured genesis oracle must include the three committed transactions")
	}
	t.Logf("genesis root=%x oracle IDs=%q", root53(t, zero.Transactions), ids)

	for _, q := range selectors55(id, 91) {
		for _, mode := range []string{"false", "true"} {
			t.Run(q.name+"/"+mode, func(t *testing.T) {
				b := &blockTx55Backend{rpc45Backend: rpc45Backend{head: candidate, zero: zero, response: candidate}}
				s.SetBackend(b)
				rows := assertBlockTx55(t, q.call(t, s, mode), candidate, mode == "true")
				t.Logf("selector=%s mode=%s expected=2 projected=%d nil=%t", q.name, mode, len(rows), rows == nil)
				if mode == "true" && len(rows) == 2 {
					var got, want map[string]string
					if json.Unmarshal(rows[1], &got) != nil || json.Unmarshal(single.Result, &want) != nil || !reflect.DeepEqual(got, want) {
						t.Error("block transaction projection differs from G53")
					}
				}
				blocksOnly55(t, b, 1, q.wantNumbers, q.wantHashes)
			})
		}
	}
}

func TestNileRPCBlockTransactionsOrderAndOmitted(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	first := newTx53(131)
	second := newTx53(163)
	second.Ret = []*core.Transaction_Result{{ContractRet: core.Transaction_Result_REVERT, Fee: 12}}
	for _, c := range []struct {
		name string
		txs  []*core.Transaction
	}{
		{"original", []*core.Transaction{first, second}},
		{"reversed", []*core.Transaction{second, first}},
	} {
		t.Run(c.name, func(t *testing.T) {
			candidate := newTxBlock53(t, c.txs)
			sel := selectors55(blockID53(t, candidate.GetBlockHeader().GetRawData()), 91)
			for _, q := range []blockQuery55{sel[1], sel[2]} {
				b := &blockTx55Backend{rpc45Backend: rpc45Backend{head: candidate, zero: zero, response: candidate}}
				s.SetBackend(b)
				assertBlockTx55(t, q.call(t, s, ""), candidate, false)
				blocksOnly55(t, b, 1, q.wantNumbers, q.wantHashes)
			}
			b := &blockTx55Backend{rpc45Backend: rpc45Backend{head: candidate, zero: zero, response: candidate}}
			s.SetBackend(b)
			assertBlockTx55(t, sel[2].call(t, s, "true"), candidate, true)
			blocksOnly55(t, b, 1, sel[2].wantNumbers, sel[2].wantHashes)
		})
	}
}

func TestNileRPCBlockTransactionsEmptyAndHeadOnly(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	empty := newTxBlock53(t, nil)
	only := nile45Sample(t)
	withoutCommitment := rpc44Head(7) // G44's unready-history header.
	for _, c := range []struct {
		name      string
		candidate *core.Block
		empty     bool
	}{
		{"verified-empty", empty, true},
		{"known-nonempty-header-only", only, false},
		{"header-without-commitment", withoutCommitment, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			block := c.candidate
			raw := block.GetBlockHeader().GetRawData()
			sels := selectors55(blockID53(t, raw), raw.GetNumber())
			for _, q := range []blockQuery55{sels[1], sels[2]} {
				for _, opt := range []string{"false", "true"} {
					b := &blockTx55Backend{rpc45Backend: rpc45Backend{head: block, zero: zero, response: block}}
					s.SetBackend(b)
					reply := q.call(t, s, opt)
					switch {
					case c.empty:
						assertBlockTx55(t, reply, block, opt == "true")
					case opt == "false":
						if txs := decodeBlock55(t, reply, block, raw.GetTimestamp()/1000); string(txs) != "null" {
							t.Errorf("missing body must not look empty: %s", txs)
						}
					default:
						want44Err(t, reply, -32001, "selected local block transaction body is unavailable")
					}
					blocksOnly55(t, b, 1, q.wantNumbers, q.wantHashes)
				}
			}
		})
	}
}

func TestNileRPCBlockTransactionsGenesis(t *testing.T) {
	cfg, zero := nile44(t)
	h := nile45Sample(t)
	s := New(cfg, slog.Default())
	const genesisID = nileRPCGenesis44
	for _, c := range []struct {
		name, method, selector string
		head, candidate        *core.Block
		heads                  int
		hashes                 []string
		hasBody                bool
	}{
		{"by-number", "eth_getBlockByNumber", "0x0", h, zero, 1, nil, true},
		{"by-hash", "eth_getBlockByHash", genesisID, h, zero, 2, []string{genesisID[2:]}, true},
		{"latest", "eth_getBlockByNumber", "latest", zero, zero, 2, nil, true},
		{"by-hash-selected-head-only", "eth_getBlockByHash", genesisID, h,
			&core.Block{BlockHeader: zero.BlockHeader}, 2, []string{genesisID[2:]}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			q := blockQuery55{method: c.method, selector: c.selector}
			for _, opt := range []string{"false", "true"} {
				b := &blockTx55Backend{rpc45Backend: rpc45Backend{head: c.head, zero: zero, response: c.candidate}}
				s.SetBackend(b)
				reply := q.call(t, s, opt)
				switch {
				case c.hasBody:
					assertBlockTx55(t, reply, zero, opt == "true")
				case opt == "false":
					if txs := decodeBlock55(t, reply, zero, 0); string(txs) != "null" {
						t.Fatal("identity proof must not fill the missing selected body")
					}
				default:
					want44Err(t, reply, -32001, "selected local block transaction body is unavailable")
				}
				blocksOnly55(t, b, c.heads, []int64{0}, c.hashes)
			}
		})
	}
}

func TestNileRPCBlockTransactionsInvalidBody(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, message string
		code          int
		edit          func(*core.Block)
	}{
		{"wrong-root", "invalid or mismatched local block transaction root", -32015,
			func(b *core.Block) { b.BlockHeader.RawData.TxTrieRoot[31] ^= 1 }},
		{"malformed-root-without-body", "invalid or mismatched local block transaction root", -32015,
			func(b *core.Block) { b.Transactions = nil; b.BlockHeader.RawData.TxTrieRoot = make([]byte, 31) }},
		{"nonempty-with-empty-root", "invalid or mismatched local block transaction root", -32015,
			func(b *core.Block) { b.BlockHeader.RawData.TxTrieRoot = make([]byte, 32) }},
		{"stale-order-commitment", "invalid or mismatched local block transaction root", -32015,
			func(b *core.Block) { b.Transactions[0], b.Transactions[1] = b.Transactions[1], b.Transactions[0] }},
		{"mismatched-full-result", "invalid or mismatched local block transaction root", -32015,
			func(b *core.Block) { b.Transactions[1].Ret = []*core.Transaction_Result{{Fee: 12}} }},
		{"missing-raw", "invalid local transaction data", -32014,
			func(b *core.Block) { b.Transactions[1].RawData = nil }},
		{"nil-member", "invalid local transaction data", -32014,
			func(b *core.Block) { b.Transactions[1] = nil }},
		{"invalid-protobuf", "invalid local transaction data", -32014,
			func(b *core.Block) {
				b.Transactions[1].Ret = []*core.Transaction_Result{{AssetIssueID: string([]byte{0xff})}}
			}},
		{"ambiguous-map-order", "original transaction bytes are needed to verify this block root", -32001,
			func(b *core.Block) {
				b.Transactions[1].Ret = []*core.Transaction_Result{{CancelUnfreezeV2Amount: map[string]int64{"a": 4, "b": 9}}}
				b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
			}},
		{"duplicate-id", "duplicate local block transaction ID", -32016,
			func(b *core.Block) {
				b.Transactions[1] = proto.Clone(b.Transactions[0]).(*core.Transaction)
				b.Transactions[1].Ret = []*core.Transaction_Result{{Fee: 12}}
				b.BlockHeader.RawData.TxTrieRoot = root53(t, b.Transactions)
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			candidate := newTxBlock53(t, []*core.Transaction{newTx53(131), newTx53(163)})
			c.edit(candidate)
			q := selectors55(blockID53(t, candidate.GetBlockHeader().GetRawData()), 91)[2]
			for _, opt := range []string{"false", "true"} {
				b := &blockTx55Backend{rpc45Backend: rpc45Backend{head: candidate, zero: zero, response: candidate}}
				s.SetBackend(b)
				want44Err(t, q.call(t, s, opt), c.code, c.message)
				blocksOnly55(t, b, 1, q.wantNumbers, q.wantHashes)
			}
		})
	}
}

func TestNileRPCBlockTransactionsBooleanAndLegacy(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	legacy := New(config.Default(), slog.Default())
	candidate := newTxBlock53(t, []*core.Transaction{newTx53(131), newTx53(163)})
	sels := selectors55(blockID53(t, candidate.GetBlockHeader().GetRawData()), 91)
	for _, q := range []blockQuery55{sels[1], sels[2]} {
		t.Run(q.name, func(t *testing.T) {
			b := &blockTx55Backend{rpc45Backend: rpc45Backend{head: candidate, zero: zero, response: candidate}}
			s.SetBackend(b)
			for _, opt := range []string{"null", "0", "\"false\"", "[]", "{}"} {
				want44Err(t, q.call(t, s, opt), -32602, "invalid params: full transactions must be a boolean")
			}
			blocksOnly55(t, b, 0, nil, nil)
			legacy.SetBackend(b)
			if got := decodeBlock55(t, q.call(t, legacy, "null"), candidate, 273875); string(got) != "[]" {
				t.Error("legacy transaction projection changed")
			}
			if q.name == "height" {
				blocksOnly55(t, b, 1, []int64{91}, nil)
			} else {
				blocksOnly55(t, b, 0, nil, q.wantHashes)
			}
		})
	}
}

func TestNileRPCBlockTransactionsSnapshotAndRebind(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	candidate := newTxBlock53(t, []*core.Transaction{newTx53(131), newTx53(163)})
	oracle := proto.Clone(candidate).(*core.Block)
	q := selectors55(blockID53(t, oracle.GetBlockHeader().GetRawData()), 91)[2]
	t.Run("identity-read-does-not-replace-snapshot", func(t *testing.T) {
		mutable := proto.Clone(oracle).(*core.Block)
		b := &blockTx55Backend{rpc45Backend: rpc45Backend{head: mutable, zero: zero, response: mutable}, beforeZero: func() {
			mutable.Transactions[0], mutable.Transactions[1] = mutable.Transactions[1], mutable.Transactions[0]
			mutable.BlockHeader.RawData.TxTrieRoot = root53(t, mutable.Transactions)
			mutable.BlockHeader.RawData.Timestamp++
		}}
		s.SetBackend(b)
		assertBlockTx55(t, q.call(t, s, "true"), oracle, true)
		blocksOnly55(t, b, 1, q.wantNumbers, q.wantHashes)
	})
	t.Run("source-swapped-and-restored", func(t *testing.T) {
		good := &blockTx55Backend{rpc45Backend: rpc45Backend{head: oracle, zero: zero, response: oracle}}
		stale := &blockTx55Backend{rpc45Backend: rpc45Backend{head: oracle, zero: zero, response: oracle}, beforeZero: func() { s.SetBackend(good) }}
		s.SetBackend(stale)
		want44Err(t, q.call(t, s, "true"), -32001, "node state source changed; retry")
		blocksOnly55(t, stale, 1, q.wantNumbers, q.wantHashes)
		blocksOnly55(t, good, 0, nil, nil)
		assertBlockTx55(t, q.call(t, s, "true"), oracle, true)
		blocksOnly55(t, good, 1, q.wantNumbers, q.wantHashes)
	})
}
