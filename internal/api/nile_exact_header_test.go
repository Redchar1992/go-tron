package api

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func childBlock60(t *testing.T) *core.Block {
	t.Helper()
	b := restoredBlock59(t)
	b.BlockHeader.RawData.Number = 1
	// Keep height-1 strictly earlier than height-91 restoredBlock59(t).
	b.BlockHeader.RawData.Timestamp -= 3000
	b.BlockHeader.RawData.ParentHash = nile45Bytes(t, config.NileGenesisID)
	return b
}

func exactRPCReads60(t *testing.T, b *walletBody59Backend, heads int, numbers []int64, ids []string) {
	t.Helper()
	t.Logf("RPC reads head=%d numbers=%v hashes=%v other=%d", b.headReads, b.numbers, b.hashes, b.other)
	if b.headReads != heads || !equalList60(b.numbers, numbers) || !equalList60(b.hashes, ids) || b.other != 0 {
		t.Error("unexpected RPC reads")
	}
}

func equalList60[T comparable](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	for i, v := range a {
		if v != b[i] {
			return false
		}
	}
	return true
}

func TestNileExactHeaderOriginal(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name, exactText, latestText, rpcText string
		code                                 int
		edit                                 func(*core.Block)
	}{
		{"correct-child", "", "", "", 0, nil},
		{"foreign-parent", "local block conflicts with requested height, ID, or Nile genesis",
			"local block does not match the Nile genesis identity", "local block does not match the Nile genesis identity", -32002,
			func(b *core.Block) { b.BlockHeader.RawData.ParentHash[31] ^= 1 }},
		{"bad-header-wire", "invalid local block header", "invalid local block header", "invalid local block header", -32005,
			func(b *core.Block) {
				b.BlockHeader.RawData.Number = 91
				b.BlockHeader.RawData.ProtoReflect().SetUnknown([]byte{0x80})
			}},
		{"recovered-child", "", "", "", 0, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			candidate := childBlock60(t)
			if c.edit != nil {
				c.edit(candidate)
			}
			raw := candidate.GetBlockHeader().GetRawData()
			id := blockID53(t, raw)
			root := root53(t, candidate.Transactions)
			if !bytes.Equal(root, raw.GetTxTrieRoot()) {
				t.Fatal("transaction body must be a valid control, independent of the header case")
			}
			t.Logf("case=%s candidate=%s height=%d parent=%x unknown=%x independentRoot=%x",
				c.name, id, raw.GetNumber(), raw.GetParentHash(), raw.ProtoReflect().GetUnknown(), root)
			for _, q := range walletTargets59(t, candidate) {
				t.Run(q.method, func(t *testing.T) {
					b := &walletBody59Backend{rpc45Backend: rpc45Backend{head: candidate, response: candidate, zero: zero}}
					s.SetBackend(b)
					out := query47(t, s, q)
					t.Logf("case=%s native=%s http=%d grpc=%s httpObject=%t grpcObject=%t", c.name, q.method,
						out.httpCode, out.grpcCode, out.jsonBlock != nil, out.grpcBlock != nil)
					if c.code == 0 {
						nativeBody59(t, out, 200, codes.OK, candidate, "")
					} else {
						text := c.exactText
						if q.method == "GetNowBlock" {
							text = c.latestText
						}
						nativeBody59(t, out, 502, codes.DataLoss, nil, text)
					}
					readCounts59(t, b, q.method, id[2:], raw.GetNumber())
				})
			}
			for _, q := range selectors55(id, raw.GetNumber())[1:] {
				for _, option := range []string{"false", "true"} {
					t.Run(q.name+"/"+option, func(t *testing.T) {
						// Only the selected capsule under test is invalid.
						b := &walletBody59Backend{rpc45Backend: rpc45Backend{head: restoredBlock59(t), response: candidate, zero: zero}}
						s.SetBackend(b)
						reply := q.call(t, s, option)
						actual := 0
						if reply.Error != nil {
							actual = reply.Error.Code
						}
						t.Logf("case=%s rpc=%s full=%s code=%d result=%t", c.name, q.name, option, actual, reply.Result != nil)
						if c.code == 0 {
							assertBlockTx55(t, reply, candidate, option == "true")
							exactRPCReads60(t, b, 1, q.wantNumbers, q.wantHashes)
							return
						}
						if reply.Result != nil || reply.Error == nil || actual != c.code || reply.Error.Message != c.rpcText {
							t.Errorf("want error %d %q without partial block", c.code, c.rpcText)
						}
						heights := q.wantNumbers[:len(q.wantNumbers)-1] // reject before the existing zero point check
						exactRPCReads60(t, b, 1, heights, q.wantHashes)
					})
				}
			}
		})
	}
}

func TestNileExactHeaderEvidence(t *testing.T) {
	cfg, zero := nile44(t)
	legacyProof := restoredBlock59(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name      string
		candidate *core.Block
		missing   bool
	}{
		{"true-genesis", zero, false},
		{"historical-head-only", nile45Sample(t), false},
		{"missing-parent-one", childBlock60(t), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := proto.Clone(c.candidate).(*core.Block)
			raw := b.GetBlockHeader().GetRawData()
			if c.missing {
				raw.ParentHash = nil
			}
			id := blockID53(t, raw)
			if c.name == "historical-head-only" && id != nile45Hash {
				t.Fatal("historical header ID changed")
			}
			if c.name == "true-genesis" && id != "0x"+config.NileGenesisID {
				t.Fatal("genesis full ID does not match")
			}
			t.Logf("evidence case=%s id=%s height=%d parent=%x root=%x timeMS=%d", c.name, id, raw.GetNumber(), raw.GetParentHash(), raw.GetTxTrieRoot(), raw.GetTimestamp())
			for _, q := range walletTargets59(t, b)[:2] {
				backend := &walletBody59Backend{rpc45Backend: rpc45Backend{head: legacyProof, zero: zero, response: b}}
				s.SetBackend(backend)
				if c.missing {
					nativeBody59(t, query47(t, s, q), 502, codes.DataLoss, nil, "local block conflicts with requested height, ID, or Nile genesis")
				} else {
					nativeBody59(t, query47(t, s, q), 200, codes.OK, b, "")
				}
				readCounts59(t, backend, q.method, id[2:], raw.GetNumber())
			}
			for _, q := range selectors55(id, raw.GetNumber())[1:] {
				for _, full := range []string{"false", "true"} {
					backend := &walletBody59Backend{rpc45Backend: rpc45Backend{head: legacyProof, zero: zero, response: b}}
					s.SetBackend(backend)
					reply := q.call(t, s, full)
					heads, numbers := 1, q.wantNumbers
					switch {
					case c.missing:
						want44Err(t, reply, -32002, "local block does not match the Nile genesis identity")
						numbers = numbers[:len(numbers)-1]
					case c.name == "historical-head-only" && full == "true":
						want44Err(t, reply, -32001, "selected local block transaction body is unavailable")
					case c.name == "historical-head-only":
						if got := decodeBlock55(t, reply, b, raw.GetTimestamp()/1000); string(got) != "null" {
							t.Fatal("historical header-only projection is not an empty-body proof")
						}
					default:
						assertBlockTx55(t, reply, b, full == "true")
					}
					if raw.GetNumber() == 0 {
						// Existing canonical zero checks, not a new read path.
						if q.name == "hash" {
							heads = 2
						} else {
							numbers = []int64{0}
						}
					}
					exactRPCReads60(t, backend, heads, numbers, q.wantHashes)
				}
			}
		})
	}
}

func TestNileExactHeaderPreservesLegalUnknown(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	candidate := childBlock60(t)
	raw := candidate.GetBlockHeader().GetRawData()
	wire := protowire.AppendVarint(protowire.AppendTag(nil, 125, protowire.VarintType), 29)
	wire = protowire.AppendBytes(protowire.AppendTag(wire, 126, protowire.BytesType), []byte{1, 5, 8})
	clean := proto.Clone(candidate).(*core.Block)
	cleanID := blockID53(t, clean.GetBlockHeader().GetRawData())
	raw.ProtoReflect().SetUnknown(wire)
	id := blockID53(t, raw)
	if id == cleanID {
		t.Fatal("legal unknown fields must affect the independent raw ID")
	}
	t.Logf("legal unknown=%x rawID=%s withoutUnknown=%s timeMS=%d", wire, id, cleanID, raw.GetTimestamp())
	for _, q := range walletTargets59(t, candidate) {
		backend := &walletBody59Backend{rpc45Backend: rpc45Backend{head: candidate, zero: zero, response: candidate}}
		s.SetBackend(backend)
		got := query47(t, s, q)
		// Wallet fields omit unknown wire data. The
		// selector is nevertheless matched to the unmodified raw header.
		t.Logf("legal unknown method=%s http=%d grpc=%s grpcID=%s walletJSON=%s", q.method, got.httpCode, got.grpcCode,
			summary47(got.grpcBlock), got.httpBody)
		var response struct{ BlockID string }
		if json.Unmarshal([]byte(got.httpBody), &response) != nil || response.BlockID != id[2:] || got.httpCode != 200 || got.grpcCode != codes.OK || !proto.Equal(got.jsonBlock, clean) ||
			!proto.Equal(got.grpcBlock, candidate) ||
			!bytes.Equal(got.grpcBlock.GetBlockHeader().GetRawData().ProtoReflect().GetUnknown(), wire) {
			t.Fatal("expected original proto wire at gRPC and Wallet JSON with the original block ID")
		}
		readCounts59(t, backend, q.method, id[2:], 1)
	}
	for _, q := range selectors55(id, 1)[1:] {
		for _, opt := range []string{"false", "true"} {
			backend := &walletBody59Backend{rpc45Backend: rpc45Backend{head: candidate, zero: zero, response: candidate}}
			s.SetBackend(backend)
			assertBlockTx55(t, q.call(t, s, opt), candidate, opt == "true")
			exactRPCReads60(t, backend, 1, q.wantNumbers, q.wantHashes)
		}
	}
	backend := &walletBody59Backend{rpc45Backend: rpc45Backend{head: candidate, zero: zero, response: candidate}}
	s.SetBackend(backend)
	q := id47(t, cleanID[2:])
	nativeBody59(t, query47(t, s, q), 502, codes.DataLoss, nil, "local block conflicts with requested height, ID, or Nile genesis")
	readCounts59(t, backend, q.method, cleanID[2:], 1)
	backend = &walletBody59Backend{rpc45Backend: rpc45Backend{head: candidate, zero: zero, response: candidate}}
	s.SetBackend(backend)
	rpc := selectors55(cleanID, 1)[2]
	want44Err(t, rpc.call(t, s, "true"), -32004, "local block does not match requested height or hash")
	exactRPCReads60(t, backend, 1, nil, rpc.wantHashes)
}

func TestNileExactMalformedZero(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	bad := proto.Clone(zero).(*core.Block)
	bad.BlockHeader.RawData.ProtoReflect().SetUnknown([]byte{0x80})
	id := blockID53(t, bad.GetBlockHeader().GetRawData())
	goodHead := restoredBlock59(t)
	t.Logf("malformed zero rawID=%s expectedGenesis=%s", id, nileRPCGenesis44)
	for _, q := range walletTargets59(t, bad)[:2] {
		b := &walletBody59Backend{rpc45Backend: rpc45Backend{head: goodHead, zero: bad, response: bad}}
		s.SetBackend(b)
		nativeBody59(t, query47(t, s, q), 502, codes.DataLoss, nil, "invalid local block header")
		readCounts59(t, b, q.method, id[2:], 0)
	}
	for _, q := range selectors55(id, 0)[1:] {
		b := &walletBody59Backend{rpc45Backend: rpc45Backend{head: goodHead, zero: bad, response: bad}}
		s.SetBackend(b)
		want44Err(t, q.call(t, s, "false"), -32005, "invalid local block header")
		if q.name == "height" {
			exactRPCReads60(t, b, 1, []int64{0}, nil)
		} else {
			exactRPCReads60(t, b, 1, nil, q.wantHashes)
		}
	}
}

func TestNileExactHeaderRebindAndRecover(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	candidate := childBlock60(t)
	raw := candidate.GetBlockHeader().GetRawData()
	id := blockID53(t, raw)
	for _, q := range walletTargets59(t, candidate)[:2] {
		t.Run(q.method, func(t *testing.T) {
			good := &walletBody59Backend{rpc45Backend: rpc45Backend{head: candidate, response: candidate, zero: zero}}
			stale := &walletBody59Backend{rpc45Backend: rpc45Backend{head: candidate, response: candidate, zero: zero,
				onRead: func() { s.SetBackend(good) }}}
			nativeBody59(t, query47(t, s, q, func() { s.SetBackend(stale) }), 503, codes.Unavailable, nil, "node state source changed; retry")
			readCounts59(t, stale, q.method, id[2:], 1)
			exactRPCReads60(t, good, 0, nil, nil)
			nativeBody59(t, query47(t, s, q), 200, codes.OK, candidate, "")
			readCounts59(t, good, q.method, id[2:], 1)
		})
	}
	for _, q := range selectors55(id, 1)[1:] {
		t.Run("rpc/"+q.name, func(t *testing.T) {
			good := &walletBody59Backend{rpc45Backend: rpc45Backend{head: candidate, response: candidate, zero: zero}}
			stale := &walletBody59Backend{rpc45Backend: rpc45Backend{head: candidate, response: candidate, zero: zero,
				onRead: func() { s.SetBackend(good) }}}
			s.SetBackend(stale)
			want44Err(t, q.call(t, s, "true"), -32001, "node state source changed; retry")
			exactRPCReads60(t, stale, 1, q.wantNumbers, q.wantHashes)
			exactRPCReads60(t, good, 0, nil, nil)
			assertBlockTx55(t, q.call(t, s, "true"), candidate, true)
			exactRPCReads60(t, good, 1, q.wantNumbers, q.wantHashes)
		})
	}
}
