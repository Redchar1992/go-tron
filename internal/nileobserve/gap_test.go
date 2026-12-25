package nileobserve

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
	archive65    = flag.String("g65-archive", "", "optional pinned six-read archive")
	supplement65 = flag.String("g65-supplement", "", "optional pinned two-read supplement")
)

func readPinned65(t *testing.T, path, digest string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxRecording+1))
	if err != nil || len(b) > maxRecording || fmt.Sprintf("%x", sha256.Sum256(b)) != digest {
		t.Fatal("wrong pinned input")
	}
	return b
}

func TestPinnedHistoricalGap65(t *testing.T) {
	if *archive65 == "" || *supplement65 == "" {
		t.Skip("optional pinned inputs not supplied")
	}
	original := readPinned65(t, *archive65, "5c32e71817b0de3c80ad0a601f6ae032707783abfc846033dd15fb776dcd66c3")
	later := readPinned65(t, *supplement65, "bb1df8edb02f19fbd19cacd5515e2733320b6c6cc26bb6cd93ff846ef4d2d64b")
	oldReplay, err := Replay(bytes.NewReader(original))
	if err != nil {
		t.Fatal(err)
	}
	_, oldRows := parseRecording58(t, original)
	m := jsonObject65(t, later)
	var laterRows []map[string]json.RawMessage
	if err := json.Unmarshal(m["reads"], &laterRows); err != nil || len(laterRows) != 2 {
		t.Fatal("bad supplement rows", err)
	}
	lo, block1, t1 := checkRawHeader64(t, oldRows[1]["response"], oldRows[1]["response"])
	hi, block3, t3 := checkRawHeader64(t, oldRows[3]["response"], oldRows[3]["response"])
	id1, block2, t2 := checkRawHeader64(t, laterRows[0]["response"], laterRows[0]["response"])
	id2, _, _ := checkRawHeader64(t, laterRows[1]["response"], laterRows[0]["response"])
	if block1 != 73819931 || block2 != 73819932 || block3 != 73819933 || id1 != id2 ||
		t2-t1 != 3000 || t3-t2 != 3000 ||
		parent65(t, laterRows[0]["response"]) != lo || parent65(t, oldRows[3]["response"]) != id1 {
		t.Fatal("historical raw parents, heights or timestamps differ")
	}
	got, err := ReplayGap(bytes.NewReader(original), bytes.NewReader(later))
	if err != nil || got == nil || got.Schema != "gotron.nile.historical_gap.v1" || got.Mode != "replay-gap" ||
		got.Ready || !got.HistoricalLinksVerified || got.MissingHeight != block2 ||
		got.LaterHeader != (Header{Height: block2, ID: id1, TimestampMS: t2, Parent: lo}) ||
		got.OriginalBatch.Reference != oldReplay.Reference || !got.LaterBatch.StartedAt.After(got.OriginalBatch.FinishedAt) ||
		!got.LaterBatch.Reads[0].ReceivedAt.Before(got.LaterBatch.Reads[1].ReceivedAt) ||
		got.LaterBatch.Reads[0].Origin != grid || got.LaterBatch.Reads[1].Origin != ex {
		t.Fatalf("gap=%+v err=%v", got, err)
	}
	t.Logf("independent IDs and ms: #%d %s %d -> #%d %s %d -> #%d %s %d", block1, lo, t1, block2, id1, t2, block3, hi, t3)
}

func jsonObject65(t *testing.T, b []byte) map[string]json.RawMessage {
	t.Helper()
	m, err := object(b)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func parent65(t *testing.T, b []byte) string {
	t.Helper()
	m := jsonObject65(t, b)
	h := jsonObject65(t, m["block_header"])
	raw := jsonObject65(t, h["raw_data"])
	parent, err := field[string](raw, "parentHash", false)
	if err != nil {
		t.Fatal(err)
	}
	return parent
}

func gapFixture65(t *testing.T, distance int64, middleOffset time.Duration, reverse bool) ([]byte, []byte) {
	t.Helper()
	gen := encodedHeader(t, genesisHeader())
	low := encodedHeader(t, testHeader(100, -30*time.Second, 11))
	id := func(b []byte) string {
		h, err := parseHeader(b)
		if err != nil {
			t.Fatal(err)
		}
		return h.ID
	}
	m := testHeader(101, middleOffset, 12)
	m.ParentHash = unhex(id(low))
	middle := encodedHeader(t, m)
	high := low
	if distance > 0 {
		h := testHeader(100+distance, -10*time.Second, 13)
		if distance == 1 {
			h.ParentHash = unhex(id(low))
		} else if distance == 2 {
			h.ParentHash = unhex(id(middle))
		}
		high = encodedHeader(t, h)
	}
	first, second := low, high
	if reverse {
		first, second = second, first
	}
	rows := func(sources, paths []string, bodies [][]byte, start time.Time) []map[string]any {
		t.Helper()
		out := make([]map[string]any, len(sources))
		for i := range out {
			out[i] = map[string]any{"origin": sources[i], "request": paths[i],
				"received_at": start.Add(time.Duration(i+1) * time.Nanosecond), "response": json.RawMessage(bodies[i])}
		}
		return out
	}
	origDone := observed.Add(999 * time.Nanosecond)
	old := map[string]any{
		"format": recordingFormat, "scope": scope, "started_at": observed, "finished_at": origDone,
		"reads": rows([]string{grid, grid, ex, ex, grid, ex},
			[]string{genesisPath, solidPath, genesisPath, solidPath, atPath + "100", atPath + "100"},
			[][]byte{gen, first, gen, second, low, low}, observed),
		"comparison": map[string]any{"height": 9999, "claim": "not authoritative"},
	}
	laterAt := origDone.Add(time.Nanosecond)
	later := map[string]any{
		"format": "nile-height.v1", "scope": scope, "started_at": laterAt, "finished_at": laterAt.Add(3 * time.Nanosecond),
		"reads": rows([]string{grid, ex}, []string{atPath + "101", atPath + "101"}, [][]byte{middle, middle}, laterAt),
	}
	return marshal58(t, old), marshal58(t, later)
}

type countReader65 struct{ reads int }

func (r *countReader65) Read([]byte) (int, error) {
	r.reads++
	return 0, errors.New("unexpected supplement read")
}

func TestHistoricalGapRejectsInapplicableAndBadOriginal65(t *testing.T) {
	for _, d := range []int64{0, 1, 3, math.MaxInt64 - 100} {
		t.Run(strconv.FormatInt(d, 10), func(t *testing.T) {
			old, _ := gapFixture65(t, d, -27*time.Second, false)
			if _, err := Replay(bytes.NewReader(old)); err != nil {
				t.Fatal("negative requires a valid replay", err)
			}
			r := &countReader65{}
			got, err := ReplayGap(bytes.NewReader(old), r)
			if got != nil || err == nil || !strings.HasPrefix(err.Error(), "not applicable:") || r.reads != 0 {
				t.Fatalf("result=%v error=%v reads=%d", got, err, r.reads)
			}
		})
	}
	r := &countReader65{}
	got, err := ReplayGap(strings.NewReader(`{"format":"gotron.nile.observation.v1"}`), r)
	if got != nil || err == nil || !strings.HasPrefix(err.Error(), "original recording:") || r.reads != 0 {
		t.Fatalf("result=%v error=%v reads=%d", got, err, r.reads)
	}
}

func TestHistoricalGapSupplement65(t *testing.T) {
	matrix := []struct{ name, want string }{
		{"single-source", "expected two supplement reads"},
		{"duplicate-source", "invalid or duplicate source/request"},
		{"unknown-source", "invalid or duplicate source/request"},
		{"wrong-path-height", "invalid or duplicate source/request"},
		{"wrong-header-height", "wrong header height"},
		{"wrong-format", "unsupported supplement format or scope"},
		{"wrong-scope", "unsupported supplement format or scope"},
		{"cross-batch-equal", "must start after the original recording"},
		{"cross-batch-one-nanosecond-early", "must start after the original recording"},
		{"backward-start-finish", "invalid supplement finished_at"},
		{"receipt-out-of-order", "invalid captured read time/order"},
		{"receipt-after-finish", "invalid captured read time/order"},
		{"future-at-receipt", "header is in the future"},
		{"changed-raw-old-id", "declared blockID does not match raw header"},
		{"one-recomputed-header", "sources disagree on the full header"},
		{"recomputed-lower-link-broken", "parent does not match the original lower header"},
		{"recomputed-upper-link-broken", "upper parent does not match the supplement header"},
		{"not-strictly-increasing", "timestamps are not strictly increasing"},
		{"oversize", "input exceeds size limit"},
		{"trailing-json", "trailing JSON data"},
		{"other-original-order", ""},
		{"other-receipt-order", ""},
		{"restore", ""},
	}
	for _, tc := range matrix {
		t.Run(tc.name, func(t *testing.T) {
			offset := -27 * time.Second
			if tc.name == "not-strictly-increasing" {
				offset = -30 * time.Second // middle == lower; both links still correct
			}
			old, later := gapFixture65(t, 2, offset, tc.name == "other-original-order")
			m := jsonObject65(t, later)
			var rows []map[string]json.RawMessage
			if err := json.Unmarshal(m["reads"], &rows); err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "single-source":
				rows = rows[:1]
			case "duplicate-source":
				rows[1]["origin"] = rows[0]["origin"]
			case "unknown-source":
				rows[1]["origin"] = marshal58(t, "https://different.invalid")
			case "other-receipt-order":
				rows[1]["origin"], rows[0]["origin"] = rows[0]["origin"], rows[1]["origin"]
			case "wrong-path-height":
				rows[1]["request"] = marshal58(t, atPath+"102")
			case "wrong-header-height":
				rows[1]["response"] = encodedHeader(t, testHeader(102, -27*time.Second, 8))
			case "wrong-format":
				m["format"] = marshal58(t, "gotron.nile.observation.v1")
			case "wrong-scope":
				m["scope"] = marshal58(t, "ready")
			case "cross-batch-equal", "cross-batch-one-nanosecond-early":
				orig := jsonObject65(t, old)
				m["started_at"] = orig["finished_at"]
				if tc.name == "cross-batch-one-nanosecond-early" {
					m["started_at"] = marshal58(t, observed.Add(998*time.Nanosecond))
				}
			case "backward-start-finish":
				m["finished_at"] = marshal58(t, observed)
			case "receipt-out-of-order":
				rows[0]["received_at"], rows[1]["received_at"] = rows[1]["received_at"], rows[0]["received_at"]
			case "receipt-after-finish":
				rows[1]["received_at"] = marshal58(t, observed.Add(time.Second))
			case "future-at-receipt", "one-recomputed-header", "recomputed-lower-link-broken", "recomputed-upper-link-broken":
				h := testHeader(101, -27*time.Second, 55)
				if tc.name != "recomputed-lower-link-broken" {
					h.ParentHash = unhex(parent65(t, rows[0]["response"]))
				}
				if tc.name == "future-at-receipt" {
					h.Timestamp = observed.UnixMilli() + 1
				}
				rows[0]["response"] = encodedHeader(t, h)
				if tc.name != "one-recomputed-header" {
					rows[1]["response"] = rows[0]["response"]
				}
			case "changed-raw-old-id":
				b := jsonObject65(t, rows[0]["response"])
				w := jsonObject65(t, b["block_header"])
				raw := jsonObject65(t, w["raw_data"])
				raw["timestamp"] = marshal58(t, observed.Add(-26*time.Second).UnixMilli())
				w["raw_data"] = marshal58(t, raw)
				b["block_header"] = marshal58(t, w)
				rows[0]["response"] = marshal58(t, b)
			}
			m["reads"] = marshal58(t, rows)
			later = marshal58(t, m)
			if tc.name == "oversize" {
				later = bytes.Repeat([]byte(" "), maxRecording+1)
			} else if tc.name == "trailing-json" {
				later = append(later, []byte("{}")...)
			}
			got, err := ReplayGap(bytes.NewReader(old), bytes.NewReader(later))
			if tc.want != "" {
				if got != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("want %q and nil; got=%+v err=%v", tc.want, got, err)
				}
				t.Logf("rejected: %v", err)
				return
			}
			if err != nil || got == nil || got.Ready || !got.HistoricalLinksVerified || got.MissingHeight != 101 ||
				got.LaterBatch.StartedAt.Sub(got.OriginalBatch.FinishedAt) != time.Nanosecond {
				t.Fatalf("restored got=%+v err=%v", got, err)
			}
		})
	}
}
