package api

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type feeSnapshot76 struct {
	header            *core.BlockHeaderRaw
	headID, genesisID [block.HashLen]byte
	price             int64
	err               error
	onRead            func()
	calls, others     int
}

func (b *feeSnapshot76) LocalEnergyPriceAtHead() (*core.BlockHeaderRaw, [block.HashLen]byte, [block.HashLen]byte, int64, error) {
	b.calls++
	if b.onRead != nil {
		b.onRead()
	}
	return b.header, b.headID, b.genesisID, b.price, b.err
}

func (b *feeSnapshot76) HeadBlock() *core.Block {
	b.others++
	return nil
}

func (b *feeSnapshot76) Account([]byte) (*core.Account, error) {
	b.others++
	return nil, errors.New("unexpected account lookup")
}

func (b *feeSnapshot76) BlockByNumber(int64) (*core.Block, error) {
	b.others++
	return nil, errors.New("unexpected independent block lookup")
}

func priceHeadID76(t *testing.T, raw *core.BlockHeaderRaw) [block.HashLen]byte {
	t.Helper()
	hexID := blockID53(t, raw)
	id, err := hex.DecodeString(hexID[2:])
	if err != nil || len(id) != block.HashLen {
		t.Fatalf("independent source ID: %q", hexID)
	}
	return [block.HashLen]byte(id)
}

func cleanPriceSnapshot76(t *testing.T, raw *core.BlockHeaderRaw) *feeSnapshot76 {
	t.Helper()
	genesis, err := hex.DecodeString(nileRPCGenesis44[2:])
	if err != nil || len(genesis) != block.HashLen {
		t.Fatal("bad fixed fixture pin")
	}
	return &feeSnapshot76{header: proto.CloneOf(raw), headID: priceHeadID76(t, raw), genesisID: [block.HashLen]byte(genesis), price: 420}
}

func TestNileGasPriceQuantities76(t *testing.T) {
	cfg, zero := nile44(t)
	seen := firstHistoricalHead63(t)
	q := seen.GetBlockHeader().GetRawData()
	s := New(cfg, slog.Default())
	// Positive neighbouring reads on the same network, without a listener.
	s.SetBackend(&identityHead63Backend{head: seen, zero: zero})
	want44String(t, rpc44(t, s, "76", "eth_chainId", "[]"), config.NileChainID)
	want44String(t, rpc44(t, s, "77", "eth_blockNumber", "[]"), "0x1")
	b := cleanPriceSnapshot76(t, q)
	s.SetBackend(b)
	for _, tc := range []struct {
		name   string
		price  int64
		params string
		want   string
	}{
		{"synthetic-price", 420, "[]", "0x1a4"},
		{"below-floor", 7, "[]", "0x7"},
		{"explicit-zero", 0, "[]", "0x0"},
		{"above-js-safe-integer", 9007199254740993, "[]", "0x20000000000001"},
		{"max-int64", 9223372036854775807, "[]", "0x7fffffffffffffff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b.price = tc.price
			before := b.calls
			want44String(t, rpc44(t, s, "9007199254740993", "eth_gasPrice", tc.params), tc.want)
			t.Logf("synthetic price=%d calls=%d independent-reads=%d", tc.price, b.calls-before, b.others)
			if b.calls != before+1 || b.others != 0 || !proto.Equal(q, b.header) {
				t.Fatal("read did not preserve or exclusively use one snapshot")
			}
		})
	}
}

func TestNileGasPriceRejectedAndRecovered76(t *testing.T) {
	cfg, zero := nile44(t)
	raw := firstHistoricalHead63(t).GetBlockHeader().GetRawData()
	s := New(cfg, slog.Default())
	const unavailable = "local energy price is unavailable"
	const readError = "could not verify local energy price"
	const conflict = "local block does not match the Nile genesis identity"
	const headError = "invalid local block header"
	for _, c := range []struct {
		name    string
		change  func(*feeSnapshot76)
		code    int
		message string
	}{
		{"no-snapshot", func(b *feeSnapshot76) { b.header = nil }, -32001, unavailable},
		{"genesis-not-attested", func(b *feeSnapshot76) { clear(b.genesisID[:]) }, -32001, unavailable},
		{"different-genesis-same-suffix", func(b *feeSnapshot76) { b.genesisID[12] ^= 1 }, -32002, conflict},
		{"different-height-id", func(b *feeSnapshot76) { b.headID[7] ^= 1 }, -32005, headError},
		{"different-head-id", func(b *feeSnapshot76) { b.headID[31] ^= 1 }, -32005, headError},
		{"wrong-genesis-parent", func(b *feeSnapshot76) {
			b.header.ParentHash[31] ^= 1
			b.headID = priceHeadID76(t, b.header)
		}, -32002, conflict},
		{"bad-header-field", func(b *feeSnapshot76) {
			b.header.Version = -1
			b.headID = priceHeadID76(t, b.header)
		}, -32005, headError},
		{"malformed-unknown-wire", func(b *feeSnapshot76) { b.header.ProtoReflect().SetUnknown([]byte{0x80}) }, -32005, headError},
		{"property-read-fault", func(b *feeSnapshot76) { b.err = errors.New("private storage fault") }, -32603, readError},
		{"negative-price", func(b *feeSnapshot76) { b.price = -1 }, -32603, readError},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := cleanPriceSnapshot76(t, raw)
			c.change(b)
			s.SetBackend(b)
			want44Err(t, rpc44(t, s, "79", "eth_gasPrice", "[]"), c.code, c.message)
			if b.calls != 1 || b.others != 0 {
				t.Fatal("failure used a fallback or more than one snapshot")
			}
			*b = *cleanPriceSnapshot76(t, raw)
			want44String(t, rpc44(t, s, "80", "eth_gasPrice", "[]"), "0x1a4")
			if b.calls != 1 || b.others != 0 {
				t.Fatal("same-source retry did not reread exactly one snapshot")
			}
		})
	}
	t.Run("valid-and-conflicting-zero-header", func(t *testing.T) {
		local := zero.GetBlockHeader().GetRawData()
		b := cleanPriceSnapshot76(t, local)
		s.SetBackend(b)
		want44String(t, rpc44(t, s, "83", "eth_gasPrice", "[]"), "0x1a4")
		b.header.Timestamp++
		b.headID = priceHeadID76(t, b.header)
		want44Err(t, rpc44(t, s, "84", "eth_gasPrice", "[]"), -32002, conflict)
		if b.calls != 2 || b.others != 0 {
			t.Fatal("height-zero validation used any other lookup")
		}
	})
	t.Run("binding-switch-and-return-while-reading", func(t *testing.T) {
		b, other := cleanPriceSnapshot76(t, raw), cleanPriceSnapshot76(t, raw)
		s.SetBackend(b)
		b.onRead = func() { s.SetBackend(other); s.SetBackend(b) }
		want44Err(t, rpc44(t, s, "\"switch\"", "eth_gasPrice", "[]"), -32001, "node state source changed; retry")
		if b.calls != 1 || other.calls != 0 || b.others+other.others != 0 {
			t.Fatal("replacement was read while failing the old request")
		}
		b.onRead = nil
		want44String(t, rpc44(t, s, "\"retry\"", "eth_gasPrice", "[]"), "0x1a4")
		if b.calls != 2 || other.calls != 0 || b.others+other.others != 0 {
			t.Fatal("binding recovery did not reread exactly once")
		}
	})
}

func TestNileGasPriceArgumentsAndCapabilities76(t *testing.T) {
	cfg, zero := nile44(t)
	b := cleanPriceSnapshot76(t, firstHistoricalHead63(t).GetBlockHeader().GetRawData())
	s := New(cfg, slog.Default())
	s.SetBackend(b)
	for _, params := range []string{"[null]", "[0]", "[\"latest\"]", "[false, 1]"} {
		want44Err(t, rpc44(t, s, "81", "eth_gasPrice", params), -32602, "invalid params: eth_gasPrice takes no arguments")
	}
	for _, params := range []string{"{}", "1", "\"latest\""} {
		want44Err(t, rpc44(t, s, "81", "eth_gasPrice", params), -32600, "invalid JSON-RPC request")
	}
	cfg.ChainID = "private-mixed-config"
	want44Err(t, rpc44(t, s, "82", "eth_gasPrice", "[]"), -32003, "invalid chain identity configuration")
	missing := New(nil, slog.Default())
	missing.SetBackend(b)
	want44Err(t, rpc44(t, missing, "82", "eth_gasPrice", "[]"), -32003, "invalid chain identity configuration")
	legacy := New(config.Default(), slog.Default())
	legacy.SetBackend(b)
	want44Err(t, rpc44(t, legacy, "82", "eth_gasPrice", "[]"), -32601, "method not found: eth_gasPrice")
	if b.calls+b.others != 0 {
		t.Fatal("an invalid request or legacy profile read a price")
	}
	cfg.ChainID = config.NileChainID
	s.SetBackend(nil)
	want44Err(t, rpc44(t, s, "82", "eth_gasPrice", "[]"), -32001, "local energy price is unavailable")
	headOnly := &identityHead63Backend{head: zero, zero: zero}
	s.SetBackend(headOnly)
	want44Err(t, rpc44(t, s, "82", "eth_gasPrice", "[]"), -32001, "local energy price is unavailable")
	if headOnly.heads+headOnly.other+len(headOnly.numbers) != 0 {
		t.Fatal("read used an unverifiable fallback")
	}
	s.SetBackend(b)
	r := httptest.NewRecorder()
	s.jsonRPCHandler().ServeHTTP(r, httptest.NewRequest("POST", "/", strings.NewReader(
		"{\"jsonrpc\":\"2.0\",\"id\":\"omitted-params-76\",\"method\":\"eth_gasPrice\"}",
	)))
	var rep rpc44Reply
	t.Logf("omitted params: %s", r.Body.String())
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &rep) != nil || rep.JSONRPC != "2.0" ||
		string(rep.ID) != "\"omitted-params-76\"" || rep.Error != nil {
		t.Fatal("unexpected omitted params envelope")
	}
	want44String(t, rep, "0x1a4")
	if b.calls != 1 || b.others != 0 {
		t.Fatal("omitted params did not use the restored single read")
	}
}
