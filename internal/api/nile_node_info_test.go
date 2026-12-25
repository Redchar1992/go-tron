package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type httpInfo57 struct {
	code   int
	fields map[string]json.RawMessage
}

type grpcInfo57 struct {
	code    codes.Code
	text    string
	message *core.NodeInfo
}

func httpNodeInfo57(t *testing.T, s *Server) httpInfo57 {
	t.Helper()
	r := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/wallet/getnodeinfo", nil))
	reply := httpInfo57{code: r.Code}
	if r.Header().Get("Content-Type") != "application/json" || json.Unmarshal(r.Body.Bytes(), &reply.fields) != nil {
		t.Fatalf("invalid HTTP diagnostics envelope: %d %s", r.Code, r.Body)
	}
	t.Logf("HTTP=%d body=%s", r.Code, r.Body)
	return reply
}

func grpcNodeInfo57(t *testing.T, s *Server) grpcInfo57 {
	t.Helper()
	var path string
	v, err := grpcDesc46(t, walletGRPCServiceDesc, "GetNodeInfo").Handler(&walletGRPCServer{api: s}, t.Context(), func(v any) error {
		if _, ok := v.(*apiProto.EmptyMessage); !ok {
			t.Fatalf("wrong GetNodeInfo decode type %T", v)
		}
		return nil
	}, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		path = info.FullMethod
		return next(ctx, req)
	})
	if path != "/protocol.Wallet/GetNodeInfo" {
		t.Fatalf("wrong descriptor path: %s", path)
	}
	msg, _ := v.(*core.NodeInfo)
	g := grpcInfo57{status.Code(err), status.Convert(err).Message(), msg}
	t.Logf("gRPC=%s path=%s hasObject=%t decimalHeight=%q error=%q", g.code, path, msg != nil, msg.GetBlock(), g.text)
	return g
}

func expectedNodeInfo57(t *testing.T, cfg *config.Config, h httpInfo57, g grpcInfo57, b *core.Block) {
	t.Helper()
	raw := b.GetBlockHeader().GetRawData()
	num := fmt.Sprint(raw.GetNumber())
	id := blockID53(t, raw)[2:]
	if h.code != http.StatusOK || len(h.fields) != 4 ||
		string(h.fields["headBlockNum"]) != num || string(h.fields["headBlockId"]) != fmt.Sprintf("%q", id) ||
		string(h.fields["p2pVersion"]) != fmt.Sprint(cfg.Net.P2PVersion) || string(h.fields["p2pPort"]) != fmt.Sprint(cfg.Net.P2PPort) {
		t.Errorf("want only configured p2p fields and snapshot num=%s id=%s, got %+v", num, id, h)
	}
	if g.code != codes.OK || !proto.Equal(g.message, &core.NodeInfo{Block: num}) {
		t.Errorf("want only the decimal GetNodeInfo projection %s, got %+v", num, g)
	}
}

func rejectNodeInfo57(t *testing.T, h httpInfo57, g grpcInfo57, httpCode int, code codes.Code, text string) {
	t.Helper()
	if h.code != httpCode || len(h.fields) != 1 || string(h.fields["Error"]) != fmt.Sprintf("%q", text) {
		t.Errorf("want HTTP %d with only error %q, got %+v", httpCode, text, h)
	}
	if g.code != code || g.text != text || g.message != nil {
		t.Errorf("want gRPC %s with only error %q, got %+v", code, text, g)
	}
}

func TestNileNodeInfoOriginal(t *testing.T) {
	cfg, genesis := nile44(t)
	foreign := mainnet44(t)
	good := newTxBlock53(t, []*core.Transaction{newTx53(163)})
	negative := proto.Clone(good).(*core.Block)
	negative.BlockHeader.RawData.Number = -1
	negativeTime := proto.Clone(good).(*core.Block)
	negativeTime.BlockHeader.RawData.Timestamp = -1
	wrongParent := proto.Clone(good).(*core.Block)
	wrongParent.BlockHeader.RawData.Number = 1
	wrongParent.BlockHeader.RawData.ParentHash = make([]byte, 32)
	later := proto.Clone(good).(*core.Block)
	later.BlockHeader.RawData.Number = 95
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, text string
		head, next *core.Block
		http       int
		grpc       codes.Code
		rebind     bool
	}{
		{"good", "", good, nil, 200, codes.OK, false},
		{"genesis", "", genesis, nil, 200, codes.OK, false},
		{"nil", "selected local block is unavailable", nil, nil, 503, codes.Unavailable, false},
		{"missing-raw", "selected local block is unavailable", &core.Block{BlockHeader: &core.BlockHeader{}}, nil, 503, codes.Unavailable, false},
		{"negative", "invalid local block header", negative, nil, 502, codes.DataLoss, false},
		{"negative-time", "invalid local block header", negativeTime, nil, 502, codes.DataLoss, false},
		{"foreign-zero", "local block does not match the Nile genesis identity", foreign, nil, 502, codes.DataLoss, false},
		{"wrong-parent-one", "local block does not match the Nile genesis identity", wrongParent, nil, 502, codes.DataLoss, false},
		{"changed-revision", "node state source changed; retry", good, nil, 503, codes.Unavailable, true},
		{"two-heads", "", good, later, 200, codes.OK, false},
		{"restored", "", good, nil, 200, codes.OK, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &nowHead56Backend{current: c.head, second: c.next}
			replacement := &nowHead56Backend{current: later}
			if c.rebind {
				b.onRead = func() { s.SetBackend(replacement) }
			}
			s.SetBackend(b)
			h := httpNodeInfo57(t, s)
			httpReads := b.reads
			b.reads = 0
			s.SetBackend(b)
			g := grpcNodeInfo57(t, s)
			t.Logf("case=%s HTTP=%d height=%s id=%s httpReads=%d grpc=%s grpcHeight=%q grpcObject=%t grpcReads=%d replacementReads=%d",
				c.name, h.code, h.fields["headBlockNum"], h.fields["headBlockId"], httpReads,
				g.code, g.message.GetBlock(), g.message != nil, b.reads, replacement.reads)
			if c.http == 200 {
				expectedNodeInfo57(t, cfg, h, g, c.head)
			} else {
				rejectNodeInfo57(t, h, g, c.http, c.grpc, c.text)
			}
			if httpReads != 1 {
				t.Errorf("HTTP HeadBlock reads = %d, want 1", httpReads)
			}
			checkHeadReads56(t, b, 1)
			checkHeadReads56(t, replacement, 0)
		})
	}
}

func TestNileNodeInfoBadProfilesAndNoBackend(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*config.Config)
	}{
		{"mismatched-network", func(c *config.Config) { c.ChainID = "0x2b6653dc" }},
		{"missing-network-owner", func(c *config.Config) { c.Network = "" }},
		{"copied-genesis", func(c *config.Config) { c.Network, c.ChainID, c.Net.P2PVersion = "", "", 0 }},
		{"wrong-configured-genesis", func(c *config.Config) { c.Genesis.Timestamp++ }},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, good := nile44(t)
			c.edit(cfg)
			s := New(cfg, slog.Default())
			b := &nowHead56Backend{current: good}
			s.SetBackend(b)
			rejectNodeInfo57(t, httpNodeInfo57(t, s), grpcNodeInfo57(t, s), 503, codes.Unavailable,
				"invalid chain identity configuration")
			checkHeadReads56(t, b, 0)
		})
	}
	t.Run("no-backend", func(t *testing.T) {
		cfg, _ := nile44(t)
		s := New(cfg, slog.Default())
		rejectNodeInfo57(t, httpNodeInfo57(t, s), grpcNodeInfo57(t, s), 503, codes.Unavailable,
			"selected local block is unavailable")
	})
}

func TestNileNodeInfoMatchesCurrentHead(t *testing.T) {
	cfg, genesis := nile44(t)
	head := newTxBlock53(t, []*core.Transaction{newTx53(131), newTx53(163)})
	child := proto.Clone(head).(*core.Block)
	child.BlockHeader.RawData.Number = 1
	child.BlockHeader.RawData.ParentHash = nile45Bytes(t, config.NileGenesisID)
	malformed := proto.Clone(head).(*core.Block)
	malformed.BlockHeader.RawData.ProtoReflect().SetUnknown([]byte{0x80})
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, text string
		block      *core.Block
		rpc, http  int
		grpc       codes.Code
	}{
		{"latest", "", head, 0, 200, codes.OK},
		{"genesis", "", genesis, 0, 200, codes.OK},
		{"valid-height-one", "", child, 0, 200, codes.OK},
		{"malformed-wire", "invalid local block header", malformed, -32005, 502, codes.DataLoss},
		{"no-capsule", "selected local block is unavailable", nil, -32001, 503, codes.Unavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &optionalReads56{nowHead56Backend: nowHead56Backend{current: c.block}}
			s.SetBackend(b)
			h, g := httpNodeInfo57(t, s), grpcNodeInfo57(t, s)
			if c.rpc != 0 {
				rejectNodeInfo57(t, h, g, c.http, c.grpc, c.text)
				assertUnavailableOrBadHead56(t, s, c.rpc, c.http, c.grpc, c.text)
			} else {
				raw := c.block.GetBlockHeader().GetRawData()
				if raw.GetTimestamp() > 0 {
					seconds := proto.Clone(raw).(*core.BlockHeaderRaw)
					seconds.Timestamp /= 1000
					t.Logf("oracle milliseconds id=%s seconds projection id=%s", blockID53(t, raw), blockID53(t, seconds))
					if blockID53(t, raw) == blockID53(t, seconds) {
						t.Fatal("fixture does not distinguish millisecond wire ID")
					}
				} else if blockID53(t, raw) != "0x"+config.NileGenesisID {
					t.Fatal("zero head does not match Nile's pinned full ID")
				}
				expectedNodeInfo57(t, cfg, h, g, c.block)
				want44String(t, rpc44(t, s, "57", "eth_blockNumber", "[]"), fmt.Sprintf("0x%x", raw.GetNumber()))
				checkNativeHead56(t, httpNow56(t, s), 200, codes.OK, "", c.block)
				checkNativeHead56(t, grpcNow56(t, s), 0, codes.OK, "", c.block)
			}
			checkHeadReads56(t, &b.nowHead56Backend, 5)
			if b.other != 0 {
				t.Fatalf("unexpected historical or transaction reads: %d", b.other)
			}
		})
	}
}

func TestNileNodeInfoRebindSameAndRestore(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	first := newTxBlock53(t, []*core.Transaction{newTx53(163)})
	b := &nowHead56Backend{current: first}
	away := &nowHead56Backend{current: rpc44Head(95)}
	b.onRead = func() {
		s.SetBackend(away)
		s.SetBackend(b)
	}
	s.SetBackend(b)
	rejectNodeInfo57(t, httpNodeInfo57(t, s), grpcNodeInfo57(t, s), 503, codes.Unavailable, "node state source changed; retry")
	assertUnavailableOrBadHead56(t, s, -32001, 503, codes.Unavailable, "node state source changed; retry")
	checkHeadReads56(t, b, 5)
	checkHeadReads56(t, away, 0)

	b.onRead = nil
	expectedNodeInfo57(t, cfg, httpNodeInfo57(t, s), grpcNodeInfo57(t, s), first)
	checkHeadReads56(t, b, 7)
	checkHeadReads56(t, away, 0)
}

func TestNileNodeInfoLegacyAndSolidityInventory(t *testing.T) {
	t.Run("legacy-unbound", func(t *testing.T) {
		cfg := config.Default()
		s := New(cfg, slog.Default())
		h, g := httpNodeInfo57(t, s), grpcNodeInfo57(t, s)
		if h.code != http.StatusOK || len(h.fields) != 2 ||
			string(h.fields["p2pVersion"]) != fmt.Sprint(cfg.Net.P2PVersion) || string(h.fields["p2pPort"]) != fmt.Sprint(cfg.Net.P2PPort) ||
			g.code != codes.OK || !proto.Equal(g.message, &core.NodeInfo{}) {
			t.Fatalf("legacy diagnostic without a backend changed: HTTP=%+v gRPC=%+v", h, g)
		}
		head := rpc44Head(7)
		b := &nowHead56Backend{current: head}
		s.SetBackend(b)
		expectedNodeInfo57(t, cfg, httpNodeInfo57(t, s), grpcNodeInfo57(t, s), head)
		checkHeadReads56(t, b, 2)
	})
	t.Run("solidity-has-no-diagnostic-alias", func(t *testing.T) {
		for _, method := range walletSolidityGRPCServiceDesc.Methods {
			if method.MethodName == "GetNodeInfo" {
				t.Fatal("GetNodeInfo must stay out of the Solidity descriptor")
			}
		}
	})
}
