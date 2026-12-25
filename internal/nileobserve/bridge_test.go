package nileobserve

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

func independentID99(t *testing.T, raw *core.BlockHeaderRaw) string {
	t.Helper()
	b, err := (proto.MarshalOptions{Deterministic: true}).Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	binary.BigEndian.PutUint64(sum[:8], uint64(raw.Number))
	return hex.EncodeToString(sum[:])
}

func heightRecord99(t *testing.T, a, b *core.BlockHeaderRaw, start time.Time) []byte {
	t.Helper()
	path := fmt.Sprintf("%s%d", atPath, a.Number)
	return marshal58(t, map[string]any{
		"format": "nile-height.v1", "scope": scope,
		"started_at": start, "finished_at": start.Add(3 * time.Nanosecond),
		"reads": []map[string]any{
			{"origin": grid, "request": path, "received_at": start.Add(time.Nanosecond), "response": json.RawMessage(encodedHeader(t, a))},
			{"origin": ex, "request": path, "received_at": start.Add(2 * time.Nanosecond), "response": json.RawMessage(encodedHeader(t, b))},
		},
	})
}

func bridgeFixture99(t *testing.T) ([]byte, []byte, [6]*core.BlockHeaderRaw, [][]byte) {
	t.Helper()
	h := headerChain74(t)
	a := sixReads74(t, h[0], h[2], observed)
	b := sixReads74(t, h[4], h[5], observed.Add(time.Second))
	supp := make([][]byte, 3)
	for i := range supp {
		supp[i] = heightRecord99(t, h[i+1], h[i+1], observed.Add(time.Duration(i+2)*time.Second))
	}
	return a, b, h, supp
}

func runBridge99(a, b []byte, middle [][]byte) ([]byte, error) {
	readers := make([]io.Reader, len(middle))
	for i := range middle {
		readers[i] = bytes.NewReader(middle[i])
	}
	return ReplayBridge(bytes.NewReader(a), bytes.NewReader(b), readers)
}

func assertBridge99(t *testing.T, data []byte, h []*core.BlockHeaderRaw) historicalBridge {
	t.Helper()
	var got historicalBridge
	if len(data) == 0 || data[len(data)-1] != '\n' || json.Unmarshal(data, &got) != nil ||
		got.Schema != "gotron.nile.historical_bridge.v1" || got.Mode != "replay-bridge" ||
		got.Scope != scope || got.Network != "nile" || got.Ready || !got.HistoricalLinksVerified ||
		len(got.Headers) != len(h) || got.Links != int64(len(h)-1) || len(got.Supplements) != len(h)-2 {
		t.Fatalf("unexpected bridge output: %s", data)
	}
	for i, header := range got.Headers {
		if header.Height != h[i].Number || header.ID != independentID99(t, h[i]) ||
			header.TimestampMS != h[i].Timestamp || header.Parent != hex.EncodeToString(h[i].ParentHash) {
			t.Fatalf("header %d differs from independent hash: %+v", i, header)
		}
		if i > 0 && (header.Parent != got.Headers[i-1].ID || header.TimestampMS <= got.Headers[i-1].TimestampMS) {
			t.Fatalf("link %d not strict", i)
		}
	}
	after := got.LaterBatch.FinishedAt
	for i, supplement := range got.Supplements {
		if supplement.Header != got.Headers[i+1] || !supplement.StartedAt.After(after) ||
			supplement.Reads[0].Origin != grid || supplement.Reads[1].Origin != ex ||
			supplement.Reads[0].Request != fmt.Sprintf("%s%d", atPath, h[i+1].Number) ||
			supplement.Reads[1].Request != supplement.Reads[0].Request ||
			supplement.Reads[0].ReceivedAt.Before(supplement.StartedAt) ||
			supplement.Reads[1].ReceivedAt.Before(supplement.Reads[0].ReceivedAt) ||
			supplement.FinishedAt.Before(supplement.Reads[1].ReceivedAt) {
			t.Fatalf("bad supplemental capture %d: %+v", i, supplement)
		}
		after = supplement.FinishedAt
	}
	return got
}

func TestHistoricalBridgeOriginal99(t *testing.T) {
	a, b, h, supp := bridgeFixture99(t)
	originalA, originalB := bytes.Clone(a), bytes.Clone(b)
	out, err := runBridge99(a, b, supp)
	if err != nil {
		t.Fatal(err)
	}
	result := assertBridge99(t, out, h[:5])
	if result.Sources[1].Before.Height != h[2].Number ||
		result.Sources[1].Before.ID != independentID99(t, h[2]) ||
		result.Headers[2].ID != result.Sources[1].Before.ID {
		t.Fatal("previously seen single-source high point was not cross-checked")
	}
	if !bytes.Equal(a, originalA) || !bytes.Equal(b, originalB) {
		t.Fatal("bridge mutated the original batches")
	}
	next, err := ReplayNext(bytes.NewReader(a), bytes.NewReader(b))
	if err != nil || next.Ready || next.Mode != "replay-next" || next.Common.Delta != 4 {
		t.Fatalf("old next mode changed: %+v %v", next, err)
	}
	// Keep the original single-batch gap contract, independently of bridge.
	old, later := gapFixture65(t, 2, -27*time.Second, false)
	gap, err := ReplayGap(bytes.NewReader(old), bytes.NewReader(later))
	if err != nil || gap.Ready || !gap.HistoricalLinksVerified || gap.Mode != "replay-gap" {
		t.Fatalf("old gap mode changed: %+v %v", gap, err)
	}
	t.Logf("synthetic common %d -> %d, linked=%d, supplemental heights=%d", h[0].Number, h[4].Number, result.Links, len(result.Supplements))
}

func TestHistoricalBridgeRejectsAndRecovers99(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"missing", "count does not match"},
		{"reordered", "invalid or duplicate source/request"},
		{"duplicate-height", "must start after"},
		{"duplicate-height-later-window", "invalid or duplicate source/request"},
		{"correct-request-previous-height", "wrong header height"},
		{"previously-seen-same-height-conflict", "same-height header conflict"},
		{"two-sources-disagree", "sources disagree on the full header"},
		{"equal-block-time", "timestamps are not strictly increasing"},
		{"self-consistent-broken-parent", "direct parent does not match"},
		{"supplement-before-both-batches", "must start after"},
		{"supplement-window-overlap", "must start after"},
		{"stale-id", "declared blockID does not match"},
		{"oversized", "input exceeds size limit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, b, h, good := bridgeFixture99(t)
			bad := append([][]byte(nil), good...)
			switch c.name {
			case "missing":
				bad = bad[:2]
			case "reordered":
				bad[0], bad[1] = bad[1], bad[0]
			case "duplicate-height":
				bad[1] = bad[0]
				if !bytes.Equal(bad[0], bad[1]) {
					t.Fatal("repeated input must be the identical complete file")
				}
			case "duplicate-height-later-window", "correct-request-previous-height":
				start := observed.Add(3 * time.Second)
				if !start.After(observed.Add(2*time.Second+3*time.Nanosecond)) ||
					!start.Add(3*time.Nanosecond).Before(observed.Add(4*time.Second)) {
					t.Fatal("duplicate-height control must use a separate ordered window")
				}
				header, headerErr := parseHeader(encodedHeader(t, h[1]))
				if headerErr != nil || header.ID != independentID99(t, h[1]) || header.Height != h[1].Number {
					t.Fatalf("control must use a self-consistent previous header: %+v %v", header, headerErr)
				}
				bad[1] = heightRecord99(t, h[1], h[1], start)
				if c.name == "correct-request-previous-height" {
					previous := fmt.Sprintf("%s%d", atPath, h[1].Number)
					expected := fmt.Sprintf("%s%d", atPath, h[2].Number)
					if bytes.Count(bad[1], []byte(previous)) != 2 {
						t.Fatal("both source paths must initially request the prior height")
					}
					bad[1] = bytes.ReplaceAll(bad[1], []byte(previous), []byte(expected))
				}
			case "previously-seen-same-height-conflict":
				x := proto.CloneOf(h[2])
				x.TxTrieRoot[0] ^= 1
				bad[1] = heightRecord99(t, x, x, observed.Add(3*time.Second))
			case "two-sources-disagree":
				x := proto.CloneOf(h[1])
				x.TxTrieRoot[0] ^= 1
				bad[0] = heightRecord99(t, h[1], x, observed.Add(2*time.Second))
			case "equal-block-time":
				x := proto.CloneOf(h[1])
				x.Timestamp = h[2].Timestamp
				bad[0] = heightRecord99(t, x, x, observed.Add(2*time.Second))
			case "self-consistent-broken-parent":
				x := proto.CloneOf(h[1])
				x.ParentHash[31] ^= 1
				raw := encodedHeader(t, x)
				check, err := parseHeader(raw)
				if err != nil || check.ID != independentID99(t, x) {
					t.Fatalf("broken link must still be a valid self-consistent header: %+v %v", check, err)
				}
				bad[0] = heightRecord99(t, x, x, observed.Add(2*time.Second))
			case "supplement-before-both-batches":
				bad[0] = heightRecord99(t, h[1], h[1], observed.Add(500*time.Millisecond))
			case "supplement-window-overlap":
				bad[1] = heightRecord99(t, h[2], h[2], observed.Add(1500*time.Millisecond))
			case "stale-id":
				id := independentID99(t, h[1])
				changed := id[:len(id)-1] + map[bool]string{true: "0", false: "1"}[id[len(id)-1] != '0']
				bad[0] = []byte(strings.Replace(string(good[0]), id, changed, 1))
			case "oversized":
				bad[0] = bytes.Repeat([]byte(" "), int(maxRecording)+1)
			}
			out, err := runBridge99(a, b, bad)
			t.Logf("synthetic %s: output=%d err=%v", c.name, len(out), err)
			if out != nil || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("wanted no output and %q, got %q %v", c.want, out, err)
			}
			var exact string
			switch c.name {
			case "duplicate-height":
				exact = "bridge supplement 2: supplement must start after the original recording finished"
			case "duplicate-height-later-window":
				exact = "bridge supplement 2: supplement read 1: invalid or duplicate source/request"
			case "correct-request-previous-height":
				exact = "bridge supplement 2: supplement read 1: wrong header height"
			}
			if exact != "" && err.Error() != exact {
				t.Fatalf("expected isolated diagnostic %q, got %q", exact, err)
			}
			out, err = runBridge99(a, b, good)
			if err != nil {
				t.Fatalf("same process did not recover: %v", err)
			}
			assertBridge99(t, out, h[:5])
			if exact != "" {
				t.Logf("synthetic %s: recovered original five headers and four links", c.name)
			}
		})
	}
}

func TestHistoricalBridgeBoundsBeforeRead99(t *testing.T) {
	h := make([]*core.BlockHeaderRaw, 18)
	for i := range h {
		h[i] = testHeader(100+int64(i), -60*time.Second+time.Duration(i)*3*time.Second, byte(i+1))
		if i != 0 {
			h[i].ParentHash = unhex(independentID99(t, h[i-1]))
		}
	}
	a := sixReads74(t, h[0], h[0], observed)
	later := sixReads74(t, h[16], h[16], observed.Add(time.Second))
	supp := make([][]byte, 15)
	for i := range supp {
		supp[i] = heightRecord99(t, h[i+1], h[i+1], observed.Add(2*time.Second+time.Duration(i)*time.Millisecond))
	}
	out, err := runBridge99(a, later, supp)
	if err != nil {
		t.Fatalf("exactly 16 links should be supported: %v", err)
	}
	assertBridge99(t, out, h[:17])
	far := sixReads74(t, h[17], h[17], observed.Add(time.Second))
	r := &countReader65{}
	readers := make([]io.Reader, 15)
	for i := range readers {
		readers[i] = r
	}
	out, err = ReplayBridge(bytes.NewReader(a), bytes.NewReader(far), readers)
	if out != nil || err == nil || !strings.Contains(err.Error(), "link limit") || r.reads != 0 {
		t.Fatalf("17-link interval read supplements: %q %v reads=%d", out, err, r.reads)
	}
	r = &countReader65{}
	out, err = ReplayBridge(bytes.NewReader(a), bytes.NewReader(later), []io.Reader{r})
	if out != nil || err == nil || !strings.Contains(err.Error(), "count does not match") || r.reads != 0 {
		t.Fatalf("wrong count read a supplement: %q %v reads=%d", out, err, r.reads)
	}
	readers = append(readers, r)
	out, err = ReplayBridge(bytes.NewReader(a), bytes.NewReader(later), readers)
	if out != nil || err == nil || !strings.Contains(err.Error(), "supplement limit") || r.reads != 0 {
		t.Fatalf("excess count not rejected before reading: %q %v reads=%d", out, err, r.reads)
	}
	adjacent := sixReads74(t, h[1], h[1], observed.Add(time.Second))
	out, err = runBridge99(a, adjacent, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertBridge99(t, out, h[:2])
	held := sixReads74(t, h[0], h[0], observed.Add(time.Second))
	out, err = runBridge99(a, held, nil)
	if out != nil || err == nil || !strings.Contains(err.Error(), "must advance") {
		t.Fatalf("held common point accepted: %q %v", out, err)
	}
}
