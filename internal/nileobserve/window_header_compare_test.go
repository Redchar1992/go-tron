package nileobserve

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

func nativeHeader107(t *testing.T, raw proto.Message) []byte {
	t.Helper()
	b, err := (proto.MarshalOptions{Deterministic: true}).Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func checkWindowHeaderMatch107(t *testing.T, window []byte, raw *core.BlockHeaderRaw, point string) {
	t.Helper()
	got, err := CompareWindowHeader(bytes.NewReader(window), bytes.NewReader(nativeHeader107(t, raw)))
	want := Header{Height: raw.Number, ID: independentID99(t, raw), Parent: hex.EncodeToString(raw.ParentHash), TimestampMS: raw.Timestamp}
	var result windowHeaderComparison
	fields, objErr := object(got)
	if err != nil || objErr != nil || len(fields) != 8 || json.Unmarshal(got, &result) != nil ||
		result.Schema != "gotron.nile.window_header_comparison.v1" || result.Mode != "compare-window-header" ||
		result.Network != "nile" || result.Scope != "external_headers_only" || !bytes.Equal(fields["ready"], []byte("false")) ||
		!result.HistoricalMatch || result.CommonPoint != point || result.Header != want || got[len(got)-1] != '\n' {
		t.Fatalf("comparison missing or changed: %s err=%v", got, err)
	}
	t.Logf("point=%s, height=%d id=%s parent=%s ms=%d; historical match only", point, want.Height, want.ID, want.Parent, want.TimestampMS)
}

func TestCompareWindowHeaderPoints107(t *testing.T) {
	window, _, h := windowFixture105(t, 4)
	for _, c := range []struct {
		point string
		raw   *core.BlockHeaderRaw
	}{
		{"before", h[0]}, {"after", h[4]},
	} {
		t.Run(c.point, func(t *testing.T) { checkWindowHeaderMatch107(t, window, c.raw, c.point) })
	}
	for _, c := range []struct {
		name string
		raw  *core.BlockHeaderRaw
	}{
		{"single-source-high", h[5]},
		{"supplement-only", h[1]},
		{"genesis-not-a-common-point", genesisHeader()},
		{"outside-window", testHeader(999, 0, 1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := CompareWindowHeader(bytes.NewReader(window), bytes.NewReader(nativeHeader107(t, c.raw)))
			if got != nil || !errors.Is(err, errNoWindowCommonPoint) {
				t.Fatalf("height %d returned %d bytes and %v", c.raw.Number, len(got), err)
			}
			t.Logf("height=%d %v, no result", c.raw.Number, err)
			checkWindowHeaderMatch107(t, window, h[4], "after")
		})
	}
}

func TestCompareWindowHeaderConflicts107(t *testing.T) {
	window, _, h := windowFixture105(t, 4)
	for _, c := range []struct {
		field string
		edit  func(*core.BlockHeaderRaw)
	}{
		{"timestamp-ms", func(raw *core.BlockHeaderRaw) { raw.Timestamp++ }},
		{"tx-root", func(raw *core.BlockHeaderRaw) { raw.TxTrieRoot[31] ^= 1 }},
		{"parent-tail", func(raw *core.BlockHeaderRaw) { raw.ParentHash[31] ^= 1 }},
		{"witness-id", func(raw *core.BlockHeaderRaw) { raw.WitnessId++ }},
		{"witness-address", func(raw *core.BlockHeaderRaw) { raw.WitnessAddress[20] ^= 1 }},
		{"version", func(raw *core.BlockHeaderRaw) { raw.Version++ }},
		{"account-state-root", func(raw *core.BlockHeaderRaw) { raw.AccountStateRoot = bytes.Repeat([]byte{1}, 32) }},
		{"number-selects-other-common-point", func(raw *core.BlockHeaderRaw) { raw.Number = h[4].Number }},
	} {
		t.Run(c.field, func(t *testing.T) {
			raw := proto.CloneOf(h[0])
			c.edit(raw)
			mismatch := independentID99(t, raw)
			if mismatch == independentID99(t, h[0]) || mismatch == independentID99(t, h[4]) {
				t.Fatal("synthetic variant failed to change the full ID")
			}
			got, err := CompareWindowHeader(bytes.NewReader(window), bytes.NewReader(nativeHeader107(t, raw)))
			if got != nil || !errors.Is(err, errWindowHeaderConflict) {
				t.Fatalf("height %d with ID %s returned %d bytes and %v", raw.Number, mismatch, len(got), err)
			}
			t.Logf("self-consistent candidate height=%d full-id=%s rejected: %v", raw.Number, mismatch, err)
			checkWindowHeaderMatch107(t, window, h[0], "before")
		})
	}
}

func TestCompareWindowHeaderCanonicalWire107(t *testing.T) {
	window, _, h := windowFixture105(t, 2)
	raw := h[0]
	good := nativeHeader107(t, raw)
	firstField, firstType, n := protowire.ConsumeField(good)
	if firstField != 1 || firstType != protowire.VarintType || n < 2 {
		t.Fatal("synthetic header must start with a timestamp")
	}
	concat := func(p ...[]byte) []byte { return bytes.Join(p, nil) }
	unknown := protowire.AppendVarint(protowire.AppendTag(nil, 53, protowire.VarintType), 1)
	// Insert the explicit default in its normal order (no ordering change).
	i := 0
	for i < len(good) {
		num, _, size := protowire.ConsumeField(good[i:])
		if size <= 0 || num == 8 {
			t.Fatal("invalid source wire or witness ID already present")
		}
		if num > 8 {
			break
		}
		i += size
	}
	explicitZero := protowire.AppendVarint(protowire.AppendTag(nil, 8, protowire.VarintType), 0)
	// Extra varint byte encodes the exact same timestamp.
	wideTimestamp := concat(good[:n-1], []byte{good[n-1] | 0x80, 0}, good[n:])
	for _, c := range []struct {
		name string
		bad  []byte
	}{
		{"empty", nil},
		{"truncated-wire", []byte{0x08, 0x80}},
		{"unknown-tag", concat(good, unknown)},
		{"duplicate-singular", concat(good[:n], good)},
		{"wire-fields-reordered", concat(good[n:], good[:n])},
		{"wide-varint", wideTimestamp},
		{"explicit-default", concat(good[:i], explicitZero, good[i:])},
		{"enclosing-header", nativeHeader107(t, &core.BlockHeader{RawData: raw})},
		{"enclosing-block", nativeHeader107(t, &core.Block{BlockHeader: &core.BlockHeader{RawData: raw}})},
		{"rpc-json", encodedHeader(t, raw)},
		{"bare-id", unhex(independentID99(t, raw))},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := CompareWindowHeader(bytes.NewReader(window), bytes.NewReader(c.bad))
			if got != nil || !errors.Is(err, errInvalidCandidateHeader) {
				t.Fatalf("noncanonical or wrong format gave %d bytes and %v", len(got), err)
			}
			t.Logf("candidate bytes=%d rejected: %v", len(c.bad), err)
			checkWindowHeaderMatch107(t, window, raw, "before")
		})
	}
	t.Run("size-cap", func(t *testing.T) {
		r := bytes.NewReader(make([]byte, (4<<10)+12))
		out, err := CompareWindowHeader(bytes.NewReader(window), r)
		if out != nil || err == nil || err.Error() != "candidate header: input exceeds size limit" || r.Len() != 11 {
			t.Fatalf("not limited to the cap plus one byte: %d residual bytes, %v", r.Len(), err)
		}
		checkWindowHeaderMatch107(t, window, raw, "before")
	})
}

type readerFunc107 func([]byte) (int, error)

func (r readerFunc107) Read(b []byte) (int, error) { return r(b) }

func TestCompareWindowHeaderWindowFirst107(t *testing.T) {
	original, _, h := windowFixture105(t, 2)
	badGenesis := genesisHeader()
	badGenesis.ParentHash[31] ^= 1
	for _, c := range []struct {
		name string
		want string
		edit func(map[string]any)
	}{
		{"network", "invalid window network", func(m map[string]any) { m["network"] = "mainnet" }},
		{"wrong-genesis", "not Nile block zero", func(m map[string]any) {
			windowMap105(m, "earlier_recording", "reads", 0)["response"] = json.RawMessage(encodedHeader(t, badGenesis))
		}},
		{"wrong-height-request", "captured source or request does not match", func(m map[string]any) {
			windowMap105(m, "earlier_recording", "reads", 4)["request"] = atPath + "101"
		}},
		{"wrong-recheck-source", "captured source or request does not match", func(m map[string]any) {
			windowMap105(m, "later_recording", "reads", 5)["origin"] = grid
		}},
		{"window-claim-only", "verification does not match", func(m map[string]any) {
			windowMap105(m, "verification")["historical_links_verified"] = false
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			bad := editWindow105(t, original, c.edit)
			never := readerFunc107(func([]byte) (int, error) {
				t.Fatal("unverified window attempted to read the candidate")
				return 0, nil
			})
			got, err := CompareWindowHeader(bytes.NewReader(bad), never)
			if got != nil || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("invalid window produced %d bytes and %v", len(got), err)
			}
			t.Logf("invalid window rejected before candidate read: %v", err)
			checkWindowHeaderMatch107(t, original, h[0], "before")
		})
	}
	t.Run("io-error-redacted", func(t *testing.T) {
		fail := readerFunc107(func([]byte) (int, error) {
			return 0, errors.New("private candidate reader failure")
		})
		got, err := CompareWindowHeader(bytes.NewReader(original), fail)
		if got != nil || err == nil || err.Error() != "candidate header: input read failed" {
			t.Fatalf("reader failure was not redacted: %v", err)
		}
		got, err = CompareWindowHeader(fail, bytes.NewReader(nativeHeader107(t, h[0])))
		if got != nil || err == nil || err.Error() != "window recording: input read failed" {
			t.Fatalf("window read failure was not redacted: %v", err)
		}
		checkWindowHeaderMatch107(t, original, h[0], "before")
	})
}

func TestCompareWindowHeaderPinnedSupplement107(t *testing.T) {
	if *r01Inputs106 == "" {
		t.Skip("R01 archival acceptance requires explicit -g106-r01-inputs")
	}
	paths := strings.Split(*r01Inputs106, "|")
	if len(paths) != 2 {
		t.Fatal("expected R01 window and bridge paths")
	}
	window := readPinned65(t, paths[0], "485d80905f73ee57dcafc9770d2ef8b723b478308947d5ccebd1f527ce927427")
	bridge := readPinned65(t, paths[1], "f8bb9c183e157df2df24f8fd30b77690514cfe1d410e4d901a4bfa9b88c46e5e")
	check, err := ReplayWindow(bytes.NewReader(window))
	if err != nil || !bytes.Equal(check, bridge) {
		t.Fatalf("pinned R01 window not verified: %v", err)
	}
	doc := windowValue106(t, window)
	if len(doc.Supplements) != 1 {
		t.Fatal("expected one R01 supplement")
	}
	rawAt := func(capture []byte, i int, number int64) *core.BlockHeaderRaw {
		t.Helper()
		m, err := object(capture)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := field[[]json.RawMessage](m, "reads", false)
		if err != nil || len(rows) < i+2 {
			t.Fatalf("missing archived height rechecks: %v", err)
		}
		var raw [2]core.BlockHeaderRaw
		for j := range raw {
			row, err := object(rows[i+j])
			if err != nil {
				t.Fatal(err)
			}
			got, err := parseHeaderInto(row["response"], nil, &raw[j])
			if err != nil || got.Height != number || got.ID != independentID99(t, &raw[j]) {
				t.Fatalf("invalid archived header: %+v, %v", got, err)
			}
		}
		if !proto.Equal(&raw[0], &raw[1]) {
			t.Fatal("archived raw fields disagree")
		}
		return &raw[0]
	}
	mid := rawAt(doc.Supplements[0], 0, 73858767)
	got, err := CompareWindowHeader(bytes.NewReader(window), bytes.NewReader(nativeHeader107(t, mid)))
	if got != nil || !errors.Is(err, errNoWindowCommonPoint) {
		t.Fatalf("pinned supplement incorrectly became a common point: bytes=%d err=%v", len(got), err)
	}
	t.Logf("R01 supplement height=%d id=%s rejected as not a common point", mid.Number, independentID99(t, mid))
	checkWindowHeaderMatch107(t, window, rawAt(doc.LaterRecording, 4, 73858768), "after")
}
