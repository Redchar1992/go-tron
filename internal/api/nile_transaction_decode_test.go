package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func clientTx62(result json.RawMessage) (*core.Transaction, []byte, error) {
	var object struct{ Input string }
	if json.Unmarshal(result, &object) != nil || !strings.HasPrefix(object.Input, "0x") {
		return nil, nil, errors.New("missing hex input")
	}
	b, err := hex.DecodeString(object.Input[2:])
	if err != nil {
		return nil, nil, err
	}
	var decoded core.Transaction
	if err := proto.Unmarshal(b, &decoded); err != nil {
		return nil, b, err
	}
	return &decoded, b, nil
}

func assertClientTx62(t *testing.T, result json.RawMessage, b *core.Block, i int) {
	t.Helper()
	want := b.GetTransactions()[i]
	assertTx53(t, rpc44Reply{Result: result}, want, b, i)
	decoded, raw, err := clientTx62(result)
	if err != nil || !proto.Equal(decoded, want) ||
		!bytes.Equal(raw, marshal53(t, want)) || !bytes.Equal(target53(t, decoded), target53(t, want)) {
		t.Errorf("client did not decode the returned input as the original transaction: %v", err)
	}
}

func cleanJSONOracle62(t *testing.T, original, model proto.Message) {
	t.Helper()
	if err := (proto.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(marshal53(t, original), model); err != nil {
		t.Fatal(err)
	}
}

func assertNativeTx62(t *testing.T, r txWallet54Reply, original *core.Transaction) {
	t.Helper()
	wantHTTP := new(core.Transaction)
	cleanJSONOracle62(t, original, wantHTTP)
	if r.http != 200 || r.code != codes.OK || !proto.Equal(r.protoHTTP, wantHTTP) || !proto.Equal(r.grpc, original) {
		t.Errorf("native transaction changed: HTTP %d %s gRPC %s %q", r.http, r.body, r.code, r.message)
	}
}

func assertNativeBlock62(t *testing.T, out walletReply47, original *core.Block) {
	t.Helper()
	wantHTTP := new(core.Block)
	cleanJSONOracle62(t, original, wantHTTP)
	if out.httpCode != 200 || out.grpcCode != codes.OK || !proto.Equal(out.jsonBlock, wantHTTP) || !proto.Equal(out.grpcBlock, original) {
		t.Errorf("native block changed: HTTP %d %s gRPC %s %q", out.httpCode, out.httpBody, out.grpcCode, out.grpcMessage)
	}
}

func TestNileTransactionDecodeOriginal(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	for _, c := range []struct {
		name          string
		target        int
		invalidMember int
		edit          func([]*core.Transaction)
	}{
		{"valid-unknown", 0, -1, func(rows []*core.Transaction) {
			legal := []byte{0xa0, 0x06, 0x01}
			rows[0].ProtoReflect().SetUnknown(legal)
			rows[0].RawData.ProtoReflect().SetUnknown(legal)
			rows[1].Ret[0].ProtoReflect().SetUnknown(legal)
			rows[1].RawData.Data = []byte{0x80} // opaque known bytes, not protobuf to interpret
		}},
		{"target-wire", 0, 0, func(rows []*core.Transaction) { rows[0].ProtoReflect().SetUnknown([]byte{0x80}) }},
		{"other-raw", 0, 1, func(rows []*core.Transaction) { rows[1].RawData.ProtoReflect().SetUnknown([]byte{0x80}) }},
		{"other-result", 0, 1, func(rows []*core.Transaction) { rows[1].Ret[0].ProtoReflect().SetUnknown([]byte{0x80}) }},
		{"restored", 1, -1, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rows := containingRows61()
			if c.edit != nil {
				c.edit(rows)
			}
			// Prove the wire failure independently of the API and bind the
			// actual bytes (including the invalid tail) to the fixture root.
			for i, tx := range rows {
				var decoded core.Transaction
				err := proto.Unmarshal(marshal53(t, tx), &decoded)
				if (err != nil) != (i == c.invalidMember) {
					t.Fatalf("independent protobuf oracle failed at member %d: %v", i, err)
				}
			}
			candidate := newTxBlock53(t, rows)
			raw := candidate.GetBlockHeader().GetRawData()
			id := blockID53(t, raw)
			target := rows[c.target]
			txID := target53(t, target)
			bad := c.invalidMember >= 0
			t.Logf("case=%s block=%s root=%x target=%x index=%d invalidMember=%d",
				c.name, id, root53(t, rows), txID, c.target, c.invalidMember)

			t.Run("transaction", func(t *testing.T) {
				b := lookupBackend61(t, zero, candidate, target)
				s.SetBackend(b)
				native := queryTxWallet54(t, s, txID, nil)
				callsTx53(t, b, txID, 2, 0, 0)
				rpc := requestTx53(t, s, txID)
				clientDecodes := false
				if rpc.Result != nil {
					_, _, err := clientTx62(rpc.Result)
					clientDecodes = err == nil
				}
				code := 0
				if rpc.Error != nil {
					code = rpc.Error.Code
				}
				t.Logf("case=%s operation=transaction http=%d grpc=%s rpcCode=%d rpcResult=%t inputDecoded=%t txReads=%d headReads=%d zeroReads=%d",
					c.name, native.http, native.code, code, rpc.Result != nil, clientDecodes, len(b.targets), b.heads, b.zeros)
				if bad {
					assertTxWallet54(t, native, 502, codes.DataLoss, "invalid local transaction data", nil)
					resultTxIssue61(t, rpc, -32014, "invalid local transaction data")
					callsTx53(t, b, txID, 3, 0, 0)
				} else {
					assertNativeTx62(t, native, target)
					if rpc.Error != nil {
						t.Errorf("want transaction, got %+v", rpc.Error)
					} else {
						assertClientTx62(t, rpc.Result, candidate, c.target)
					}
					callsTx53(t, b, txID, 3, 1, 1)
				}
			})

			for _, q := range walletTargets59(t, candidate) {
				t.Run(q.method, func(t *testing.T) {
					b := &walletBody59Backend{rpc45Backend: rpc45Backend{head: candidate, response: candidate, zero: zero}}
					s.SetBackend(b)
					native := query47(t, s, q)
					t.Logf("case=%s operation=%s http=%d grpc=%s httpObject=%t grpcObject=%t", c.name, q.method,
						native.httpCode, native.grpcCode, native.jsonBlock != nil, native.grpcBlock != nil)
					if bad {
						nativeBody59(t, native, 502, codes.DataLoss, nil, "invalid local transaction data")
					} else {
						assertNativeBlock62(t, native, candidate)
					}
					readCounts59(t, b, q.method, id[2:], raw.GetNumber())
				})
			}

			for _, q := range selectors55(id, raw.GetNumber()) {
				for _, opt := range []string{"false", "true"} {
					t.Run(q.name+"/"+opt, func(t *testing.T) {
						b := &blockTx55Backend{rpc45Backend: rpc45Backend{head: candidate, response: candidate, zero: zero}}
						s.SetBackend(b)
						got := q.call(t, s, opt)
						code, undecodable := 0, 0
						if got.Error != nil {
							code = got.Error.Code
						}
						if got.Result != nil && opt == "true" {
							var obj struct{ Transactions []json.RawMessage }
							if err := json.Unmarshal(got.Result, &obj); err != nil {
								t.Fatalf("invalid block result: %v", err)
							}
							for i, item := range obj.Transactions {
								if _, _, err := clientTx62(item); err != nil {
									undecodable++
								}
								if !bad {
									assertClientTx62(t, item, candidate, i)
								}
							}
						}
						t.Logf("case=%s operation=rpc-block-%s full=%s rpcCode=%d rpcResult=%t undecodable=%d",
							c.name, q.name, opt, code, got.Result != nil, undecodable)
						if bad {
							resultTxIssue61(t, got, -32014, "invalid local transaction data")
						} else {
							assertBlockTx55(t, got, candidate, opt == "true")
						}
						// Existing G45 source checks still run; no transaction
						// retry or historical read is added for decoding.
						blocksOnly55(t, b, 1, q.wantNumbers, q.wantHashes)
					})
				}
			}
		})
	}
}
