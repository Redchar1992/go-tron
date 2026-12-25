package api

import (
	"bytes"
	"fmt"
	"log/slog"
	"testing"

	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const hashAnchorMismatch88 = "local block does not match the Nile genesis identity"

type hashRead88 struct {
	name, method, suffix string
}

var hashReads88 = []hashRead88{
	{"compact", "eth_getBlockByHash", ",false"},
	{"full", "eth_getBlockByHash", ",true"},
	{"count", countByHash87, ""},
}

func (q hashRead88) call(t *testing.T, s *Server, id string) rpc44Reply {
	t.Helper()
	return rpc44(t, s, "9007199254740993", q.method, fmt.Sprintf("[%q%s]", id, q.suffix))
}

func (q hashRead88) ok(t *testing.T, got rpc44Reply, want *core.Block) {
	t.Helper()
	if q.method == countByHash87 {
		want44String(t, got, fmt.Sprintf("0x%x", len(want.GetTransactions())))
		return
	}
	assertBlockTx55(t, got, want, q.suffix == ",true")
}

func archiveAnchors88(t *testing.T, zero, one *core.Block) (string, string) {
	t.Helper()
	h := one.GetBlockHeader().GetRawData()
	id0, id1 := blockID53(t, zero.GetBlockHeader().GetRawData()), blockID53(t, h)
	if id0 != nileRPCGenesis44 ||
		id1 != "0x0000000000000001f1b9db4e1f7a39e5bcb4636382f3b24ee38a718e2bd4ddb0" ||
		fmt.Sprintf("0x%x", h.GetParentHash()) != id0 ||
		!bytes.Equal(root53(t, zero.Transactions), zero.GetBlockHeader().GetRawData().GetTxTrieRoot()) ||
		!bytes.Equal(root53(t, one.Transactions), h.GetTxTrieRoot()) {
		t.Fatal("independent archive ID, parent or body commitment mismatch")
	}
	t.Logf("verified #0=%s #1=%s parent=%x", id0, id1, h.GetParentHash())
	return id0, id1
}

func withoutParent88(one *core.Block) *core.Block {
	b := proto.CloneOf(one)
	b.BlockHeader.RawData.ParentHash = nil
	return b
}

func wrongParent88(one *core.Block) *core.Block {
	b := proto.CloneOf(one)
	b.BlockHeader.RawData.ParentHash[31] ^= 1
	return b
}

func TestNileHashSourceAnchor88(t *testing.T) {
	cfg, zero := nile44(t)
	one := firstHistoricalHead63(t)
	id0, id1 := archiveAnchors88(t, zero, one)
	badEncoding := proto.CloneOf(one)
	badEncoding.BlockHeader.RawData.ProtoReflect().SetUnknown([]byte{0x80})
	s := New(cfg, slog.Default())
	b := &countBackend87{zero: zero}
	s.SetBackend(b)
	for _, c := range []struct {
		name, message string
		head          *core.Block
		code          int
	}{
		{"original", "", one, 0},
		{"wrong-last-byte", hashAnchorMismatch88, wrongParent88(one), -32002},
		{"missing-parent", hashAnchorMismatch88, withoutParent88(one), -32002},
		{"bad-header-encoding", "invalid local block header", badEncoding, -32005},
		{"unavailable", "selected local block is unavailable", &core.Block{}, -32001},
		{"restored", "", one, 0},
	} {
		b.head = c.head
		raw := c.head.GetBlockHeader().GetRawData()
		t.Logf("case=%s headHeight=%d parent=%x", c.name, raw.GetNumber(), raw.GetParentHash())
		for _, target := range []struct {
			block *core.Block
			id    string
		}{{zero, id0}, {one, id1}} {
			b.selected = target.block
			for _, q := range hashReads88 {
				t.Run(fmt.Sprintf("%s/height-%d/%s", c.name, target.block.GetBlockHeader().GetRawData().GetNumber(), q.name), func(t *testing.T) {
					// Reset even on the intentional before-change failures.
					b.reads = nil
					got := q.call(t, s, target.id)
					t.Logf("case=%s hash=%s reads=%v", c.name, target.id, b.reads)
					if c.code != 0 {
						want44Err(t, got, c.code, c.message)
						countReads87(t, b, "head")
						return
					}
					q.ok(t, got, target.block)
					want := []string{"head", "hash:" + target.id[2:]}
					if target.id == id0 && q.method != countByHash87 {
						want = append(want, "head")
					}
					countReads87(t, b, append(want, "number:0")...)
				})
			}
		}
	}
}

func TestNileHashSecondObservation88(t *testing.T) {
	cfg, zero := nile44(t)
	one := firstHistoricalHead63(t)
	id0, _ := archiveAnchors88(t, zero, one)
	s := New(cfg, slog.Default())
	reused := proto.CloneOf(one)
	b := &countBackend87{head: reused, zero: zero, selected: zero}
	s.SetBackend(b)
	q := hashReads88[1]
	valid, wrong := bytes.Clone(one.BlockHeader.RawData.ParentHash), bytes.Clone(one.BlockHeader.RawData.ParentHash)
	wrong[31] ^= 1
	for _, c := range []struct {
		name          string
		first, second []byte
		want          []string
		fail          bool
	}{
		{"original", valid, valid, []string{"head", "hash:" + id0[2:], "head", "number:0"}, false},
		{"first-only", wrong, valid, []string{"head"}, true},
		{"second-only", valid, wrong, []string{"head", "hash:" + id0[2:], "head"}, true},
		{"second-missing", valid, nil, []string{"head", "hash:" + id0[2:], "head"}, true},
		{"restored", valid, valid, []string{"head", "hash:" + id0[2:], "head", "number:0"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b.reads = nil
			reads := 0
			b.onHead = func() {
				reads++
				switch reads {
				case 1:
					reused.BlockHeader.RawData.ParentHash = bytes.Clone(c.first)
				case 2:
					reused.BlockHeader.RawData.ParentHash = bytes.Clone(c.second)
				default:
					t.Fatal("an unplanned extra head read")
				}
			}
			got := q.call(t, s, id0)
			t.Logf("parents first=%x second=%x actual reads=%v", c.first, c.second, b.reads)
			if c.fail {
				want44Err(t, got, -32002, hashAnchorMismatch88)
			} else {
				q.ok(t, got, zero)
			}
			countReads87(t, b, c.want...)
		})
	}
	// Count must use its one original head, not start taking a second one.
	t.Run("count-one-physical-head", func(t *testing.T) {
		b.reads = nil
		b.onHead = func() {
			if len(b.reads) != 1 {
				t.Fatal("count queried the physical head twice")
			}
			reused.BlockHeader.RawData.ParentHash = bytes.Clone(valid)
		}
		b.onTarget = func() { reused.BlockHeader.RawData.ParentHash = bytes.Clone(wrong) }
		q := hashReads88[2]
		q.ok(t, q.call(t, s, id0), zero)
		countReads87(t, b, "head", "hash:"+id0[2:], "number:0")
	})
}

func TestNileHashIdentityAndHeightControls88(t *testing.T) {
	cfg, zero := nile44(t)
	one := firstHistoricalHead63(t)
	id0, id1 := archiveAnchors88(t, zero, one)
	s := New(cfg, slog.Default())
	b := &countBackend87{zero: zero, selected: one}
	s.SetBackend(b)
	for _, q := range []struct {
		method, params, want string
		wantBlock            *core.Block
		readFailed, readOK   []string
	}{
		{"eth_chainId", "[]", "0xcd8690dc", nil, []string{"head"}, []string{"head", "number:0"}},
		{"eth_blockNumber", "[]", "0x1", nil, []string{"head"}, []string{"head"}},
		{"eth_getBlockByNumber", "[\"0x0\",false]", id0, zero, []string{"head"}, []string{"head", "number:0"}},
		{countByNumber87, "[\"0x0\"]", "0x3", nil, []string{"head"}, []string{"head", "number:0"}},
		{"eth_getBlockByNumber", "[\"0x1\",false]", id1, one, []string{"head", "number:1", "number:0"}, []string{"head", "number:1", "number:0"}},
		{countByNumber87, "[\"0x1\"]", "0x0", nil, []string{"head", "number:1", "number:0"}, []string{"head", "number:1", "number:0"}},
	} {
		t.Run(q.method+q.params, func(t *testing.T) {
			for _, head := range []*core.Block{wrongParent88(one), withoutParent88(one)} {
				b.head = head
				reply := rpc44(t, s, "\"control\"", q.method, q.params)
				want44Err(t, reply, -32002, hashAnchorMismatch88)
				countReads87(t, b, q.readFailed...)
			}
			b.head = one
			reply := rpc44(t, s, "\"control\"", q.method, q.params)
			if q.wantBlock == nil {
				want44String(t, reply, q.want)
			} else {
				assertBlockTx55(t, reply, q.wantBlock, false)
			}
			countReads87(t, b, q.readOK...)
		})
	}
}

func TestNileHashHigherHeadAndZeroRead88(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	head := syntheticBlock86(t)
	head.BlockHeader.RawData.ParentHash = nile45Bytes(t, blockID53(t, &core.BlockHeaderRaw{
		Number:    head.GetBlockHeader().GetRawData().GetNumber() - 1,
		Timestamp: 5,
	})[2:])
	side := proto.CloneOf(head)
	side.BlockHeader.RawData.Timestamp++
	headID, sideID := blockID53(t, head.BlockHeader.RawData), blockID53(t, side.BlockHeader.RawData)
	if headID == sideID {
		t.Fatal("side fixture must be a different full ID at the same height")
	}

	b := &countBackend87{head: head, selected: side, zero: zero}
	s.SetBackend(b)
	for _, q := range hashReads88 {
		t.Run(q.name, func(t *testing.T) {
			b.selected = side
			q.ok(t, q.call(t, s, sideID), side)
			countReads87(t, b, "head", "hash:"+sideID[2:], "number:0")

			b.selected = zero
			want := []string{"head", "hash:" + nileRPCGenesis44[2:]}
			if q.method != countByHash87 {
				want = append(want, "head")
			}
			want = append(want, "number:0")
			b.zero = mainnet44(t)
			want44Err(t, q.call(t, s, nileRPCGenesis44), -32002, hashAnchorMismatch88)
			countReads87(t, b, want...)
			b.zero = zero
			q.ok(t, q.call(t, s, nileRPCGenesis44), zero)
			countReads87(t, b, want...)
		})
	}
}

func TestNileHashSourceRebound88(t *testing.T) {
	cfg, zero := nile44(t)
	one := firstHistoricalHead63(t)
	id0, _ := archiveAnchors88(t, zero, one)
	s := New(cfg, slog.Default())
	hashed := "hash:" + id0[2:]
	for _, q := range []hashRead88{hashReads88[1], hashReads88[2]} {
		for _, when := range []string{"head", "target", "second-head", "canonical-zero"} {
			if q.method == countByHash87 && when == "second-head" {
				continue // Count does not call the physical head a second time.
			}
			t.Run(q.name+"/"+when, func(t *testing.T) {
				b := &countBackend87{head: one, zero: zero, selected: zero}
				other := &countBackend87{head: one, zero: zero, selected: zero}
				s.SetBackend(b)
				swap := func() { s.SetBackend(other); s.SetBackend(b) }
				var want []string
				switch when {
				case "head":
					b.onHead = swap
					want = []string{"head"}
				case "target":
					b.onTarget = swap
					want = []string{"head", hashed}
				case "second-head":
					b.onHead = func() {
						if len(b.reads) == 3 {
							swap()
						}
					}
					want = []string{"head", hashed, "head"}
				case "canonical-zero":
					b.onZero = swap
					want = []string{"head", hashed}
					if q.method != countByHash87 {
						want = append(want, "head")
					}
					want = append(want, "number:0")
				}
				want44Err(t, q.call(t, s, id0), -32001, "node state source changed; retry")
				countReads87(t, b, want...)
				countReads87(t, other)
				b.onHead, b.onTarget, b.onZero = nil, nil, nil
				q.ok(t, q.call(t, s, id0), zero)
				want = []string{"head", hashed}
				if q.method != countByHash87 {
					want = append(want, "head")
				}
				countReads87(t, b, append(want, "number:0")...)
			})
		}
	}
}

func TestNileHashSecondObservationFailures88(t *testing.T) {
	cfg, zero := nile44(t)
	one := firstHistoricalHead63(t)
	bad := proto.CloneOf(one)
	bad.BlockHeader.RawData.ProtoReflect().SetUnknown([]byte{0x80})
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, message string
		head          *core.Block
		code          int
	}{
		{"bad-encoding", "invalid local block header", bad, -32005},
		{"unavailable", "node state is not ready for chain identity", nil, -32001},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &countBackend87{head: one, zero: zero, selected: zero}
			b.onHead = func() {
				if len(b.reads) == 3 {
					b.head = c.head
				}
			}
			s.SetBackend(b)
			q := hashReads88[1]
			want44Err(t, q.call(t, s, nileRPCGenesis44), c.code, c.message)
			countReads87(t, b, "head", "hash:"+nileRPCGenesis44[2:], "head")
		})
	}
}
