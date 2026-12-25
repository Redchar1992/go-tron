package nileobserve

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// Independent test oracle for the small synthetic fixture: two leaves are
// paired, then an odd third leaf is promoted unchanged. Hash full transactions.
func smallRoot108(t *testing.T, txs []*core.Transaction) []byte {
	t.Helper()
	var leaf [3][32]byte
	if len(txs) > len(leaf) {
		t.Fatal("fixture has more than three transactions")
	}
	for i, tx := range txs {
		leaf[i] = sha256.Sum256(nativeHeader107(t, tx))
	}
	switch len(txs) {
	case 0:
		return make([]byte, 32)
	case 1:
		return leaf[0][:]
	}
	pair := sha256.Sum256(append(leaf[0][:], leaf[1][:]...))
	if len(txs) == 2 {
		return pair[:]
	}
	root := sha256.Sum256(append(pair[:], leaf[2][:]...))
	return root[:]
}

func nativeBlock108(raw *core.BlockHeaderRaw, txs ...*core.Transaction) *core.Block {
	return &core.Block{BlockHeader: &core.BlockHeader{RawData: raw}, Transactions: txs}
}

func syntheticBlockWindow108(t *testing.T) ([]byte, *core.Block, *core.Block, [6]*core.BlockHeaderRaw) {
	t.Helper()
	h := headerChain74(t)
	// Unsigned local structures only; opaque Any data and a result map
	// with one entry are carried verbatim, not interpreted or executed.
	txs := []*core.Transaction{
		{RawData: &core.TransactionRaw{Data: []byte{0x01}, Contract: []*core.Transaction_Contract{
			{Parameter: &anypb.Any{TypeUrl: "test.invalid/Opaque", Value: []byte{0x08, 0x01}}},
		}}, Ret: []*core.Transaction_Result{{Fee: 1, CancelUnfreezeV2Amount: map[string]int64{"test": 7}}}},
		{RawData: &core.TransactionRaw{Data: []byte{0x02}}, Ret: []*core.Transaction_Result{{Fee: 2}}},
		{RawData: &core.TransactionRaw{Data: []byte{0x03}}, Ret: []*core.Transaction_Result{{Fee: 3}}},
	}
	h[0].TxTrieRoot = smallRoot108(t, nil)
	h[4].TxTrieRoot = smallRoot108(t, txs)
	for i := 1; i < len(h); i++ {
		h[i].ParentHash = unhex(independentID99(t, h[i-1]))
	}
	a := sixReads74(t, h[0], h[2], observed)
	b := sixReads74(t, h[4], h[5], observed.Add(time.Second))
	supplements := make([][]byte, 3)
	for i := range supplements {
		supplements[i] = heightRecord99(t, h[i+1], h[i+1], observed.Add(time.Duration(i+2)*time.Second))
	}
	x := newWindowExchange103(t, a, b, supplements)
	out, err := recordWindow(t.Context(), x, x.now)
	if err != nil {
		t.Fatal(err)
	}
	x.closed(18)
	return out, nativeBlock108(h[0]), nativeBlock108(h[4], txs...), h
}

func compareSyntheticBlock108(t *testing.T, window []byte, candidate *core.Block, point string) {
	t.Helper()
	raw := candidate.GetBlockHeader().GetRawData()
	want := Header{Height: raw.Number, TimestampMS: raw.Timestamp, Parent: hex.EncodeToString(raw.ParentHash), ID: independentID99(t, raw)}
	wantRoot := hex.EncodeToString(smallRoot108(t, candidate.Transactions))
	var comparison windowBlockComparison
	out, err := CompareWindowBlock(bytes.NewReader(window), bytes.NewReader(nativeHeader107(t, candidate)))
	fields, oerr := object(out)
	if err != nil || oerr != nil || len(fields) != 10 || json.Unmarshal(out, &comparison) != nil ||
		comparison.Schema != "gotron.nile.window_block_comparison.v1" || comparison.Mode != "compare-window-block" ||
		comparison.Network != "nile" || comparison.Scope != "external_headers_only" ||
		!bytes.Equal(fields["ready"], []byte("false")) || !comparison.HistoricalStructureMatch ||
		comparison.CommonPoint != point || comparison.Header != want || comparison.TransactionCount != len(candidate.Transactions) ||
		comparison.TxTrieRoot != wantRoot {
		t.Fatalf("wrong synthetic comparison: bytes=%d err=%v", len(out), err)
	}
	t.Logf("synthetic point=%s height=%d full-id=%s count=%d root=%s ready=%t",
		point, want.Height, want.ID, comparison.TransactionCount, wantRoot, comparison.Ready)
}

func rejectBlock108(t *testing.T, window, candidate []byte, want error) {
	t.Helper()
	got, err := CompareWindowBlock(bytes.NewReader(window), bytes.NewReader(candidate))
	if got != nil || !errors.Is(err, want) {
		t.Fatalf("wrong rejection: want=%v got=%v result-bytes=%d", want, err, len(got))
	}
	t.Logf("%v; no result", err)
}

func TestCompareWindowBlockRoots108(t *testing.T) {
	window, empty, odd, _ := syntheticBlockWindow108(t)
	t.Run("empty-before", func(t *testing.T) { compareSyntheticBlock108(t, window, empty, "before") })
	t.Run("three-after", func(t *testing.T) { compareSyntheticBlock108(t, window, odd, "after") })
	for _, c := range []struct {
		name string
		edit func(*core.Block)
	}{
		{"changed-order", func(b *core.Block) { b.Transactions[0], b.Transactions[1] = b.Transactions[1], b.Transactions[0] }},
		{"missing-one", func(b *core.Block) { b.Transactions = b.Transactions[:2] }},
		{"changed-result-not-txid", func(b *core.Block) {
			before := sha256.Sum256(nativeHeader107(t, b.Transactions[0].RawData))
			b.Transactions[0].Ret[0].Fee++
			if before != sha256.Sum256(nativeHeader107(t, b.Transactions[0].RawData)) {
				t.Fatal("variant must keep the original txID")
			}
		}},
		{"cleared-body", func(b *core.Block) { b.Transactions = nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := proto.CloneOf(odd)
			c.edit(b)
			if !proto.Equal(b.BlockHeader, odd.BlockHeader) {
				t.Fatal("body mutation changed the original header")
			}
			variant := smallRoot108(t, b.Transactions)
			if bytes.Equal(variant, odd.BlockHeader.RawData.TxTrieRoot) {
				t.Fatal("variant must change the independently recomputed root")
			}
			t.Logf("same header=%s recorded-root=%x variant-root=%x",
				independentID99(t, b.BlockHeader.RawData), b.BlockHeader.RawData.TxTrieRoot, variant)
			rejectBlock108(t, window, nativeHeader107(t, b), errWindowBlockRootMismatch)
			compareSyntheticBlock108(t, window, odd, "after")
		})
	}
	t.Run("nonempty-for-zero-root", func(t *testing.T) {
		rejectBlock108(t, window, nativeHeader107(t, nativeBlock108(empty.BlockHeader.RawData, odd.Transactions[:1]...)),
			errWindowBlockRootMismatch)
		compareSyntheticBlock108(t, window, empty, "before")
	})
}

func TestCompareWindowBlockHeaderSelection108(t *testing.T) {
	window, empty, _, h := syntheticBlockWindow108(t)
	for _, c := range []struct {
		name string
		raw  *core.BlockHeaderRaw
		edit func(*core.BlockHeaderRaw)
		want error
	}{
		{"head-time", h[0], func(raw *core.BlockHeaderRaw) { raw.Timestamp++ }, errWindowHeaderConflict},
		{"wrong-parent-tail", h[0], func(raw *core.BlockHeaderRaw) { raw.ParentHash[31] ^= 1 }, errWindowHeaderConflict},
		{"head-root", h[0], func(raw *core.BlockHeaderRaw) { raw.TxTrieRoot[31] ^= 1 }, errWindowHeaderConflict},
		{"single-source", h[5], nil, errNoWindowCommonPoint},
		{"supplement", h[1], nil, errNoWindowCommonPoint},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw := proto.CloneOf(c.raw)
			if c.edit != nil {
				c.edit(raw)
				if independentID99(t, raw) == independentID99(t, c.raw) {
					t.Fatal("header mutation failed")
				}
			}
			t.Logf("candidate height=%d id=%s", raw.Number, independentID99(t, raw))
			rejectBlock108(t, window, nativeHeader107(t, nativeBlock108(raw)), c.want)
			compareSyntheticBlock108(t, window, empty, "before")
		})
	}
}

func TestCompareWindowBlockWire108(t *testing.T) {
	window, empty, odd, _ := syntheticBlockWindow108(t)
	wire := nativeHeader107(t, odd)
	concat := func(a ...[]byte) []byte { return bytes.Join(a, nil) }
	wrapper := nativeHeader107(t, odd.GetBlockHeader())
	rawHeader := nativeHeader107(t, odd.GetBlockHeader().GetRawData())
	badUnknown := proto.CloneOf(odd)
	badUnknown.Transactions[0].RawData.ProtoReflect().SetUnknown(
		protowire.AppendVarint(protowire.AppendTag(nil, 32, protowire.VarintType), 1))
	multiMap := proto.CloneOf(odd)
	multiMap.Transactions[0].Ret[0].CancelUnfreezeV2Amount["other"] = 9
	for _, c := range []struct {
		name string
		body []byte
	}{
		{"empty-file", nil},
		{"header-only", wrapper},
		{"raw-header-only", rawHeader},
		{"json-not-protobuf", []byte(`{"block_header":{},"transactions":[]}`)},
		{"type-prefix", concat([]byte{0x02}, wire)},
		{"truncated", wire[:len(wire)-1]},
		{"concatenated-blocks", concat(wire, wire)},
		{"nonminimal-tag", concat([]byte{wire[0] | 0x80, 0}, wire[1:])},
		{"unknown-nested-field", nativeHeader107(t, badUnknown)},
		{"ambiguous-multi-entry-map", nativeHeader107(t, multiMap)},
		{"missing-transaction-raw-data", nativeHeader107(t, nativeBlock108(empty.BlockHeader.RawData, &core.Transaction{}))},
		{"missing-raw-header", nativeHeader107(t, &core.Block{BlockHeader: &core.BlockHeader{}})},
	} {
		t.Run(c.name, func(t *testing.T) {
			rejectBlock108(t, window, c.body, errInvalidCandidateBlock)
			compareSyntheticBlock108(t, window, odd, "after")
		})
	}
}

func TestCompareWindowBlockLimitsAndIO108(t *testing.T) {
	window, empty, _, _ := syntheticBlockWindow108(t)
	emptyWire := nativeHeader107(t, empty)
	t.Run("byte-limit", func(t *testing.T) {
		const cap = 2_001_000
		exact := make([]byte, cap)
		rejectBlock108(t, window, exact, errInvalidCandidateBlock)
		r := bytes.NewReader(make([]byte, cap+8))
		out, err := CompareWindowBlock(bytes.NewReader(window), r)
		if out != nil || err == nil || err.Error() != "candidate block: input exceeds size limit" || r.Len() != 7 {
			t.Fatalf("cap-plus-one read not enforced: residual=%d err=%v", r.Len(), err)
		}
		compareSyntheticBlock108(t, window, empty, "before")
	})
	t.Run("nested-repeated-entry-budget", func(t *testing.T) {
		// One RawData and many empty result entries; the wire fits well
		// below the byte cap but would allocate many messages if decoded.
		tx := append([]byte{0x0a, 0}, bytes.Repeat([]byte{0x2a, 0}, 65_536)...)
		wire := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), tx)
		wire = append(wire, emptyWire...)
		rejectBlock108(t, window, wire, errCandidateBlockComplexity)
		compareSyntheticBlock108(t, window, empty, "before")
	})
	t.Run("depth-budget", func(t *testing.T) {
		desc := empty.ProtoReflect().Descriptor()
		budget := 100
		if err := checkCandidateBlockWire(emptyWire, desc, 1, &budget); !errors.Is(err, errCandidateBlockComplexity) {
			t.Fatalf("nested header bypassed the depth budget: %v", err)
		}
		compareSyntheticBlock108(t, window, empty, "before")
	})
	t.Run("window-before-body", func(t *testing.T) {
		window := editWindow105(t, window, func(doc map[string]any) {
			windowMap105(doc, "verification")["historical_links_verified"] = false
		})
		never := readerFunc107(func([]byte) (int, error) {
			t.Fatal("candidate was read before window replay succeeded")
			return 0, nil
		})
		out, err := CompareWindowBlock(bytes.NewReader(window), never)
		if out != nil || err == nil || !strings.Contains(err.Error(), "verification does not match") {
			t.Fatalf("bad window returned result or wrong diagnostic: %v", err)
		}
	})
	t.Run("read-error", func(t *testing.T) {
		fail := readerFunc107(func([]byte) (int, error) {
			return 0, errors.New("private-block-io")
		})
		out, err := CompareWindowBlock(bytes.NewReader(window), fail)
		if out != nil || err == nil || err.Error() != "candidate block: input read failed" {
			t.Fatalf("unsafe result from failing input: %v", err)
		}
		compareSyntheticBlock108(t, window, empty, "before")
	})
}
