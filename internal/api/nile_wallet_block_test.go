package api

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const nile47WrongID = "000000000466671b4bfe80b8ce9056ce4c535deff6da1970b7bb3ca8f00df103"

type walletTarget47 struct {
	method, path string
	in           proto.Message
}

func number47(n int64) walletTarget47 {
	return walletTarget47{"GetBlockByNum", fmt.Sprintf("/wallet/getblockbynum?num=%d", n),
		&apiProto.NumberMessage{Num: n}}
}

func id47(t *testing.T, id string) walletTarget47 {
	t.Helper()
	return walletTarget47{"GetBlockById", "/wallet/getblockbyid?value=0x" + id,
		&apiProto.BytesMessage{Value: nile45Bytes(t, id)}}
}

type walletReply47 struct {
	httpCode    int
	httpBody    string
	jsonBlock   *core.Block
	grpcCode    codes.Code
	grpcMessage string
	grpcBlock   *core.Block
}

func query47(t *testing.T, s *Server, q walletTarget47, before ...func()) walletReply47 {
	t.Helper()
	if len(before) != 0 {
		before[0]()
	}
	r := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest("GET", q.path, nil))
	out := walletReply47{httpCode: r.Code, httpBody: r.Body.String()}
	if r.Code == 200 {
		out.jsonBlock = new(core.Block)
		if err := protojson.Unmarshal(r.Body.Bytes(), out.jsonBlock); err != nil {
			t.Fatalf("native JSON: %v", err)
		}
	}
	if len(before) != 0 {
		before[0]()
	}
	w := &walletGRPCServer{api: s}
	res, err := grpcDesc46(t, walletGRPCServiceDesc, q.method).Handler(w, t.Context(), func(dst any) error {
		proto.Merge(dst.(proto.Message), q.in)
		return nil
	}, nil)
	out.grpcCode = status.Code(err)
	out.grpcMessage = status.Convert(err).Message()
	out.grpcBlock, _ = res.(*core.Block)
	return out
}

func summary47(b *core.Block) string {
	if b.GetBlockHeader().GetRawData() == nil {
		return "none"
	}
	id, err := block.ID(b)
	if err != nil {
		return "invalid"
	}
	return fmt.Sprintf("%d:%d:%x", b.GetBlockHeader().GetRawData().GetNumber(),
		b.GetBlockHeader().GetRawData().GetTimestamp(), id)
}

func TestNileNativeBlockOriginal(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	h := nile45Sample(t)
	if got := summary47(h); got != "73819931:1798011552000:"+nile45Hash[2:] {
		t.Fatalf("pinned historical header did not reconstruct: %s", got)
	}
	s.SetBackend(&rpc45Backend{head: h, zero: zero, response: h})
	for _, tc := range []struct {
		name, grpc string
		target     walletTarget47
		http       int
	}{
		{"height", "OK", number47(nile45Height), 200},
		{"wrong-height", "DataLoss", number47(nile45Height - 1), 502},
		{"wrong-id-same-height", "DataLoss", id47(t, nile47WrongID), 502},
		{"id", "OK", id47(t, nile45Hash[2:]), 200},
	} {
		out := query47(t, s, tc.target)
		t.Logf("original case=%s request=%s method=%s http=%d json=%s grpc=%s protobuf=%s",
			tc.name, tc.target.path, tc.target.method, out.httpCode, summary47(out.jsonBlock), out.grpcCode, summary47(out.grpcBlock))
		if out.httpCode != tc.http || out.grpcCode.String() != tc.grpc {
			t.Errorf("%s: want HTTP %d and gRPC %s", tc.name, tc.http, tc.grpc)
		}
		if tc.http == 200 && (!proto.Equal(h, out.jsonBlock) || !proto.Equal(h, out.grpcBlock)) {
			t.Errorf("%s: correct read changed native block", tc.name)
		}
		if tc.http != 200 && (out.jsonBlock != nil || out.grpcBlock != nil) {
			t.Errorf("%s: mismatch returned a block", tc.name)
		}
	}
}

func run47(t *testing.T, s *Server, name string, q walletTarget47, httpCode int, code codes.Code, want *core.Block, why string, before ...func()) {
	t.Helper()
	out := query47(t, s, q, before...)
	t.Logf("matrix case=%s request=%s method=%s http=%d json=%s grpc=%s protobuf=%s message=%q",
		name, q.path, q.method, out.httpCode, summary47(out.jsonBlock), out.grpcCode, summary47(out.grpcBlock), out.grpcMessage)
	if out.httpCode != httpCode || out.grpcCode != code {
		t.Fatalf("unexpected statuses: HTTP %d %s; gRPC %s %s", out.httpCode, out.httpBody, out.grpcCode, out.grpcMessage)
	}
	if code == codes.OK {
		if want == nil || !proto.Equal(out.jsonBlock, want) || !proto.Equal(out.grpcBlock, want) {
			t.Fatal("native protobuf result changed")
		}
		return
	}
	var errJSON map[string]string
	if out.jsonBlock != nil || out.grpcBlock != nil || out.grpcMessage != why ||
		json.Unmarshal([]byte(out.httpBody), &errJSON) != nil || len(errJSON) != 1 || errJSON["Error"] != why {
		t.Fatalf("error is not payload-free, sanitized, and equivalent: HTTP %s, gRPC %q", out.httpBody, out.grpcMessage)
	}
}

func reads47(t *testing.T, b *rpc45Backend, heights []int64, hashes []string) {
	t.Helper()
	t.Logf("lookups heights=%v ids=%v heads=%d", b.numbers, b.hashes, b.headReads)
	if fmt.Sprint(b.numbers) != fmt.Sprint(heights) || fmt.Sprint(b.hashes) != fmt.Sprint(hashes) || b.headReads != 0 {
		t.Fatalf("extra, missing, or changed lookup: height=%v id=%v head=%d", b.numbers, b.hashes, b.headReads)
	}
}

func TestNileNativeBlockUnavailableAndMalformed(t *testing.T) {
	cfg, zero := nile44(t)
	h := nile45Sample(t)
	negative := nile45Sample(t)
	negative.BlockHeader.RawData.Timestamp = -1
	for _, c := range []struct {
		name     string
		response *core.Block
		readErr  error
		httpCode int
		code     codes.Code
		why      string
	}{
		{"nil-capsule", nil, nil, 503, codes.Unavailable, "block lookup is not available"},
		{"empty-capsule", &core.Block{}, nil, 502, codes.DataLoss, "invalid local block header"},
		{"no-raw", &core.Block{BlockHeader: &core.BlockHeader{}}, nil, 502, codes.DataLoss, "invalid local block header"},
		{"invalid-native-time", negative, nil, 502, codes.DataLoss, "invalid local block header"},
		{"opaque-read-error", h, errors.New("private storage diagnostic"), 503, codes.Unavailable, "could not read selected local block"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := New(cfg, slog.Default())
			b := &rpc45Backend{head: h, zero: zero, response: c.response, readErr: c.readErr}
			s.SetBackend(b)
			run47(t, s, c.name, number47(nile45Height), c.httpCode, c.code, nil, c.why)
			run47(t, s, c.name, id47(t, nile45Hash[2:]), c.httpCode, c.code, nil, c.why)
			reads47(t, b, []int64{nile45Height, nile45Height}, []string{nile45Hash[2:], nile45Hash[2:]})
		})
	}
	t.Run("no-reader", func(t *testing.T) {
		s := New(cfg, slog.Default())
		s.SetBackend(&headOnly46{head: h})
		for _, q := range []walletTarget47{number47(nile45Height), id47(t, nile45Hash[2:])} {
			run47(t, s, "no-reader", q, 503, codes.Unavailable, nil, "block lookup is not available")
		}
	})
}

func TestNileNativeBlockInvalidSelectorAndProfile(t *testing.T) {
	cfg, zero := nile44(t)
	h := nile45Sample(t)
	s := New(cfg, slog.Default())
	b := &rpc45Backend{head: h, zero: zero, response: h}
	s.SetBackend(b)
	run47(t, s, "negative-height", number47(-1), 400, codes.InvalidArgument, nil, "num must be a non-negative decimal height")
	run47(t, s, "short-id", id47(t, "0102"), 400, codes.InvalidArgument, nil, "value must be a 32-byte block id hex")
	run47(t, s, "negative-id-height", id47(t, "8"+nile45Hash[3:]), 400, codes.InvalidArgument, nil, "block id encodes a negative height")
	mixed, _ := nile44(t)
	mixed.ChainID = "0x2b6653dc"
	unbound, _ := nile44(t)
	unbound.ChainID, unbound.Network, unbound.Net.P2PVersion = "", "", config.Default().Net.P2PVersion
	for _, c := range []struct {
		name string
		cfg  *config.Config
	}{{"mixed-explicit", mixed}, {"unbound-nile-genesis", unbound}} {
		bad := New(c.cfg, slog.Default())
		bad.SetBackend(b)
		run47(t, bad, c.name, number47(nile45Height), 503, codes.Unavailable, nil, "invalid chain identity configuration")
		run47(t, bad, c.name, id47(t, nile45Hash[2:]), 503, codes.Unavailable, nil, "invalid chain identity configuration")
	}
	reads47(t, b, nil, nil)
}

func TestNileNativeBlockGenesis(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	b := &rpc45Backend{head: nile45Sample(t), zero: zero, response: zero}
	s.SetBackend(b)
	run47(t, s, "nile-zero", number47(0), 200, codes.OK, zero, "")
	run47(t, s, "nile-zero", id47(t, nileRPCGenesis44[2:]), 200, codes.OK, zero, "")
	mainnet := mainnet44(t)
	id, err := block.ID(mainnet)
	if err != nil {
		t.Fatal(err)
	}
	mainnetID := hex.EncodeToString(id)
	b.zero, b.response = mainnet, mainnet
	const conflict = "local block conflicts with requested height, ID, or Nile genesis"
	run47(t, s, "foreign-zero", number47(0), 502, codes.DataLoss, nil, conflict)
	run47(t, s, "foreign-zero", id47(t, mainnetID), 502, codes.DataLoss, nil, conflict)
	reads47(t, b, []int64{0, 0, 0, 0}, []string{nileRPCGenesis44[2:], nileRPCGenesis44[2:], mainnetID, mainnetID})
}

type mutatingID47 struct{ *rpc45Backend }

func (b mutatingID47) BlockByID(id []byte) (*core.Block, error) {
	res, err := b.rpc45Backend.BlockByID(id)
	if len(id) == 32 {
		id[31] = 0x02
	}
	return res, err
}

func TestNileNativeBlockSelectorIsNotMutableByBackend(t *testing.T) {
	cfg, _ := nile44(t)
	h := nile45Sample(t)
	b := &rpc45Backend{head: h, response: h}
	s := New(cfg, slog.Default())
	s.SetBackend(mutatingID47{b})
	q := id47(t, nile47WrongID)
	run47(t, s, "mutating-backend", q, 502, codes.DataLoss, nil, "local block conflicts with requested height, ID, or Nile genesis")
	reads47(t, b, nil, []string{nile47WrongID, nile47WrongID})
	if hex.EncodeToString(q.in.(*apiProto.BytesMessage).Value) != nile47WrongID {
		t.Fatal("request was modified")
	}
}

func TestNileNativeBlockRebindAndRecover(t *testing.T) {
	cfg, zero := nile44(t)
	h := nile45Sample(t)
	for _, q := range []walletTarget47{number47(nile45Height), id47(t, nile45Hash[2:])} {
		t.Run(q.method, func(t *testing.T) {
			s := New(cfg, slog.Default())
			stale := &rpc45Backend{head: h, zero: zero, response: h}
			unavailable := &rpc45Backend{head: h}
			good := &rpc45Backend{head: h, zero: zero, response: h}
			stale.onRead = func() { s.SetBackend(unavailable) }
			run47(t, s, "read-rebound", q, 503, codes.Unavailable, nil, "node state source changed; retry", func() { s.SetBackend(stale) })
			run47(t, s, "after-switch", q, 503, codes.Unavailable, nil, "block lookup is not available")
			s.SetBackend(good)
			run47(t, s, "recovered", q, 200, codes.OK, h, "")
			for _, b := range []*rpc45Backend{stale, unavailable, good} {
				if q.method == "GetBlockByNum" {
					reads47(t, b, []int64{nile45Height, nile45Height}, nil)
				} else {
					reads47(t, b, nil, []string{nile45Hash[2:], nile45Hash[2:]})
				}
			}
		})
	}
}

func TestNileNativeBlockLegacyContract(t *testing.T) {
	h := nile45Sample(t)
	s := New(config.Default(), slog.Default())
	b := &rpc45Backend{head: h, response: h}
	s.SetBackend(b)
	run47(t, s, "legacy-height", number47(nile45Height), 200, codes.OK, h, "")
	run47(t, s, "legacy-id", id47(t, nile45Hash[2:]), 200, codes.OK, h, "")
	b.readErr = errors.New("legacy opaque")
	run47(t, s, "legacy-missing", number47(nile45Height), 404, codes.NotFound, nil, "block not found")
	reads47(t, b, []int64{nile45Height, nile45Height, nile45Height, nile45Height}, []string{nile45Hash[2:], nile45Hash[2:]})
}
