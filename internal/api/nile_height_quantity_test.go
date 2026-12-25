package api

import (
	"fmt"
	"log/slog"
	"math"
	"testing"

	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	historicalHeight70 = 73820544
	historicalMillis70 = 1798013397000
	historicalID70     = "0x0000000004666980fd6c18ac59666359978f94904ee61904f82e0b9086f1ec18"
	historicalParent70 = "0x000000000466697f61ce01967a48b1db85023de914d7ee299cff9d7090177728"
	invalidQuantity70  = "invalid params: block number is not a quantity"
)

// Only reads[0]'s pinned raw header from the #73820544 archived height check.
// The ID helper independently encodes the original millisecond header.
func historicalBlock70(t *testing.T) *core.Block {
	t.Helper()
	h := &core.BlockHeaderRaw{
		Number: historicalHeight70, Timestamp: historicalMillis70, Version: 41,
		ParentHash:     nile45Bytes(t, historicalParent70[2:]),
		TxTrieRoot:     nile45Bytes(t, "071587a86a2ac69e9ed1e1163cddeb923f456355878e6fcc51e08bcee37f8f50"),
		WitnessAddress: nile45Bytes(t, "4196409f85790883057edf03286d08e4aa608c0d0a"),
	}
	if id := blockID53(t, h); id != historicalID70 {
		t.Fatalf("historical header ID=%s want=%s", id, historicalID70)
	}
	return &core.Block{BlockHeader: &core.BlockHeader{RawData: h}}
}

func noBlockReads70(t *testing.T, b *rpc45Backend) {
	t.Helper()
	t.Logf("reads head=%d heights=%v hashes=%v", b.headReads, b.numbers, b.hashes)
	if b.headReads != 0 || len(b.numbers) != 0 || len(b.hashes) != 0 {
		t.Error("rejected selector reached the block backend")
	}
}

func assertHistorical70(t *testing.T, reply rpc44Reply) {
	t.Helper()
	want45(t, reply, "0x4666980", historicalID70, historicalParent70, fmt.Sprintf("0x%x", historicalMillis70/1000), "null")
}

func TestNileHeightQuantityOriginal70(t *testing.T) {
	cfg, zero := nile44(t)
	h := historicalBlock70(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, selector string
		reject         bool
	}{
		{"canonical", "0x4666980", false},
		{"unprefixed", "4666980", true},
		{"leading-zero", "0x04666980", true},
		{"mixed-double-prefix", "0x0X4666980", true},
		{"explicit-plus", "0x+4666980", true},
		{"unprefixed-negative-zero", "-0", true},
		{"prefixed-negative-zero", "0x-0", true},
		{"restore", "0x4666980", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &rpc45Backend{head: h, response: h, zero: zero}
			s.SetBackend(b)
			out := rpc44(t, s, "9007199254740993", "eth_getBlockByNumber", fmt.Sprintf("[%q,false]", c.selector))
			if c.reject {
				noBlockReads70(t, b)
				want44Err(t, out, -32602, invalidQuantity70)
			} else {
				assertHistorical70(t, out)
				reads66(t, b, []int64{historicalHeight70, 0}, nil)
			}
		})
	}
}

func TestNileHeightQuantityInvalidInputs70(t *testing.T) {
	cfg, zero := nile44(t)
	h := historicalBlock70(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, input, message string
	}{
		{"blank", `""`, invalidQuantity70},
		{"decimal-height", `"73820544"`, invalidQuantity70},
		{"empty-digits-lower", `"0x"`, invalidQuantity70},
		{"empty-digits-upper", `"0X"`, invalidQuantity70},
		{"leading-space", `" 0x4666980"`, invalidQuantity70},
		{"trailing-tab", `"0x4666980\t"`, invalidQuantity70},
		{"embedded-space", `"0x46 66980"`, invalidQuantity70},
		{"double-prefix-reversed", `"0X0x4666980"`, invalidQuantity70},
		{"double-prefix-repeat", `"0x0x4666980"`, invalidQuantity70},
		{"leading-zero-at-genesis", `"0x00"`, invalidQuantity70},
		{"prefixed-negative", `"0x-1"`, invalidQuantity70},
		{"out-of-range", `"0x8000000000000000"`, invalidQuantity70},
		{"out-of-range-wide", `"0x10000000000000000"`, invalidQuantity70},
		{"underscore", `"0x46_66980"`, invalidQuantity70},
		{"nonhex", `"0x466698g"`, invalidQuantity70},
		{"unicode-digit", `"0x１"`, invalidQuantity70},
		{"embedded-NUL", `"0x1\u00002"`, invalidQuantity70},
		{"earliest-not-supported", `"earliest"`, invalidQuantity70},
		{"safe-not-supported", `"safe"`, invalidQuantity70},
		{"finalized-not-supported", `"finalized"`, invalidQuantity70},
		{"null-selector", "null", invalidQuantity70},
		{"numeric-selector", "73820544", "invalid params: block number must be a string"},
		{"boolean-selector", "false", "invalid params: block number must be a string"},
		{"object-selector", `{"blockNumber":"0x4666980"}`, "invalid params: block number must be a string"},
		{"array-selector", `["0x4666980"]`, "invalid params: block number must be a string"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &rpc45Backend{head: h, zero: zero, response: h}
			s.SetBackend(b)
			reply := rpc44(t, s, fmt.Sprintf("%q", c.name), "eth_getBlockByNumber", "["+c.input+",false]")
			want44Err(t, reply, -32602, c.message)
			noBlockReads70(t, b)
		})
	}
}

func TestNileHeightQuantityAcceptedContracts70(t *testing.T) {
	cfg, zero := nile44(t)
	h := historicalBlock70(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, params string
		reads        []int64
	}{
		{"upper-prefix", `["0X4666980",false]`, []int64{historicalHeight70, 0}},
		{"omitted-full", `["0x4666980"]`, []int64{historicalHeight70, 0}},
		{"latest", `["latest",false]`, []int64{0}},
		{"pending", `["pending",false]`, []int64{0}},
		{"no-arguments", "[]", []int64{0}},
		{"null-vector-original-form", "null", []int64{0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &rpc45Backend{head: h, zero: zero, response: h}
			s.SetBackend(b)
			assertHistorical70(t, rpc44(t, s, "70", "eth_getBlockByNumber", c.params))
			reads66(t, b, c.reads, nil)
		})
	}
	for _, c := range []struct {
		name, selector string
		n              int64
	}{
		{"mixed-hex-digits", "0xAb", 0xab},
		{"upper-prefix-and-digits", "0XAB", 0xab},
		{"max-height", "0x7fffffffffffffff", math.MaxInt64},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Complete synthetic block only. The archived #73820544 header
			// above cannot answer full=true without its original body.
			complete := newTxBlock53(t, []*core.Transaction{newTx53(131), newTx53(163)})
			complete.BlockHeader.RawData.Number = c.n
			b := &rpc45Backend{head: complete, zero: zero, response: complete}
			s.SetBackend(b)
			assertBlockTx55(t, rpc44(t, s, "70", "eth_getBlockByNumber", fmt.Sprintf("[%q,true]", c.selector)), complete, true)
			reads66(t, b, []int64{c.n, 0}, nil)
		})
	}
	for _, selector := range []string{"0x0", "0X0"} {
		t.Run(selector, func(t *testing.T) {
			b := &rpc45Backend{head: h, zero: zero, response: h}
			s.SetBackend(b)
			want45(t, rpc44(t, s, "70", "eth_getBlockByNumber", fmt.Sprintf("[%q,false]", selector)), "0x0", nileRPCGenesis44,
				"0xe58f33f9baf9305dc6f82b9f1934ea8f0ade2defb951258d50167028c780351f", "0x0", nile45GenesisIDs)
			reads66(t, b, []int64{0}, nil)
		})
	}
}

func TestNileHeightQuantityScopeAndErrors70(t *testing.T) {
	cfg, zero := nile44(t)
	h := historicalBlock70(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, params, message string
		code                  int
		reads                 []int64
	}{
		{"full-must-remain-boolean", `["0x4666980",null]`, "invalid params: full transactions must be a boolean", -32602, nil},
		{"selector-before-full", `["4666980",null]`, invalidQuantity70, -32602, nil},
		{"header-only-full-body-unavailable", `["0x4666980",true]`, "selected local block transaction body is unavailable", -32001,
			[]int64{historicalHeight70, 0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &rpc45Backend{head: h, zero: zero, response: h}
			s.SetBackend(b)
			want44Err(t, rpc44(t, s, "70", "eth_getBlockByNumber", c.params), c.code, c.message)
			if c.reads == nil {
				noBlockReads70(t, b)
			} else {
				reads66(t, b, c.reads, nil)
			}
		})
	}
	t.Run("hash-path", func(t *testing.T) {
		b := &rpc45Backend{head: h, zero: zero, response: h}
		s.SetBackend(b)
		assertHistorical70(t, rpc44(t, s, "70", "eth_getBlockByHash", fmt.Sprintf("[%q,false]", historicalID70)))
		reads66(t, b, []int64{0}, []string{historicalID70[2:]})
	})
	t.Run("wrong-chain-still-rejected", func(t *testing.T) {
		invalid, _ := nile44(t)
		invalid.ChainID = "0x2b6653dc"
		b := &rpc45Backend{head: h, zero: zero, response: h}
		reject := New(invalid, slog.Default())
		reject.SetBackend(b)
		want44Err(t, rpc44(t, reject, "70", "eth_getBlockByNumber", `["0x4666980",false]`), -32003, "invalid chain identity configuration")
		noBlockReads70(t, b)
	})
	t.Run("unsupported-profile-still-rejected", func(t *testing.T) {
		invalid, _ := nile44(t)
		invalid.Network = "unsupported-profile"
		b := &rpc45Backend{head: h, zero: zero, response: h}
		reject := New(invalid, slog.Default())
		reject.SetBackend(b)
		want44Err(t, rpc44(t, reject, "70", "eth_getBlockByNumber", `["4666980",false]`), -32003, "invalid chain identity configuration")
		noBlockReads70(t, b)
	})
	t.Run("legacy-forms-unchanged", func(t *testing.T) {
		legacy := New(config.Default(), slog.Default())
		for _, tag := range []string{"4666980", "0x04666980", "0x0X4666980", "0x+4666980"} {
			b := &rpc45Backend{head: h, response: h}
			legacy.SetBackend(b)
			reply := rpc44(t, legacy, "70", "eth_getBlockByNumber", fmt.Sprintf("[%q,false]", tag))
			want45(t, reply, "0x4666980", historicalID70, historicalParent70, fmt.Sprintf("0x%x", historicalMillis70), "[]")
			reads66(t, b, []int64{historicalHeight70}, nil)
		}
	})
}
