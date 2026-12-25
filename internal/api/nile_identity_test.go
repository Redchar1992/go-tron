package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const nileRPCGenesis44 = "0x0000000000000000d698d4192c56cb6be724a558448e2684802de4d6cd8690dc"

type rpc44Reply struct {
	JSONRPC string
	ID      json.RawMessage
	Result  json.RawMessage
	Error   *struct {
		Code    int
		Message string
	}
}

func rpc44(t *testing.T, s *Server, id, method, params string) rpc44Reply {
	t.Helper()
	req := "{\"jsonrpc\":\"2.0\",\"id\":" + id + ",\"method\":\"" + method + "\",\"params\":" + params + "}"
	r := httptest.NewRecorder()
	s.jsonRPCHandler().ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(req)))
	t.Logf("%s => %s", req, bytes.TrimSpace(r.Body.Bytes()))
	var rep rpc44Reply
	if r.Code != 200 || r.Header().Get("Content-Type") != "application/json" ||
		json.Unmarshal(r.Body.Bytes(), &rep) != nil || rep.JSONRPC != "2.0" || string(rep.ID) != id ||
		(rep.Result == nil) == (rep.Error == nil) {
		t.Fatalf("bad JSON-RPC envelope: status=%d %s", r.Code, r.Body)
	}
	return rep
}

func nile44(t *testing.T) (*config.Config, *core.Block) {
	t.Helper()
	c, err := config.Load("../../configs/nile.example.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.Genesis.Block()
	if err != nil {
		t.Fatal(err)
	}
	return c, b
}

func want44String(t *testing.T, reply rpc44Reply, want string) {
	t.Helper()
	var got string
	if reply.Error != nil || json.Unmarshal(reply.Result, &got) != nil || got != want {
		t.Errorf("result=%s error=%+v, want %q", reply.Result, reply.Error, want)
	}
}

func want44Block(t *testing.T, reply rpc44Reply, height, hash string) {
	t.Helper()
	var got struct{ Number, Hash string }
	if reply.Error != nil || json.Unmarshal(reply.Result, &got) != nil || got.Number != height || got.Hash != hash {
		t.Errorf("result=%s error=%+v, want number=%s hash=%s", reply.Result, reply.Error, height, hash)
	}
}

func TestNileRPCIdentityOriginal(t *testing.T) {
	c, genesis := nile44(t)
	s := New(c, slog.Default())
	s.SetBackend(&mockBackend{head: genesis})
	want44String(t, rpc44(t, s, "1", "eth_chainId", "[]"), "0xcd8690dc")
	want44String(t, rpc44(t, s, "\"nile-net\"", "net_version", "[]"), "0xcd8690dc")
	want44Block(t, rpc44(t, s, "3", "eth_getBlockByNumber", "[\"0x0\",false]"), "0x0", nileRPCGenesis44)
}

type rpc44Backend struct {
	head, zero *core.Block
	err        error
	lookups    []int64
	beforeRead func()
}

func (b *rpc44Backend) HeadBlock() *core.Block { return b.head }
func (b *rpc44Backend) Account([]byte) (*core.Account, error) {
	return nil, errors.New("unexpected account lookup")
}

func (b *rpc44Backend) BlockByNumber(n int64) (*core.Block, error) {
	b.lookups = append(b.lookups, n)
	if b.beforeRead != nil {
		b.beforeRead()
	}
	if n == 0 {
		return b.zero, b.err
	}
	return b.head, nil
}

func (b *rpc44Backend) BlockByID([]byte) (*core.Block, error) { return b.zero, nil }

func rpc44Head(n int64) *core.Block {
	return &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{Number: n}}}
}

func mainnet44(t *testing.T) *core.Block {
	t.Helper()
	data, err := os.ReadFile("../genesis/testdata/mainnet_genesis.json")
	if err != nil {
		t.Fatal(err)
	}
	var j struct {
		BlockID, TxTrieRoot, ParentHash, WitnessHex string
		Number, Timestamp                           int64
	}
	if err := json.Unmarshal(data, &j); err != nil {
		t.Fatal(err)
	}
	decode := func(h string) []byte {
		b, err := hex.DecodeString(h)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
		Number: j.Number, Timestamp: j.Timestamp, TxTrieRoot: decode(j.TxTrieRoot),
		ParentHash: decode(j.ParentHash), WitnessAddress: decode(j.WitnessHex),
	}}}
	id, err := block.ID(b)
	if err != nil || j.Number != 0 || hex.EncodeToString(id) != j.BlockID || j.BlockID == nileRPCGenesis44[2:] {
		t.Fatalf("public mainnet control identity does not reconstruct: %v", err)
	}
	return b
}

func want44Err(t *testing.T, got rpc44Reply, code int, message string) {
	t.Helper()
	if got.Error == nil || got.Result != nil || got.Error.Code != code || got.Error.Message != message {
		t.Fatalf("result=%s error=%+v, want error %d %q", got.Result, got.Error, code, message)
	}
}

func reject44(t *testing.T, s *Server, code int, message string) {
	t.Helper()
	want44Err(t, rpc44(t, s, "null", "eth_chainId", "[]"), code, message)
	want44Err(t, rpc44(t, s, "\"blocked\"", "net_version", "[]"), code, message)
	want44Err(t, rpc44(t, s, "24", "eth_getBlockByNumber", "[\"0x0\",false]"), code, message)
}

func check44(t *testing.T, s *Server) {
	t.Helper()
	want44String(t, rpc44(t, s, "11", "eth_chainId", "[]"), "0xcd8690dc")
	want44String(t, rpc44(t, s, "12", "net_version", "[]"), "0xcd8690dc")
	want44Block(t, rpc44(t, s, "13", "eth_getBlockByNumber", "[\"0x0\",false]"), "0x0", nileRPCGenesis44)
}

func TestNileRPCIdentityInvalidProfiles(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*config.Config)
	}{
		{"mainnet-chain", func(c *config.Config) { c.ChainID = "0x2b6653dc" }},
		{"mainnet-p2p-version", func(c *config.Config) { c.Net.P2PVersion = config.Default().Net.P2PVersion }},
		{"changed-config-genesis", func(c *config.Config) { c.Genesis.Timestamp++ }},
		{"wrong-network-name", func(c *config.Config) { c.Network = "unsupported-nile" }},
		{"unlabelled-nile-genesis", func(c *config.Config) {
			c.Network, c.ChainID, c.Net.P2PVersion = "", "", config.Default().Net.P2PVersion
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, g := nile44(t)
			c.edit(cfg)
			s := New(cfg, slog.Default())
			b := &rpc44Backend{head: g, zero: g}
			s.SetBackend(b)
			reject44(t, s, -32003, "invalid chain identity configuration")
			if len(b.lookups) != 0 {
				t.Fatalf("invalid config reached genesis lookup: %v", b.lookups)
			}
		})
	}
}

func TestNileRPCIdentityRejectsUnverifiedState(t *testing.T) {
	cfg, g := nile44(t)
	mainnet := mainnet44(t)
	for _, c := range []struct {
		name    string
		b       Backend
		code    int
		message string
	}{
		{"no-backend", nil, -32001, "node state is not ready for chain identity"},
		{"no-block-reader", struct{ Backend }{&mockBackend{head: g}}, -32001, "node state is not ready for chain identity"},
		{"no-head", &rpc44Backend{zero: g}, -32001, "node state is not ready for chain identity"},
		{"empty-head", &rpc44Backend{head: &core.Block{}, zero: g}, -32001, "node state is not ready for chain identity"},
		{"no-zero", &rpc44Backend{head: g}, -32001, "node state is not ready for chain identity"},
		{"empty-zero-header", &rpc44Backend{head: g, zero: &core.Block{}}, -32001, "node state is not ready for chain identity"},
		{"lookup-failure", &rpc44Backend{head: g, zero: g, err: errors.New("private backend diagnostic")}, -32603, "could not read local genesis"},
		{"wrong-height", &rpc44Backend{head: g, zero: rpc44Head(7)}, -32002, "local block does not match the Nile genesis identity"},
		{"mainnet-zero", &rpc44Backend{head: rpc44Head(7), zero: mainnet}, -32002, "local block does not match the Nile genesis identity"},
		{"mainnet-head-zero", &rpc44Backend{head: mainnet, zero: g}, -32002, "local block does not match the Nile genesis identity"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := New(cfg, slog.Default())
			s.SetBackend(c.b)
			reject44(t, s, c.code, c.message)
		})
	}
}

func TestNileRPCIdentityRebindAndRecover(t *testing.T) {
	cfg, g := nile44(t)
	mainnet := mainnet44(t)
	s := New(cfg, slog.Default())
	local := &rpc44Backend{head: rpc44Head(7), zero: g}
	s.SetBackend(local)
	check44(t, s)
	s.SetBackend(&rpc44Backend{head: rpc44Head(7), zero: mainnet})
	reject44(t, s, -32002, "local block does not match the Nile genesis identity")
	s.SetBackend(local)
	check44(t, s)
	if len(local.lookups) != 6 {
		t.Fatalf("not exactly one lookup for each of six requests: %v", local.lookups)
	}
	for _, n := range local.lookups {
		if n != 0 {
			t.Fatalf("wrong lookup: %v", local.lookups)
		}
	}
}

func TestNileRPCIdentityInFlightRebind(t *testing.T) {
	cfg, g := nile44(t)
	s := New(cfg, slog.Default())
	for _, method := range []string{"eth_chainId", "net_version", "eth_getBlockByNumber"} {
		t.Run(method, func(t *testing.T) {
			s.SetBackend(&rpc44Backend{head: g, zero: g, beforeRead: func() { s.SetBackend(nil) }})
			params := "[]"
			if method == "eth_getBlockByNumber" {
				params = "[\"0x0\",false]"
			}
			want44Err(t, rpc44(t, s, "52", method, params), -32001, "node state source changed; retry")
			s.SetBackend(&rpc44Backend{head: rpc44Head(7), zero: g})
			check44(t, s)
		})
	}
}

func TestNileRPCIdentityZeroAliases(t *testing.T) {
	cfg, g := nile44(t)
	s := New(cfg, slog.Default())
	local := &rpc44Backend{head: g, zero: g}
	s.SetBackend(local)
	want44Block(t, rpc44(t, s, "7", "eth_getBlockByNumber", "[\"latest\",false]"), "0x0", nileRPCGenesis44)
	want44Block(t, rpc44(t, s, "8", "eth_getBlockByHash", "[\""+nileRPCGenesis44+"\",false]"), "0x0", nileRPCGenesis44)
	local.zero = mainnet44(t)
	want44Err(t, rpc44(t, s, "9", "eth_getBlockByNumber", "[\"latest\",false]"), -32002, "local block does not match the Nile genesis identity")
	want44Err(t, rpc44(t, s, "10", "eth_getBlockByHash", "[\""+nileRPCGenesis44+"\",false]"), -32002, "local block does not match the Nile genesis identity")
	// Reading unrelated heights must not require the independently unready zero lookup.
	b := rpc44Head(7)
	local.head, local.zero = b, nil
	id, err := block.ID(b)
	if err != nil {
		t.Fatal(err)
	}
	want44Block(t, rpc44(t, s, "11", "eth_getBlockByNumber", "[\"0x7\",false]"), "0x7", "0x"+hex.EncodeToString(id))
}

func TestNileRPCIdentityLegacyUnbound(t *testing.T) {
	s := New(config.Default(), slog.Default())
	want44String(t, rpc44(t, s, "1", "eth_chainId", "[]"), "0x2b6653dc")
	want44String(t, rpc44(t, s, "2", "net_version", "[]"), "728126428")
	want44Err(t, rpc44(t, s, "6", "eth_getBlockByNumber", "[\"bogus\",false]"), -32601, "node state is not ready")
	g := mainnet44(t)
	s.SetBackend(&mockBackend{head: g})
	id, err := block.ID(g)
	if err != nil {
		t.Fatal(err)
	}
	want44Block(t, rpc44(t, s, "3", "eth_getBlockByNumber", "[\"0x0\",false]"), "0x0", "0x"+hex.EncodeToString(id))
	want44Err(t, rpc44(t, s, "4", "eth_unknown", "[]"), -32601, "method not found: eth_unknown")
	want44Err(t, rpc44(t, s, "5", "eth_getBlockByNumber", "[\"bogus\",false]"), -32602, "invalid params: block number is not a quantity")
}

func TestNileRPCIdentityOpaqueNumericID(t *testing.T) {
	cfg, g := nile44(t)
	s := New(cfg, slog.Default())
	const id = "9007199254740993"
	want44Err(t, rpc44(t, s, id, "eth_chainId", "[]"), -32001, "node state is not ready for chain identity")
	s.SetBackend(&mockBackend{head: g})
	want44String(t, rpc44(t, s, id, "eth_chainId", "[]"), "0xcd8690dc")
}
