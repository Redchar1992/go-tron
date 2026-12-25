package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type txHash53Backend struct {
	head, zero, containing *core.Block
	row                    *core.Transaction
	err, zeroErr           error
	onRead                 func([]byte)
	onHead, onZero         func()
	targets                []string
	heads, zeros, other    int
}

func (b *txHash53Backend) HeadBlock() *core.Block {
	b.heads++
	if b.onHead != nil {
		b.onHead()
	}
	return b.head
}
func (b *txHash53Backend) Account([]byte) (*core.Account, error) {
	b.other++
	return nil, errors.New("unexpected account lookup")
}
func (b *txHash53Backend) BlockByNumber(n int64) (*core.Block, error) {
	if n != 0 {
		b.other++
		return nil, errors.New("unexpected block search")
	}
	b.zeros++
	if b.onZero != nil {
		b.onZero()
	}
	return b.zero, b.zeroErr
}
func (b *txHash53Backend) TransactionByID(id []byte) (*core.Transaction, *core.Block, error) {
	b.targets = append(b.targets, hex.EncodeToString(id))
	if b.onRead != nil {
		b.onRead(id)
	}
	return b.row, b.containing, b.err
}
func (b *txHash53Backend) TransactionInfoByID([]byte) (*core.TransactionInfo, error) {
	b.other++
	return nil, errors.New("unexpected receipt lookup")
}

func marshal53(t *testing.T, v proto.Message) []byte {
	t.Helper()
	p, err := (proto.MarshalOptions{Deterministic: true}).Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func target53(t *testing.T, tx *core.Transaction) []byte {
	h := sha256.Sum256(marshal53(t, tx.GetRawData()))
	return h[:]
}

func blockID53(t *testing.T, raw *core.BlockHeaderRaw) string {
	id := sha256.Sum256(marshal53(t, raw))
	binary.BigEndian.PutUint64(id[:8], uint64(raw.GetNumber()))
	return "0x" + hex.EncodeToString(id[:])
}

// Test-only reference fold: hash full encoded messages, pair left then right,
// carry an odd leaf forward. Not derived from a response or block.CalcTxTrieRoot.
func root53(t *testing.T, txs []*core.Transaction) []byte {
	t.Helper()
	if len(txs) == 0 {
		return make([]byte, 32)
	}
	var level [][32]byte
	for _, tx := range txs {
		level = append(level, sha256.Sum256(marshal53(t, tx)))
	}
	for len(level) > 1 {
		var next [][32]byte
		for i := 0; i < len(level); i += 2 {
			h := level[i]
			if i+1 < len(level) {
				var pair [64]byte
				copy(pair[:32], h[:])
				copy(pair[32:], level[i+1][:])
				h = sha256.Sum256(pair[:])
			}
			next = append(next, h)
		}
		level = next
	}
	return level[0][:]
}

func newTx53(n int64) *core.Transaction {
	return &core.Transaction{RawData: &core.TransactionRaw{Timestamp: n}}
}

func newTxBlock53(t *testing.T, txs []*core.Transaction) *core.Block {
	return &core.Block{Transactions: txs, BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
		Number: 91, Timestamp: 273875, TxTrieRoot: root53(t, txs),
	}}}
}

func requestTx53(t *testing.T, s *Server, id []byte) rpc44Reply {
	t.Helper()
	return rpc44(t, s, "20", "eth_getTransactionByHash", receipt48Param(id))
}

func assertTx53(t *testing.T, rep rpc44Reply, tx *core.Transaction, containing *core.Block, index int) {
	t.Helper()
	var got map[string]string
	h := containing.GetBlockHeader().GetRawData()
	wantHash := "0x" + hex.EncodeToString(target53(t, tx))
	if rep.Error != nil || json.Unmarshal(rep.Result, &got) != nil || len(got) != 5 ||
		got["hash"] != wantHash || got["blockHash"] != blockID53(t, h) ||
		got["blockNumber"] != fmt.Sprintf("0x%x", h.GetNumber()) ||
		got["transactionIndex"] != fmt.Sprintf("0x%x", index) ||
		got["input"] != "0x"+hex.EncodeToString(marshal53(t, tx)) {
		t.Errorf("expected target=%s block=%s root=%x index=%d; result=%s error=%+v",
			wantHash, blockID53(t, h), h.GetTxTrieRoot(), index, rep.Result, rep.Error)
	}
}

func assertTxError53(t *testing.T, rep rpc44Reply, code int, message string) {
	t.Helper()
	if rep.Error == nil || rep.Result != nil || rep.Error.Code != code || rep.Error.Message != message {
		t.Errorf("want only public error %d %q; result=%s error=%+v", code, message, rep.Result, rep.Error)
	}
}

func TestNileRPCTransactionHashOriginal(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	first, second := newTx53(131), newTx53(163)
	id := target53(t, second)
	for _, name := range []string{
		"second", "different-row", "absent-in-block", "duplicate", "different-full-data", "wrong-root", "read-fault", "restored-first",
	} {
		t.Run(name, func(t *testing.T) {
			row, txs := second, []*core.Transaction{first, second}
			var readErr error
			switch name {
			case "different-row":
				row = first
			case "absent-in-block":
				txs = []*core.Transaction{first}
			case "duplicate":
				txs = []*core.Transaction{second, second}
			case "different-full-data":
				row = proto.Clone(second).(*core.Transaction)
				row.Ret = []*core.Transaction_Result{{Fee: 12}}
				if !bytes.Equal(target53(t, row), id) || proto.Equal(row, second) {
					t.Fatal("control must only change the full encoded transaction")
				}
			case "read-fault":
				row, readErr = nil, errors.New("private read fault")
			case "restored-first":
				txs = []*core.Transaction{second, first}
			}
			containing := newTxBlock53(t, txs)
			if name == "wrong-root" {
				containing.BlockHeader.RawData.TxTrieRoot[31] ^= 1
			}
			b := &txHash53Backend{head: containing, zero: zero, containing: containing, row: row, err: readErr}
			s.SetBackend(b)
			rep := requestTx53(t, s, id)
			t.Logf("case=%s target=%x headerRoot=%x oracleRoot=%x txReads=%v headReads=%d zeroReads=%d other=%d",
				name, id, containing.GetBlockHeader().GetRawData().GetTxTrieRoot(), root53(t, txs), b.targets, b.heads, b.zeros, b.other)
			switch name {
			case "second":
				assertTx53(t, rep, second, containing, 1)
			case "restored-first":
				assertTx53(t, rep, second, containing, 0)
			case "read-fault":
				assertTxError53(t, rep, -32603, "could not read selected local transaction")
			default:
				assertTxError53(t, rep, -32013, "local transaction or block conflicts with lookup")
			}
			if len(b.targets) != 1 || b.targets[0] != hex.EncodeToString(id) || b.other != 0 {
				t.Fatalf("unexpected reads: %v, other=%d", b.targets, b.other)
			}
		})
	}
}

func positiveTxBackend53(t *testing.T, zero *core.Block) *txHash53Backend {
	t.Helper()
	txs := []*core.Transaction{newTx53(131), newTx53(163), newTx53(197)}
	txs[1].Ret = []*core.Transaction_Result{{Fee: 12, ContractRet: core.Transaction_Result_REVERT}}
	candidate := newTxBlock53(t, txs)
	return &txHash53Backend{head: candidate, zero: zero, containing: candidate, row: proto.Clone(txs[1]).(*core.Transaction)}
}

func callsTx53(t *testing.T, b *txHash53Backend, id []byte, tx, head, zero int) {
	t.Helper()
	t.Logf("reads transaction=%d head=%d zero=%d other=%d target=%x", len(b.targets), b.heads, b.zeros, b.other, id)
	if len(b.targets) != tx || b.heads != head || b.zeros != zero || b.other != 0 {
		t.Fatalf("wanted reads transaction=%d head=%d zero=%d and no fallback", tx, head, zero)
	}
	for _, got := range b.targets {
		if got != hex.EncodeToString(id) {
			t.Fatal("backend did not receive the original target")
		}
	}
}

func TestNileRPCTransactionHashPositions(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for i, name := range []string{"first", "middle", "last"} {
		t.Run(name, func(t *testing.T) {
			b := positiveTxBackend53(t, zero)
			selected := b.containing.Transactions[i]
			b.row = proto.Clone(selected).(*core.Transaction)
			id := target53(t, selected)
			s.SetBackend(b)
			raw := b.containing.GetBlockHeader().GetRawData()
			seconds := proto.Clone(raw).(*core.BlockHeaderRaw)
			seconds.Timestamp /= 1000
			if blockID53(t, raw) == blockID53(t, seconds) {
				t.Fatal("test must distinguish the native header from a seconds projection")
			}
			if !bytes.Equal(root53(t, b.containing.Transactions), raw.GetTxTrieRoot()) {
				t.Fatal("independent root changed")
			}
			t.Logf("oracle root=%x block=%s seconds-not-id=%s index=%d", raw.GetTxTrieRoot(), blockID53(t, raw), blockID53(t, seconds), i)
			assertTx53(t, requestTx53(t, s, id), selected, b.containing, i)
			callsTx53(t, b, id, 1, 1, 1)
		})
	}
}

func TestNileRPCTransactionHashRejectedEvidence(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, message string
		code          int
		edit          func(*txHash53Backend)
	}{
		{"nil", "selected local transaction or block is unavailable", -32001, func(b *txHash53Backend) { b.row, b.containing = nil, nil }},
		{"no-containing", "selected local transaction or block is unavailable", -32001, func(b *txHash53Backend) { b.containing = nil }},
		{"no-row-raw", "invalid local transaction data", -32014, func(b *txHash53Backend) { b.row.RawData = nil }},
		{"no-header", "invalid local block header", -32005, func(b *txHash53Backend) { b.containing.BlockHeader = nil }},
		{"negative-height", "invalid local block header", -32005, func(b *txHash53Backend) { b.containing.BlockHeader.RawData.Number = -1 }},
		{"negative-time", "invalid local block header", -32005, func(b *txHash53Backend) { b.containing.BlockHeader.RawData.Timestamp = -1 }},
		{"unencodable-row", "invalid local transaction data", -32014, func(b *txHash53Backend) {
			b.row.Ret[0].AssetIssueID = string([]byte{0xff})
		}},
		{"other-member-unencodable", "invalid local transaction data", -32014, func(b *txHash53Backend) {
			b.containing.Transactions[0].Ret = []*core.Transaction_Result{{AssetIssueID: string([]byte{0xff})}}
		}},
		{"nil-member", "invalid local transaction data", -32014, func(b *txHash53Backend) { b.containing.Transactions[0] = nil }},
		{"unordered-map-in-root", "original transaction bytes are needed to verify this block root", -32001, func(b *txHash53Backend) {
			b.containing.Transactions[0].Ret = []*core.Transaction_Result{{CancelUnfreezeV2Amount: map[string]int64{"a": 1, "z": 2}}}
			b.containing.BlockHeader.RawData.TxTrieRoot = root53(t, b.containing.Transactions)
		}},
		{"changed-order-stale-root", "local transaction or block conflicts with lookup", -32013, func(b *txHash53Backend) {
			rows := b.containing.Transactions
			rows[0], rows[2] = rows[2], rows[0]
		}},
		{"bad-height-one-parent", "local block does not match the Nile genesis identity", -32002,
			func(b *txHash53Backend) { b.containing.BlockHeader.RawData.Number = 1 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := positiveTxBackend53(t, zero)
			id := target53(t, b.row)
			c.edit(b)
			s.SetBackend(b)
			assertTxError53(t, requestTx53(t, s, id), c.code, c.message)
			callsTx53(t, b, id, 1, 0, 0)
		})
	}
}

func TestNileRPCTransactionHashAbsenceAndFaults(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, message string
		cause         error
		code          int
	}{
		{"known-absence", "", fmt.Errorf("private context: %w", db.ErrNotFound), 0},
		{"wrong-sentinel-text", "could not read selected local transaction", errors.New(db.ErrNotFound.Error()), -32603},
		{"ambiguous-manager-absence", "could not read selected local transaction", errors.New("manager: transaction not retained"), -32603},
		{"mixed-error", "could not read selected local transaction", errors.Join(db.ErrNotFound, io.ErrUnexpectedEOF), -32603},
		{"closed", "selected local transaction or block is unavailable", db.ErrClosed, -32001},
		{"error-with-row", "local transaction or block conflicts with lookup", db.ErrNotFound, -32013},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := positiveTxBackend53(t, zero)
			id := target53(t, b.row)
			if c.name != "error-with-row" {
				b.row, b.containing = nil, nil
			}
			b.err = c.cause
			s.SetBackend(b)
			got := requestTx53(t, s, id)
			if c.code == 0 {
				if got.Error != nil || string(got.Result) != "null" {
					t.Fatalf("confirmed absence must be null: %s %+v", got.Result, got.Error)
				}
				callsTx53(t, b, id, 1, 1, 1)
			} else {
				assertTxError53(t, got, c.code, c.message)
				callsTx53(t, b, id, 1, 0, 0)
			}
		})
	}
}

func TestNileRPCTransactionHashSource(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	foreign := proto.Clone(zero).(*core.Block)
	foreign.BlockHeader.RawData.Timestamp++
	id := target53(t, newTx53(163))
	for _, c := range []struct {
		name, message string
		code, zeros   int
		edit          func(*txHash53Backend)
	}{
		{"visible-wrong-zero", "local block does not match the Nile genesis identity", -32002, 1, func(b *txHash53Backend) { b.zero = foreign }},
		{"visible-wrong-head-at-zero", "local block does not match the Nile genesis identity", -32002, 0, func(b *txHash53Backend) { b.head = foreign }},
		{"same-height-other-block", "local transaction or block conflicts with lookup", -32013, 0, func(b *txHash53Backend) {
			b.head = proto.Clone(b.containing).(*core.Block)
			b.head.BlockHeader.RawData.Timestamp++
		}},
		{"no-head", "selected local transaction or block is unavailable", -32001, 0, func(b *txHash53Backend) { b.head = nil }},
		{"zero-read-fault", "could not read local genesis", -32603, 1, func(b *txHash53Backend) { b.zero, b.zeroErr = nil, io.ErrUnexpectedEOF }},
		{"typed-missing-zero", "", 0, 1, func(b *txHash53Backend) { b.zero, b.zeroErr = nil, status.Error(codes.NotFound, "unretained") }},
		{"mixed-zero-fault", "could not read local genesis", -32603, 1, func(b *txHash53Backend) {
			b.zero, b.zeroErr = nil, errors.Join(status.Error(codes.NotFound, "unretained"), io.ErrUnexpectedEOF)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := positiveTxBackend53(t, zero)
			c.edit(b)
			s.SetBackend(b)
			got := requestTx53(t, s, id)
			if c.code == 0 {
				assertTx53(t, got, b.row, b.containing, 1)
			} else {
				assertTxError53(t, got, c.code, c.message)
			}
			callsTx53(t, b, id, 1, 1, c.zeros)
		})
	}
	t.Run("height-one-good-parent", func(t *testing.T) {
		b := positiveTxBackend53(t, zero)
		raw := b.containing.BlockHeader.RawData
		raw.Number = 1
		raw.ParentHash = nile45Bytes(t, config.NileGenesisID)
		s.SetBackend(b)
		assertTx53(t, requestTx53(t, s, id), b.row, b.containing, 1)
		callsTx53(t, b, id, 1, 1, 1)
	})
}

func TestNileRPCTransactionHashSelectorAndLegacy(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	b := positiveTxBackend53(t, zero)
	s.SetBackend(b)
	id := target53(t, b.row)
	for _, param := range []string{"[]", "[5]", "[\"0x12\"]", "[\"0x" + hex.EncodeToString(id) + "\",5]"} {
		if got := rpc44(t, s, "20", "eth_getTransactionByHash", param); got.Result != nil || got.Error == nil || got.Error.Code != -32602 {
			t.Fatalf("bad params passed: %v", got)
		}
	}
	callsTx53(t, b, id, 0, 0, 0)
	wrong, _ := nile44(t)
	wrong.ChainID = "0x2b6653dc"
	bad := New(wrong, slog.Default())
	bad.SetBackend(b)
	assertTxError53(t, requestTx53(t, bad, id), -32003, "invalid chain identity configuration")
	callsTx53(t, b, id, 0, 0, 0)
	assertTxError53(t, requestTx53(t, New(cfg, slog.Default()), id), -32001, "selected local transaction or block is unavailable")

	legacy := New(config.Default(), slog.Default())
	legacy.SetBackend(b)
	assertTx53(t, requestTx53(t, legacy, id), b.row, b.containing, 0) // Legacy always projects index zero.
	b.err = errors.New("opaque legacy error")
	got := requestTx53(t, legacy, id)
	if got.Error != nil || string(got.Result) != "null" {
		t.Fatal("legacy lookup error must still return null")
	}
	callsTx53(t, b, id, 2, 0, 0)
}

func TestNileRPCTransactionHashBufferAndRebind(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	good := positiveTxBackend53(t, zero)
	id := target53(t, good.row)
	t.Run("reused-selector", func(t *testing.T) {
		b := positiveTxBackend53(t, zero)
		b.row = b.containing.Transactions[0]
		b.onRead = func(lookup []byte) { copy(lookup, target53(t, b.row)) }
		s.SetBackend(b)
		assertTxError53(t, requestTx53(t, s, id), -32013, "local transaction or block conflicts with lookup")
		callsTx53(t, b, id, 1, 0, 0)
	})
	for _, name := range []string{"during-tx", "during-absence", "during-head", "during-zero"} {
		t.Run(name, func(t *testing.T) {
			stale := positiveTxBackend53(t, zero)
			switch name {
			case "during-tx":
				stale.onRead = func([]byte) { s.SetBackend(good) }
			case "during-absence":
				stale.row, stale.containing, stale.err = nil, nil, db.ErrNotFound
				stale.onRead = func([]byte) { s.SetBackend(good) }
			case "during-head":
				stale.onHead = func() { s.SetBackend(good) }
			case "during-zero":
				stale.onZero = func() { s.SetBackend(good) }
			}
			s.SetBackend(stale)
			assertTxError53(t, requestTx53(t, s, id), -32001, "node state source changed during transaction lookup")
			headReads, zeroReads := 0, 0
			if name == "during-head" || name == "during-zero" {
				headReads = 1
			}
			if name == "during-zero" {
				zeroReads = 1
			}
			callsTx53(t, stale, id, 1, headReads, zeroReads)
			callsTx53(t, good, id, 0, 0, 0)
		})
	}
	assertTx53(t, requestTx53(t, s, id), good.row, good.containing, 1)
	callsTx53(t, good, id, 1, 1, 1)
}
