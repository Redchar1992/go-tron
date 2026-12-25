package api

import (
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	idOriginal68 = "0x000000000466671d4c198d5809ed8dd6700c656a9e5504ab366f135291a110b6"
	idFresh68    = "0x000000000466a94607765b943ba194806bb2af35c7d02e1a4e8dc746bb6da226"
)

// Only raw header fields from the two pinned public recordings. No block
// bodies are imputed to either header, and case variants remain synthetic.
func historicalShape68(t *testing.T, newer bool) *core.Block {
	t.Helper()
	var h core.BlockHeaderRaw
	h.Version = 41
	if newer {
		h.Number, h.Timestamp = 73836870, 1798062543000
		h.ParentHash = nile45Bytes(t, "000000000466a9455f828bf33f0a95f734101490721bde56f0b9637e6179bc17")
		h.TxTrieRoot = nile45Bytes(t, "c6fd9952582d3c67b5c3e6cdfd36380fc4f976d92aca9c70819a97414e53e6d3")
		h.WitnessAddress = nile45Bytes(t, "41608e7e1c6f6dcc1679ea512503e41ca0254e0948")
	} else {
		h.Number, h.Timestamp = 73819933, 1798011558000
		h.ParentHash = nile45Bytes(t, "000000000466671cb0b6b30d66307f096d2e3417989421ddf61e0309a132da81")
		h.TxTrieRoot = nile45Bytes(t, "56848438b5de1c7c7c04afe9b7d3c7755e2bb7d94bc26919f7492eb63dbfbb5b")
		h.WitnessAddress = nile45Bytes(t, "4166f227fa01b58c6e74dbf61bcce5f608dd6b2437")
	}
	return &core.Block{BlockHeader: &core.BlockHeader{RawData: &h}}
}

func TestNileHeaderShapeByHeight68(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, id string
		code     int
		edit     func(*core.BlockHeaderRaw)
	}{
		{name: "original", id: idOriginal68},
		{"negative-version", "0x000000000466671d637e434cdbcf72f53e2eaa68e75efe76cedd2cbcb8ec8a4a", -32005,
			func(h *core.BlockHeaderRaw) { h.Version = -1 }},
		{"witness-20", "0x000000000466671d97ebf754835823e1b58075c628c3601a12cbeac541f60040", -32005,
			func(h *core.BlockHeaderRaw) { h.WitnessAddress = h.WitnessAddress[:20] }},
		{"witness-22", "", -32005, func(h *core.BlockHeaderRaw) { h.WitnessAddress = append(h.WitnessAddress, 0) }},
		{"witness-prefix", "0x000000000466671d95e2c90dbf10a905ff3a13aba91801b961cbadc65cc5c52f", -32005,
			func(h *core.BlockHeaderRaw) { h.WitnessAddress[0] = 0x42 }},
		{"negative-witness-id", "0x000000000466671d2bd91487c2db33f23b9927a9e3dc834d6cf6623cdf78403d", -32005,
			func(h *core.BlockHeaderRaw) { h.WitnessId = -1 }},
		{"account-root-31", "0x000000000466671d7c014eaac1eea5c4536ce438fbd1a2abdf16373123fbf3de", -32005,
			func(h *core.BlockHeaderRaw) { h.AccountStateRoot = make([]byte, 31) }},
		{"account-root-33", "0x000000000466671d6fb95b51ac6d51255a9e6d96e6bb3614a6346f0ce1c41565", -32005,
			func(h *core.BlockHeaderRaw) { h.AccountStateRoot = make([]byte, 33) }},
		{"account-root-32", "0x000000000466671dc276aa0271e4069683a944218929f7a586c3c3e2b8dfee83", 0,
			func(h *core.BlockHeaderRaw) { h.AccountStateRoot = make([]byte, 32) }},
		{"tx-root-31", "0x000000000466671d75195752a2db59564695cde8abb8e5b060f94f1fad050aac", -32015,
			func(h *core.BlockHeaderRaw) { h.TxTrieRoot = h.TxTrieRoot[:31] }},
		{"positive-height-defaults", "", 0, func(h *core.BlockHeaderRaw) {
			h.Version, h.WitnessId, h.WitnessAddress, h.AccountStateRoot = 0, 0, nil, nil
		}},
		{name: "fresh", id: idFresh68},
		{name: "restore", id: idOriginal68},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := historicalShape68(t, c.name == "fresh")
			h := b.GetBlockHeader().GetRawData()
			if c.edit != nil {
				c.edit(h)
			}
			id := blockID53(t, h)
			if c.id != "" && id != c.id {
				t.Fatalf("raw ID changed: got %s want %s", id, c.id)
			}
			t.Logf("independent ID=%s height=%d timestampMS=%d", id, h.GetNumber(), h.GetTimestamp())
			before := proto.Clone(b)
			store := &rpc45Backend{head: b, zero: zero, response: b}
			s.SetBackend(store)
			reply := byHeight66(t, s, h.GetNumber(), false)
			reads := []int64{h.GetNumber(), 0}
			switch c.code {
			case -32005:
				want44Err(t, reply, c.code, "invalid local block header")
				reads = reads[:1] // existing malformed-candidate short circuit
			case -32015:
				want44Err(t, reply, c.code, "invalid or mismatched local block transaction root")
			default:
				want45(t, reply, fmt.Sprintf("0x%x", h.GetNumber()), id, "0x"+hex.EncodeToString(h.GetParentHash()),
					fmt.Sprintf("0x%x", h.GetTimestamp()/1000), "null")
			}
			reads66(t, store, reads, nil)
			if !proto.Equal(b, before) {
				t.Error("block header was altered")
			}
		})
	}
}

func TestNileHeaderShapeNativeAndJSON68(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	good := historicalShape68(t, false)
	bad := proto.Clone(good).(*core.Block)
	bad.BlockHeader.RawData.WitnessAddress[0] = 0x42
	id := blockID53(t, bad.GetBlockHeader().GetRawData())

	for _, q := range walletTargets59(t, bad) {
		t.Run("native-"+q.method, func(t *testing.T) {
			head := good
			if q.method == "GetNowBlock" {
				head = bad
			}
			b := &walletBody59Backend{rpc45Backend: rpc45Backend{head: head, zero: zero, response: bad}}
			s.SetBackend(b)
			nativeBody59(t, query47(t, s, q), 502, codes.DataLoss, nil, "invalid local block header")
			readCounts59(t, b, q.method, id[2:], good.GetBlockHeader().GetRawData().GetNumber())
		})
	}
	for _, c := range []struct {
		name, method, params string
		head, selected       *core.Block
		code                 int
		message              string
		hashes               []string
	}{
		{"reported-height", "eth_blockNumber", "[]", bad, nil, -32005, "invalid local block header", nil},
		{"latest", "eth_getBlockByNumber", `["latest",true]`, bad, nil, -32005, "invalid local block header", nil},
		{"matching-bad-hash", "eth_getBlockByHash", fmt.Sprintf("[%q,true]", id), good, bad, -32005,
			"invalid local block header", []string{id[2:]}},
		{"healthy-header-wrong-hash", "eth_getBlockByHash", fmt.Sprintf("[%q,true]", id), good, good, -32004,
			"local block does not match requested height or hash", []string{id[2:]}},
		{"identity-head", "eth_chainId", "[]", bad, nil, -32005, "invalid local block header", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &rpc45Backend{head: c.head, zero: zero, response: c.selected}
			s.SetBackend(b)
			want44Err(t, rpc44(t, s, "68", c.method, c.params), c.code, c.message)
			reads66(t, b, nil, c.hashes)
		})
	}
	t.Run("node-info", func(t *testing.T) {
		b := &rpc45Backend{head: bad}
		s.SetBackend(b)
		rejectNodeInfo57(t, httpNodeInfo57(t, s), grpcNodeInfo57(t, s), 502, codes.DataLoss, "invalid local block header")
		if b.headReads != 2 || len(b.numbers) != 0 || len(b.hashes) != 0 {
			t.Fatalf("expected one head per transport: %d %v %v", b.headReads, b.numbers, b.hashes)
		}
	})
	t.Run("containing-header-only-rejected", func(t *testing.T) {
		b := positiveTxBackend53(t, zero)
		b.containing.BlockHeader.RawData.WitnessId = -1
		target := target53(t, b.row)
		s.SetBackend(b)
		assertTxError53(t, requestTx53(t, s, target), -32005, "invalid local block header")
		callsTx53(t, b, target, 1, 0, 0)
	})
}

func TestNileHeaderShapePreservesLookupPriority68(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	good := historicalShape68(t, false)
	bad := proto.Clone(good).(*core.Block)
	bad.BlockHeader.RawData.Version = -1
	number := bad.GetBlockHeader().GetRawData().GetNumber()
	t.Run("read-error-before-header", func(t *testing.T) {
		b := &rpc45Backend{head: good, zero: zero, response: bad, readErr: errors.New("private lookup detail")}
		s.SetBackend(b)
		want44Err(t, byHeight66(t, s, number, true), -32603, "could not read selected local block")
		reads66(t, b, []int64{number}, nil)
	})
	t.Run("head-rebind-before-header", func(t *testing.T) {
		replacement := &rpc45Backend{head: good, zero: zero, response: good}
		b := &rpc45Backend{head: bad, onHead: func() { s.SetBackend(replacement) }}
		s.SetBackend(b)
		want44Err(t, rpc44(t, s, "68", "eth_blockNumber", "[]"), -32001, "node state source changed; retry")
		reads66(t, b, nil, nil)
		if replacement.headReads != 0 {
			t.Fatal("head check read from the replacement source")
		}
		want44String(t, rpc44(t, s, "68", "eth_blockNumber", "[]"), fmt.Sprintf("0x%x", number))
		reads66(t, replacement, nil, nil)
	})
	t.Run("legacy-not-hardened", func(t *testing.T) {
		legacy := New(config.Default(), slog.Default())
		b := &rpc45Backend{head: bad, response: bad}
		legacy.SetBackend(b)
		want44Block(t, byHeight66(t, legacy, number, false), fmt.Sprintf("0x%x", number),
			blockID53(t, bad.GetBlockHeader().GetRawData()))
		reads66(t, b, []int64{number}, nil)
	})
}
