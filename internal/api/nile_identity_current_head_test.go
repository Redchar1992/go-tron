package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const firstThreeSHA63 = "408e08fb9a898db2cdc6bd3bf2d858ba1baecc2ac068c2034ac44fe6dbe761df"

func firstHistoricalHead63(t *testing.T) *core.Block {
	t.Helper()
	// Documented in configs/nile.md. Read only the public fixture; do not
	// use a P2P driver or the production header ID implementation here.
	f, err := os.Open("../p2p/testdata/nile-first-three.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const limit = 128 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit || fmt.Sprintf("%x", sha256.Sum256(data)) != firstThreeSHA63 {
		t.Fatal("first-three fixture does not match the fixed digest")
	}
	var fixture struct {
		Blocks []struct {
			Number, Timestamp int64
			Version           int32
			ParentHash        string
			TxTrieRoot        string
			WitnessAddress    string
			BlockID           string
			Transactions      []json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil || len(fixture.Blocks) != 3 {
		t.Fatalf("first-three fixture shape: %v", err)
	}
	v := fixture.Blocks[0]
	raw := &core.BlockHeaderRaw{
		Number: v.Number, Timestamp: v.Timestamp, Version: v.Version,
		ParentHash: nile45Bytes(t, v.ParentHash), TxTrieRoot: nile45Bytes(t, v.TxTrieRoot),
		WitnessAddress: nile45Bytes(t, v.WitnessAddress),
	}
	calculated := blockID53(t, raw)
	if v.Number != 1 || len(v.Transactions) != 0 || v.ParentHash != config.NileGenesisID ||
		calculated != "0x"+v.BlockID {
		t.Fatalf("independent #1 ID or parent mismatch: id=%s parent=%s", calculated, v.ParentHash)
	}
	t.Logf("historical proof sha=%s height=%d nativeMS=%d id=%s parent=%s root=%s",
		firstThreeSHA63, v.Number, v.Timestamp, calculated, v.ParentHash, v.TxTrieRoot)
	return &core.Block{BlockHeader: &core.BlockHeader{RawData: raw}}
}

type identityHead63Backend struct {
	head, zero     *core.Block
	onHead, onZero func()
	readError      error
	heads, other   int
	numbers        []int64
}

func (b *identityHead63Backend) HeadBlock() *core.Block {
	b.heads++
	if b.onHead != nil {
		b.onHead()
	}
	return b.head
}
func (b *identityHead63Backend) BlockByNumber(n int64) (*core.Block, error) {
	b.numbers = append(b.numbers, n)
	if n != 0 {
		return nil, errors.New("unexpected historical lookup")
	}
	if b.onZero != nil {
		b.onZero()
	}
	return b.zero, b.readError
}
func (b *identityHead63Backend) Account([]byte) (*core.Account, error) {
	b.other++
	return nil, errors.New("unexpected account lookup")
}

type identityRequest63 struct {
	id, method, params string
}

var identityQueries63 = []identityRequest63{
	{"9007199254740993", "eth_chainId", "[]"},
	{"\"identity-net\"", "net_version", "[]"},
	{"null", "eth_getBlockByNumber", "[\"0x0\",false]"},
}
var currentQuery63 = identityRequest63{"63", "eth_blockNumber", "[]"}

func (q identityRequest63) call(t *testing.T, s *Server) rpc44Reply {
	t.Helper()
	return rpc44(t, s, q.id, q.method, q.params)
}

func identityErr63(t *testing.T, reply rpc44Reply, code int, msg string) {
	t.Helper()
	if reply.Error == nil || reply.Result != nil || reply.Error.Code != code || reply.Error.Message != msg {
		t.Errorf("want only error %d %q, got result=%s error=%+v", code, msg, reply.Result, reply.Error)
	}
}

func identityOK63(t *testing.T, q identityRequest63, reply rpc44Reply) {
	t.Helper()
	if q.method == "eth_getBlockByNumber" {
		want44Block(t, reply, "0x0", nileRPCGenesis44)
		return
	}
	want44String(t, reply, config.NileChainID)
}

func identityReads63(t *testing.T, q identityRequest63, b *identityHead63Backend, heads, zeros int) {
	t.Helper()
	t.Logf("method=%s requestID=%s heads=%d zeroRequests=%v other=%d", q.method, q.id, b.heads, b.numbers, b.other)
	if b.heads != heads || len(b.numbers) != zeros || b.other != 0 {
		t.Errorf("want heads=%d exact zero lookups=%d and no other reads", heads, zeros)
	}
	for _, n := range b.numbers {
		if n != 0 {
			t.Errorf("unexpected lookup height %d", n)
		}
	}
}

func logIdentity63(t *testing.T, name string, q identityRequest63, b *identityHead63Backend, r rpc44Reply) {
	t.Helper()
	code := 0
	if r.Error != nil {
		code = r.Error.Code
	}
	t.Logf("case=%s method=%s code=%d result=%t heads=%d zeros=%d other=%d", name, q.method, code, r.Result != nil, b.heads, len(b.numbers), b.other)
}

func TestNileIdentityCurrentHeadOriginal(t *testing.T) {
	cfg, zero := nile44(t)
	child := firstHistoricalHead63(t)
	s := New(cfg, slog.Default())
	const mismatch = "local block does not match the Nile genesis identity"
	for _, c := range []struct {
		name, text string
		code       int
		edit       func(*core.BlockHeaderRaw)
	}{
		{"child", "", 0, nil},
		{"different-parent", mismatch, -32002, func(r *core.BlockHeaderRaw) { r.ParentHash[31] ^= 1 }},
		{"no-parent", mismatch, -32002, func(r *core.BlockHeaderRaw) { r.ParentHash = nil }},
		{"wire", "invalid local block header", -32005, func(r *core.BlockHeaderRaw) { r.ProtoReflect().SetUnknown([]byte{0x80}) }},
		{"restored", "", 0, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			head := proto.Clone(child).(*core.Block)
			if c.edit != nil {
				c.edit(head.BlockHeader.RawData)
			}
			for _, q := range append(append([]identityRequest63{}, identityQueries63...), currentQuery63) {
				t.Run(q.method, func(t *testing.T) {
					b := &identityHead63Backend{head: head, zero: zero}
					s.SetBackend(b)
					reply := q.call(t, s)
					logIdentity63(t, c.name, q, b, reply)
					n := 0
					switch {
					case c.code != 0:
						identityErr63(t, reply, c.code, c.text)
					case q.method == currentQuery63.method:
						want44String(t, reply, "0x1")
					default:
						identityOK63(t, q, reply)
						n = 1
					}
					identityReads63(t, q, b, 1, n)
				})
			}
		})
	}
}

func TestNileIdentityCurrentHeadValidEvidence(t *testing.T) {
	cfg, zero := nile44(t)
	child := firstHistoricalHead63(t)
	s := New(cfg, slog.Default())
	for _, name := range []string{"legal-wire", "higher-head-no-ancestry-inference", "true-current-zero", "header-only-zero"} {
		t.Run(name, func(t *testing.T) {
			head := proto.Clone(child).(*core.Block)
			localZero := zero
			current := "0x1"
			switch name {
			case "legal-wire":
				raw := head.GetBlockHeader().GetRawData()
				known := blockID53(t, raw)
				wire := protowire.AppendVarint(protowire.AppendTag(nil, 125, protowire.VarintType), 29)
				raw.ProtoReflect().SetUnknown(wire)
				if blockID53(t, raw) == known {
					t.Fatal("legal unknown data should participate in the independent ID")
				}
				t.Logf("legal unknown=%x original head ID=%s fixture-only ID=%s", wire, blockID53(t, raw), known)
			case "higher-head-no-ancestry-inference":
				head.BlockHeader.RawData.Number = 2
				head.BlockHeader.RawData.ParentHash = nil // No evidence of the ancestry at this height.
				current = "0x2"
			case "true-current-zero":
				head, current = zero, "0x0"
			case "header-only-zero":
				localZero = &core.Block{BlockHeader: zero.GetBlockHeader()}
			}
			before := proto.Clone(head).(*core.Block)
			for _, q := range identityQueries63 {
				b := &identityHead63Backend{head: head, zero: localZero}
				s.SetBackend(b)
				reply := q.call(t, s)
				logIdentity63(t, name, q, b, reply)
				identityOK63(t, q, reply)
				if name == "header-only-zero" && q.method == "eth_getBlockByNumber" {
					raw := decodeBlock55(t, reply, localZero, 0)
					if string(raw) != "null" {
						t.Fatal("header-only block zero must not assert an empty transaction list")
					}
				}
				identityReads63(t, q, b, 1, 1)
			}
			b := &identityHead63Backend{head: head, zero: localZero}
			s.SetBackend(b)
			want44String(t, currentQuery63.call(t, s), current)
			identityReads63(t, currentQuery63, b, 1, 0)
			if !proto.Equal(before, head) {
				t.Fatal("identity query rewrote the current head")
			}
		})
	}
}

func TestNileIdentityCurrentHeadRejectsConflictingZero(t *testing.T) {
	cfg, zero := nile44(t)
	child := firstHistoricalHead63(t)
	mainZero := mainnet44(t)
	badZero := proto.Clone(zero).(*core.Block)
	badZero.BlockHeader.RawData.ProtoReflect().SetUnknown([]byte{0x80})
	badTime := proto.Clone(child).(*core.Block)
	badTime.BlockHeader.RawData.Timestamp = -1
	s := New(cfg, slog.Default())
	const mismatch = "local block does not match the Nile genesis identity"
	const notReady = "node state is not ready for chain identity"
	const badHeader = "invalid local block header"
	for _, c := range []struct {
		name, message string
		current, zero *core.Block
		code, reads   int
		readErr       error
	}{
		{"foreign-current-zero", mismatch, mainZero, zero, -32002, 0, nil},
		{"foreign-looked-up-zero", mismatch, child, mainZero, -32002, 1, nil},
		{"damaged-looked-up-zero", badHeader, child, badZero, -32005, 1, nil},
		{"negative-current-time", badHeader, badTime, zero, -32005, 0, nil},
		{"current-zero-cannot-stand-in", notReady, zero, nil, -32001, 1, nil},
		{"missing-current", notReady, nil, zero, -32001, 0, nil},
		{"wrong-looked-up-height", mismatch, child, child, -32002, 1, nil},
		{"zero-read-failure", "could not read local genesis", child, zero, -32603, 1, errors.New("private backend error")},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, q := range identityQueries63 {
				b := &identityHead63Backend{head: c.current, zero: c.zero, readError: c.readErr}
				s.SetBackend(b)
				reply := q.call(t, s)
				logIdentity63(t, c.name, q, b, reply)
				identityErr63(t, reply, c.code, c.message)
				identityReads63(t, q, b, 1, c.reads)
			}
		})
	}
}

func TestNileIdentityCurrentHeadRebindAndRecovery(t *testing.T) {
	cfg, zero := nile44(t)
	head := firstHistoricalHead63(t)
	s := New(cfg, slog.Default())
	for _, q := range identityQueries63 {
		t.Run(q.method, func(t *testing.T) {
			good := &identityHead63Backend{head: head, zero: zero}
			interrupted := &identityHead63Backend{head: head, zero: zero}
			interrupted.onHead = func() { s.SetBackend(good) }
			s.SetBackend(interrupted)
			reply := q.call(t, s)
			logIdentity63(t, "rebound-during-head", q, interrupted, reply)
			identityErr63(t, reply, -32001, "node state source changed; retry")
			identityReads63(t, q, interrupted, 1, 0)
			identityReads63(t, q, good, 0, 0)

			stale := &identityHead63Backend{head: head, zero: zero, readError: errors.New("obsolete height-zero read")}
			stale.onZero = func() {
				s.SetBackend(good)
				s.SetBackend(stale)
			}
			s.SetBackend(stale)
			reply = q.call(t, s)
			logIdentity63(t, "rebound-back-during-zero", q, stale, reply)
			identityErr63(t, reply, -32001, "node state source changed; retry")
			identityReads63(t, q, stale, 1, 1)
			identityReads63(t, q, good, 0, 0)

			stale.onZero, stale.readError = nil, nil
			reply = q.call(t, s)
			logIdentity63(t, "same-server-recovered", q, stale, reply)
			identityOK63(t, q, reply)
			identityReads63(t, q, stale, 2, 2)
		})
	}
}

func TestNileIdentityCurrentHeadLeavesOtherBlockSelectors(t *testing.T) {
	cfg, zero := nile44(t)
	head := firstHistoricalHead63(t)
	head.BlockHeader.RawData.ParentHash[31] ^= 1
	s := New(cfg, slog.Default())
	// G88 rejects the known height-one conflict for the by-hash alias.
	// After restoring the same backend, keep the original valid read contract.
	b := &rpc45Backend{head: head, zero: zero, response: zero}
	s.SetBackend(b)
	r := rpc44(t, s, "63", "eth_getBlockByHash", "[\""+nileRPCGenesis44+"\",false]")
	want44Err(t, r, -32002, "local block does not match the Nile genesis identity")
	if b.headReads != 1 || len(b.numbers) != 0 || len(b.hashes) != 0 {
		t.Fatalf("known conflict must stop after one head: heads=%d numbers=%v ids=%v", b.headReads, b.numbers, b.hashes)
	}
	head.BlockHeader.RawData.ParentHash[31] ^= 1
	b.headReads, b.numbers, b.hashes = 0, nil, nil
	r = rpc44(t, s, "63", "eth_getBlockByHash", "[\""+nileRPCGenesis44+"\",false]")
	want44Block(t, r, "0x0", nileRPCGenesis44)
	if b.headReads != 2 || !equalList60(b.numbers, []int64{0}) || !equalList60(b.hashes, []string{config.NileGenesisID}) {
		t.Fatalf("block hash alias read sequence changed: heads=%d numbers=%v ids=%v", b.headReads, b.numbers, b.hashes)
	}
}
