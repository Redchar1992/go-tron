package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	nile45Height = 73819931
	nile45MS     = 1798011552000
	nile45Hash   = "0x000000000466671b4bfe80b8ce9056ce4c535deff6da1970b7bb3ca8f00df102"
	nile45Other  = "0x000000000466671d4c198d5809ed8dd6700c656a9e5504ab366f135291a110b6"
	nile45Parent = "0x000000000466671a41a8cf6fc00339cea4fbe6f3686ba74b6c30b4dfb51c706a"
	nile45Second = "0x6b2b7aa0"
)

func nile45Bytes(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Header fields from the pinned independent Nile #73819931 capture; no txs,
// state, Java, or block-ID encoding override is used by the test.
func nile45Sample(t *testing.T) *core.Block {
	t.Helper()
	h := &core.BlockHeaderRaw{
		Number: nile45Height, Timestamp: nile45MS, Version: 41,
		ParentHash:     nile45Bytes(t, nile45Parent[2:]),
		TxTrieRoot:     nile45Bytes(t, "d0c4369afec3114deac5d8ecc513a66ee06f71b2ad1341f421be833dbf3974c2"),
		WitnessAddress: nile45Bytes(t, "4138c7a385b6ee94a595fc936bda5518c3797776b6"),
	}
	return &core.Block{BlockHeader: &core.BlockHeader{RawData: h}}
}

type rpc45Backend struct {
	head, zero, response *core.Block
	readErr, zeroErr     error
	onRead, onHead       func()
	numbers              []int64
	hashes               []string
	headReads            int
}

func (b *rpc45Backend) HeadBlock() *core.Block {
	b.headReads++
	if b.onHead != nil {
		b.onHead()
	}
	return b.head
}
func (b *rpc45Backend) Account([]byte) (*core.Account, error) {
	return nil, errors.New("not an account query")
}
func (b *rpc45Backend) BlockByNumber(n int64) (*core.Block, error) {
	b.numbers = append(b.numbers, n)
	if n == 0 {
		return b.zero, b.zeroErr
	}
	if b.onRead != nil {
		b.onRead()
	}
	return b.response, b.readErr
}
func (b *rpc45Backend) BlockByID(id []byte) (*core.Block, error) {
	b.hashes = append(b.hashes, hex.EncodeToString(id))
	if b.onRead != nil {
		b.onRead()
	}
	return b.response, b.readErr
}

const nile45GenesisIDs = `["0x1fdaa5bb76e3c1a5430f7d8920fe2cebc8120a14c87b3a9cba36e0a11b68b57e","0x675ceaa89c33d1b5a27ca47437d3bf8aa9fe6e6d384d3957480f431df3e66c6a","0x9fdbdbf65b823a32e61b85621a478af7b58ce60df7b964a4a8af15e6b37fbab9"]`

func want45(t *testing.T, rep rpc44Reply, number, hash, parent, ts, transactions string) {
	t.Helper()
	var got struct {
		Number, Hash, ParentHash, Timestamp string
		Transactions                        json.RawMessage
	}
	if rep.Error != nil || json.Unmarshal(rep.Result, &got) != nil ||
		got.Number != number || got.Hash != hash || got.ParentHash != parent || got.Timestamp != ts ||
		string(got.Transactions) != transactions {
		t.Errorf("result=%s error=%+v; want (%s %s %s %s) and transactions=%s",
			rep.Result, rep.Error, number, hash, parent, ts, transactions)
	}
}

func TestNileRPCBlockReadOriginal(t *testing.T) {
	cfg, zero := nile44(t)
	h := nile45Sample(t)
	id, err := block.ID(h)
	if err != nil || "0x"+hex.EncodeToString(id) != nile45Hash {
		t.Fatalf("independent archived header ID disagrees: %x %v", id, err)
	}
	s := New(cfg, slog.Default())
	s.SetBackend(&rpc45Backend{head: h, zero: zero, response: h})
	want45(t, rpc44(t, s, "41", "eth_getBlockByNumber", "[\"latest\",false]"),
		"0x466671b", nile45Hash, nile45Parent, nile45Second, "null")
	want45(t, rpc44(t, s, "42", "eth_getBlockByNumber", "[\"0x466671b\",false]"),
		"0x466671b", nile45Hash, nile45Parent, nile45Second, "null")
	want45(t, rpc44(t, s, "\"hash\"", "eth_getBlockByHash", "[\""+nile45Hash+"\",false]"),
		"0x466671b", nile45Hash, nile45Parent, nile45Second, "null")
	for _, q := range []struct{ method, params string }{
		{"eth_getBlockByNumber", "[\"0x466671a\",false]"},
		{"eth_getBlockByHash", "[\"" + nile45Other + "\",false]"},
	} {
		got := rpc44(t, s, "43", q.method, q.params)
		if got.Error == nil {
			t.Errorf("wrong block reported as success: %s", got.Result)
		}
	}
}

func TestNileRPCBlockReadSubsecondAndZero(t *testing.T) {
	cfg, zero := nile44(t)
	h := nile45Sample(t)
	h.BlockHeader.RawData.Timestamp += 999
	before := proto.Clone(h)
	id, err := block.ID(h)
	if err != nil {
		t.Fatal(err)
	}
	hash := "0x" + hex.EncodeToString(id)
	if hash == nile45Hash {
		t.Fatal("millisecond change should alter the raw header ID")
	}
	s := New(cfg, slog.Default())
	b := &rpc45Backend{head: h, zero: zero, response: h}
	s.SetBackend(b)
	want45(t, rpc44(t, s, "11", "eth_getBlockByNumber", "[\"pending\",false]"),
		"0x466671b", hash, nile45Parent, nile45Second, "null")
	want45(t, rpc44(t, s, "12", "eth_getBlockByHash", "[\""+hash+"\",false]"),
		"0x466671b", hash, nile45Parent, nile45Second, "null")
	const genesisParent = "0xe58f33f9baf9305dc6f82b9f1934ea8f0ade2defb951258d50167028c780351f"
	want45(t, rpc44(t, s, "13", "eth_getBlockByNumber", "[\"0x0\",false]"), "0x0", nileRPCGenesis44, genesisParent, "0x0", nile45GenesisIDs)
	b.response = zero
	want45(t, rpc44(t, s, "14", "eth_getBlockByHash", "[\""+nileRPCGenesis44+"\",false]"),
		"0x0", nileRPCGenesis44, genesisParent, "0x0", nile45GenesisIDs)
	if !proto.Equal(before, h) {
		t.Fatal("JSON-RPC mutated the native header")
	}

	b.response = h
	r := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest("GET", "/wallet/getblockbynum?num=73819931", nil))
	var native core.Block
	if r.Code != 200 || protojson.Unmarshal(r.Body.Bytes(), &native) != nil || !proto.Equal(before, &native) {
		t.Fatalf("native HTTP changed: status=%d; timestamp_ms=%d", r.Code, native.GetBlockHeader().GetRawData().GetTimestamp())
	}
	grpc, err := (&walletGRPCServer{api: s}).getBlockByNumber(context.Background(), &apiProto.NumberMessage{Num: nile45Height})
	if err != nil || !proto.Equal(before, grpc) {
		t.Fatalf("native gRPC lookup changed: %v", err)
	}
	t.Logf("native HTTP and gRPC (direct, no listener) timestamp_ms=%d unchanged", h.GetBlockHeader().GetRawData().GetTimestamp())
}

func TestNileRPCBlockReadRejectsLookupResults(t *testing.T) {
	cfg, zero := nile44(t)
	h := nile45Sample(t)
	negativeHeight := nile45Sample(t)
	negativeHeight.BlockHeader.RawData.Number = -1
	negativeTime := nile45Sample(t)
	negativeTime.BlockHeader.RawData.Timestamp = -1
	sameHeightWrongHash := nile45Sample(t)
	sameHeightWrongHash.BlockHeader.RawData.Timestamp++
	const mismatch = "local block does not match requested height or hash"
	for _, c := range []struct {
		name    string
		capsule *core.Block
		readErr error
		code    int
		message string
	}{
		{"nil", nil, nil, -32001, "selected local block is unavailable"},
		{"nil-raw", &core.Block{BlockHeader: &core.BlockHeader{}}, nil, -32001, "selected local block is unavailable"},
		{"opaque-backend-error", h, errors.New("private storage diagnostic"), -32603, "could not read selected local block"},
		{"negative-height", negativeHeight, nil, -32005, "invalid local block header"},
		{"negative-time", negativeTime, nil, -32005, "invalid local block header"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := New(cfg, slog.Default())
			b := &rpc45Backend{head: h, zero: zero, response: c.capsule, readErr: c.readErr}
			s.SetBackend(b)
			want44Err(t, rpc44(t, s, "21", "eth_getBlockByNumber", "[\"0x466671b\",false]"), c.code, c.message)
			want44Err(t, rpc44(t, s, "22", "eth_getBlockByHash", "[\""+nile45Hash+"\",false]"), c.code, c.message)
			if len(b.numbers) != 1 || b.numbers[0] != nile45Height || len(b.hashes) != 1 || b.hashes[0] != nile45Hash[2:] {
				t.Fatalf("wrong or additional selected block lookup: %v %v", b.numbers, b.hashes)
			}
		})
	}
	t.Run("same-height-foreign-hash", func(t *testing.T) {
		s := New(cfg, slog.Default())
		s.SetBackend(&rpc45Backend{head: h, zero: zero, response: sameHeightWrongHash})
		want44Err(t, rpc44(t, s, "23", "eth_getBlockByHash", "[\""+nile45Hash+"\",false]"), -32004, mismatch)
	})
	t.Run("number-returned-zero", func(t *testing.T) {
		s := New(cfg, slog.Default())
		s.SetBackend(&rpc45Backend{head: h, zero: zero, response: zero})
		want44Err(t, rpc44(t, s, "24", "eth_getBlockByNumber", "[\"0x466671b\",false]"), -32004, mismatch)
	})
}

func TestNileRPCBlockReadSourceAndRecovery(t *testing.T) {
	cfg, zero := nile44(t)
	h := nile45Sample(t)
	mainnet := mainnet44(t)
	for _, c := range []struct {
		name, method, params string
	}{
		{"head", "eth_getBlockByNumber", "[\"latest\",false]"},
		{"height", "eth_getBlockByNumber", "[\"0x466671b\",false]"},
		{"hash", "eth_getBlockByHash", "[\"" + nile45Hash + "\",false]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := New(cfg, slog.Default())
			call := func() rpc44Reply { return rpc44(t, s, "31", c.method, c.params) }
			good := &rpc45Backend{head: h, zero: zero, response: h}
			want44Err(t, call(), -32001, "selected local block is unavailable")
			s.SetBackend(&rpc45Backend{head: &core.Block{}, zero: zero, response: h})
			want44Err(t, call(), -32001, "selected local block is unavailable")
			s.SetBackend(&rpc45Backend{head: mainnet, zero: zero, response: h})
			want44Err(t, call(), -32002, "local block does not match the Nile genesis identity")
			s.SetBackend(&rpc45Backend{head: h, zero: mainnet, response: h})
			want44Err(t, call(), -32002, "local block does not match the Nile genesis identity")
			s.SetBackend(&rpc45Backend{head: h, zeroErr: errors.New("opaque zero-read error"), response: h})
			want44Err(t, call(), -32603, "could not read local genesis")
			s.SetBackend(good)
			want45(t, call(), "0x466671b", nile45Hash, nile45Parent, nile45Second, "null")

			change := func() { s.SetBackend(&rpc45Backend{head: h, zero: mainnet, response: h}) }
			rebind := &rpc45Backend{head: h, zero: zero, response: h, onRead: change}
			if c.name == "head" {
				rebind.onHead = change
			}
			s.SetBackend(rebind)
			want44Err(t, call(), -32001, "node state source changed; retry")
			want44Err(t, call(), -32002, "local block does not match the Nile genesis identity")
			s.SetBackend(good)
			want45(t, call(), "0x466671b", nile45Hash, nile45Parent, nile45Second, "null")
		})
	}
	t.Run("config-is-not-a-nile-identity", func(t *testing.T) {
		invalid, _ := nile44(t)
		invalid.ChainID = "0x2b6653dc"
		s := New(invalid, slog.Default())
		b := &rpc45Backend{head: h, zero: zero, response: h}
		s.SetBackend(b)
		want44Err(t, rpc44(t, s, "31", "eth_getBlockByNumber", "[\"latest\",false]"), -32003, "invalid chain identity configuration")
		want44Err(t, rpc44(t, s, "32", "eth_getBlockByHash", "[\""+nile45Hash+"\",false]"), -32003, "invalid chain identity configuration")
		if b.headReads != 0 || len(b.hashes)+len(b.numbers) != 0 {
			t.Fatal("invalid config reached the backend")
		}
	})
	t.Run("no-genesis-capsule-is-not-an-identity-proof", func(t *testing.T) {
		s := New(cfg, slog.Default())
		s.SetBackend(&rpc45Backend{head: h, response: h})
		want45(t, rpc44(t, s, "31", "eth_getBlockByNumber", "[\"0x466671b\",false]"),
			"0x466671b", nile45Hash, nile45Parent, nile45Second, "null")
		want44Err(t, rpc44(t, s, "32", "eth_getBlockByNumber", "[\"0x0\",false]"), -32001, "node state is not ready for chain identity")
		want44Err(t, rpc44(t, s, "33", "eth_chainId", "[]"), -32001, "node state is not ready for chain identity")
	})
}

func TestNileRPCBlockReadLegacyTimeUnchanged(t *testing.T) {
	h := nile45Sample(t)
	s := New(config.Default(), slog.Default())
	s.SetBackend(&rpc45Backend{head: h, response: h})
	want45(t, rpc44(t, s, "1", "eth_getBlockByNumber", "[\"0x466671b\",false]"),
		"0x466671b", nile45Hash, nile45Parent, "0x1a2a1d70100", "[]")
	want45(t, rpc44(t, s, "2", "eth_getBlockByHash", "[\""+nile45Hash+"\",false]"),
		"0x466671b", nile45Hash, nile45Parent, "0x1a2a1d70100", "[]")
}
