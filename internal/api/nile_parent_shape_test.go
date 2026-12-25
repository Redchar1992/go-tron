package api

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"log/slog"
	"math"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func putParentHeight69(h *core.BlockHeaderRaw, height uint64) {
	binary.BigEndian.PutUint64(h.ParentHash[:8], height)
}

func TestNileParentShapeByHeight69(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, pin string
		bad       bool
		edit      func(*core.BlockHeaderRaw)
	}{
		{name: "original", pin: idOriginal68},
		{"short-parent", "0x000000000466671d8fc3c56e57f3969e5ce6abd2b06f7d55965b01afccfc7ad5", true,
			func(h *core.BlockHeaderRaw) { h.ParentHash = h.ParentHash[:31] }},
		{"long-parent", "0x000000000466671d579f7fd693cc33897aeab9cd171f1c5d16f594610b7c0f1f", true,
			func(h *core.BlockHeaderRaw) { h.ParentHash = append(h.ParentHash, 0) }},
		{"below-previous-height", "0x000000000466671d5a0228768eda0f3d3e2e1f229bf304b730d936ecebde9b43", true,
			func(h *core.BlockHeaderRaw) { putParentHeight69(h, uint64(h.Number-2)) }},
		{"zero-parent", "0x000000000466671df537e384cc4731a272ad8451f1c037c7d11070f35703b148", true,
			func(h *core.BlockHeaderRaw) { h.ParentHash = make([]byte, 32) }},
		{"changed-tail-only", "0x000000000466671dcb622b05b63fd43518ea6c298d8c4d4e013e51a55aa10c71", false,
			func(h *core.BlockHeaderRaw) { h.ParentHash[31] ^= 1 }},
		{"previous-one-at-height-two", "", false,
			func(h *core.BlockHeaderRaw) { h.Number = 2; putParentHeight69(h, 1) }},
		{"previous-max-minus-one", "", false,
			func(h *core.BlockHeaderRaw) { h.Number = math.MaxInt64; putParentHeight69(h, math.MaxInt64-1) }},
		{"out-of-range-parent-prefix", "", true, func(h *core.BlockHeaderRaw) {
			h.Number = math.MaxInt64
			putParentHeight69(h, (1<<63)|uint64(math.MaxInt64-1))
		}},
		{"parent-omitted-without-adjacency", "", false, func(h *core.BlockHeaderRaw) { h.ParentHash = nil }},
		{name: "fresh", pin: idFresh68},
		{name: "restore", pin: idOriginal68},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := historicalShape68(t, c.name == "fresh")
			raw := b.GetBlockHeader().GetRawData()
			if c.edit != nil {
				c.edit(raw)
			}
			id := blockID53(t, raw)
			if c.pin != "" && id != c.pin {
				t.Fatalf("unexpected raw ID: got %s want %s", id, c.pin)
			}
			t.Logf("independent id=%s height=%d parent=%x", id, raw.GetNumber(), raw.GetParentHash())
			snapshot := proto.Clone(b)
			store := &rpc45Backend{head: b, zero: zero, response: b}
			s.SetBackend(store)
			reply := byHeight66(t, s, raw.GetNumber(), false)
			reads := []int64{raw.GetNumber(), 0}
			if c.bad {
				want44Err(t, reply, -32005, "invalid local block header")
				reads = reads[:1]
			} else {
				want45(t, reply, fmt.Sprintf("0x%x", raw.GetNumber()), id,
					"0x"+hex.EncodeToString(raw.GetParentHash()), fmt.Sprintf("0x%x", raw.GetTimestamp()/1000), "null")
			}
			reads66(t, store, reads, nil)
			if !proto.Equal(b, snapshot) {
				t.Fatal("head/parent bytes were modified")
			}
		})
	}
}

func TestNileParentShapeSurfaces69(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	good := historicalShape68(t, false)
	bad := proto.Clone(good).(*core.Block)
	h := bad.GetBlockHeader().GetRawData()
	// Rehash the deliberately impossible parent; the hash selector still
	// matches this exact malformed block, not the concurrently observed head.
	putParentHeight69(h, uint64(h.GetNumber()))
	id := blockID53(t, h)
	for _, c := range []struct {
		name, method, params string
		head                 *core.Block
		hashes               []string
	}{
		{"by-hash-with-valid-head", "eth_getBlockByHash", fmt.Sprintf("[%q,false]", id), good, []string{id[2:]}},
		{"latest", "eth_getBlockByNumber", `["latest",true]`, bad, nil},
		{"observed-height", "eth_blockNumber", "[]", bad, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &rpc45Backend{head: c.head, zero: zero, response: bad}
			s.SetBackend(b)
			want44Err(t, rpc44(t, s, "69", c.method, c.params), -32005, "invalid local block header")
			reads66(t, b, nil, c.hashes)
		})
	}
	for _, q := range walletTargets59(t, bad) {
		t.Run("native-"+q.method, func(t *testing.T) {
			b := &walletBody59Backend{rpc45Backend: rpc45Backend{head: bad, zero: zero, response: bad}}
			s.SetBackend(b)
			nativeBody59(t, query47(t, s, q), 502, codes.DataLoss, nil, "invalid local block header")
			readCounts59(t, b, q.method, id[2:], h.GetNumber())
		})
	}
}

func TestNileParentShapeAnchorAndLinkBoundaries69(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	t.Run("height-one-still-needs-exact-genesis-parent", func(t *testing.T) {
		bad := childBlock60(t)
		bad.BlockHeader.RawData.ParentHash = bad.BlockHeader.RawData.ParentHash[:31]
		b := &rpc45Backend{head: bad, zero: zero, response: bad}
		s.SetBackend(b)
		want44Err(t, byHeight66(t, s, 1, false), -32002, "local block does not match the Nile genesis identity")
		reads66(t, b, []int64{1}, nil)
	})
	t.Run("known-adjacent-full-id-mismatch-is-not-a-shape-error", func(t *testing.T) {
		h := historicalShape68(t, false)
		h.BlockHeader.RawData.ParentHash[31] ^= 1 // still encodes the right height
		candidate := nextHistoricalHead66(t)
		raw := candidate.BlockHeader.RawData
		n := raw.GetNumber()
		b := &rpc45Backend{head: h, zero: zero, response: candidate}
		s.SetBackend(b)
		want44Err(t, byHeight66(t, s, n, false), -32004, g66Conflict)
		reads66(t, b, []int64{n, 0}, nil)

		// By-hash is not a canonical chain selector. It may still fetch
		// this particular, structurally valid header.
		id := blockID53(t, raw)
		b = &rpc45Backend{head: h, zero: zero, response: candidate}
		s.SetBackend(b)
		reply := rpc44(t, s, "69", "eth_getBlockByHash", fmt.Sprintf("[%q,false]", id))
		want45(t, reply, fmt.Sprintf("0x%x", n), id, "0x"+hex.EncodeToString(raw.GetParentHash()),
			fmt.Sprintf("0x%x", raw.GetTimestamp()/1000), "null")
		reads66(t, b, []int64{0}, []string{id[2:]})
	})
}
