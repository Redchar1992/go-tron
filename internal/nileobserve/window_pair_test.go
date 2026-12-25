package nileobserve

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

func pairSolids122(a, b *core.BlockHeaderRaw) [2]*core.BlockHeaderRaw {
	return [2]*core.BlockHeaderRaw{a, b}
}

// Build a fixture from synthetic replies only; never instantiate transport.
func pairWindow122(t *testing.T, start time.Time, first, last [2]*core.BlockHeaderRaw, middle ...*core.BlockHeaderRaw) []byte {
	t.Helper()
	clean := func(pair [2]*core.BlockHeaderRaw, started time.Time) json.RawMessage {
		return marshal58(t, captureTime106(t, sixReads74(t, pair[0], pair[1], started)))
	}
	doc := windowRecording{
		Schema: "gotron.nile.recorded_window.v1", Mode: "record-window", Network: "nile", Scope: scope,
		EarlierRecording: clean(first, start), LaterRecording: clean(last, start.Add(time.Second)),
		Supplements: make([]json.RawMessage, 0, len(middle)),
	}
	for i, h := range middle {
		doc.Supplements = append(doc.Supplements, heightRecord99(t, h, h, start.Add(time.Duration(i+2)*time.Second)))
	}
	doc.Verification = recomputeWindowProof106(t, doc)
	return marshal58(t, doc)
}

type pairCountReader122 struct {
	r        io.Reader
	calls, n int
}

func (r *pairCountReader122) Read(p []byte) (int, error) {
	r.calls++
	n, err := r.r.Read(p)
	r.n += n
	return n, err
}

func checkWindowPair122(t *testing.T, a, b []byte) (windowPairReplay, []byte) {
	t.Helper()
	ra, rb := &pairCountReader122{r: bytes.NewReader(a)}, &pairCountReader122{r: bytes.NewReader(b)}
	data, err := ReplayWindowPair(ra, rb)
	if err != nil || len(data) == 0 || len(data) > maxRecording || data[len(data)-1] != '\n' ||
		ra.n != len(a) || rb.n != len(b) {
		t.Fatalf("pair rejected, unbounded, or not fully read: err=%v bytes=%d earlier=%d later=%d", err, len(data), ra.n, rb.n)
	}
	var out windowPairReplay
	fields, ferr := object(data)
	if ferr != nil || len(fields) != 10 || json.Unmarshal(data, &out) != nil ||
		out.Schema != "gotron.nile.window_pair.v1" || out.Mode != "replay-window-pair" ||
		out.Network != "nile" || out.Scope != "external_headers_only" || !bytes.Equal(fields["ready"], []byte("false")) {
		t.Fatalf("unexpected historical-only pair result: %s", data)
	}
	return out, data
}

func requirePairReject122(t *testing.T, a, b io.Reader, want string) {
	t.Helper()
	got, err := ReplayWindowPair(a, b)
	if got != nil || err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("wanted %q and no output: bytes=%d err=%v", want, len(got), err)
	}
	t.Logf("rejected, result_bytes=0: %v", err)
}

func archivedPair122(t *testing.T) {
	t.Helper()
	paths := strings.Split(*ageInputs116, "|")
	if len(paths) != 4 || slices.Contains(paths, "") {
		t.Fatal("need all four explicitly pinned paths: R01 window|bridge|R03 window|bridge")
	}
	a := readPinned65(t, paths[0], "485d80905f73ee57dcafc9770d2ef8b723b478308947d5ccebd1f527ce927427")
	ab := readPinned65(t, paths[1], "f8bb9c183e157df2df24f8fd30b77690514cfe1d410e4d901a4bfa9b88c46e5e")
	b := readPinned65(t, paths[2], "73649ffb4bea76cf7de205ff4f590f3f1b3ffa3a283b49dfb1b07fef989d52da")
	bb := readPinned65(t, paths[3], "563452d09d5617d8174ea3d825774127acc61d543dc487040cdfc83633372f76")
	var bridges [2]historicalBridge
	for i, w := range [][]byte{a, b} {
		want := [][]byte{ab, bb}[i]
		got, err := ReplayWindow(bytes.NewReader(w))
		if err != nil || !bytes.Equal(got, want) || json.Unmarshal(want, &bridges[i]) != nil {
			t.Fatalf("archive window %d does not match its pinned independent bridge: %v", i+1, err)
		}
		t.Logf("archive window %d bridge byte-identical: %d bytes SHA-256=%x", i+1, len(got), sha256.Sum256(got))
	}
	old, next := bridges[0], bridges[1]
	if len(old.Headers) != 3 || len(next.Headers) != 2 {
		t.Fatal("frozen historical chain shape changed")
	}
	got, raw := checkWindowPair122(t, a, b)
	wantGap := windowPairGap{MissingDualSourceRanges: []unobservedRange{{73858769, 73859598, 830}},
		MissingDualSourceCount: 830, SingleSourceHeights: []int64{73858770},
		UnseenRanges: []unobservedRange{{73858769, 73858769, 1}, {73858771, 73859598, 828}}, UnseenCount: 829}
	if got.Common != (handoverProgress{old.Headers[2], next.Headers[0], 831, "advanced"}) ||
		got.Common.Before.Height != 73858768 || got.Common.After.Height != 73859599 || !reflect.DeepEqual(got.Gap, wantGap) {
		t.Fatalf("wrong R01/R03 boundary or gap classification: %+v %+v", got.Common, got.Gap)
	}
	for i, s := range got.Sources {
		if s != (handoverSource{old.Sources[i].Origin, handoverProgress{old.Sources[i].After, next.Sources[i].Before, 831, "advanced"}}) {
			t.Fatalf("source %d did not use last-to-first batch progress: %+v", i+1, s)
		}
	}
	times := []time.Time{got.EarlierWindow.StartedAt, got.EarlierWindow.FinishedAt, got.LaterWindow.StartedAt, got.LaterWindow.FinishedAt}
	wantTimes := []string{"2026-12-24T16:08:26.306036Z", "2026-12-24T16:08:38.470818Z", "2026-12-24T16:50:15.040241Z", "2026-12-24T16:50:26.031715Z"}
	for i, at := range times {
		if at.UTC().Format(time.RFC3339Nano) != wantTimes[i] {
			t.Fatalf("wrong archived window time %d: %s", i, at)
		}
	}
	requirePairReject122(t, bytes.NewReader(b), bytes.NewReader(a), "later window must start after the complete earlier window finished")
	if _, restored := checkWindowPair122(t, a, b); !bytes.Equal(restored, raw) {
		t.Fatal("archive pair output changed after restoring order")
	}
	t.Logf("G122_ARCHIVED_RESULT %s", bytes.TrimSuffix(raw, []byte{'\n'}))
	t.Logf("archive order restored byte-for-byte: sha256=%x", sha256.Sum256(raw))
}

func TestReplayWindowPair122(t *testing.T) {
	supplied := false
	flag.Visit(func(f *flag.Flag) { supplied = supplied || f.Name == "g116-age-inputs" })
	if supplied {
		t.Run("frozen-R01-to-R03", archivedPair122)
	}
	h := headerChain74(t)
	start, next := observed, observed.Add(7*time.Second)
	older := pairWindow122(t, start, pairSolids122(h[0], h[0]), pairSolids122(h[1], h[1]))
	adjacent := pairWindow122(t, next, pairSolids122(h[2], h[2]), pairSolids122(h[3], h[3]))
	_, original := checkWindowPair122(t, older, adjacent)
	restore := func(t *testing.T) {
		t.Helper()
		if _, got := checkWindowPair122(t, older, adjacent); !bytes.Equal(got, original) {
			t.Fatal("synthetic pair did not recover byte-for-byte")
		}
		t.Log("original synthetic pair restored")
	}
	for _, c := range []struct {
		name  string
		a, b  []byte
		delta int64
		want  windowPairGap
	}{
		{"same-boundary", older, pairWindow122(t, next, pairSolids122(h[1], h[1]), pairSolids122(h[2], h[2])), 0,
			windowPairGap{MissingDualSourceRanges: []unobservedRange{}, SingleSourceHeights: []int64{}, UnseenRanges: []unobservedRange{}}},
		{"adjacent-boundary", older, adjacent, 1,
			windowPairGap{MissingDualSourceRanges: []unobservedRange{}, SingleSourceHeights: []int64{}, UnseenRanges: []unobservedRange{}}},
		{"deduplicated-single-source-and-parent-only",
			pairWindow122(t, start, pairSolids122(h[0], h[2]), pairSolids122(h[1], h[2])),
			pairWindow122(t, next, pairSolids122(h[4], h[4]), pairSolids122(h[5], h[5])), 3,
			windowPairGap{MissingDualSourceRanges: []unobservedRange{{102, 103, 2}}, MissingDualSourceCount: 2,
				SingleSourceHeights: []int64{102}, UnseenRanges: []unobservedRange{{103, 103, 1}}, UnseenCount: 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, _ := checkWindowPair122(t, c.a, c.b)
			state := "advanced"
			if c.delta == 0 {
				state = "unchanged"
			}
			if got.Common.Delta != c.delta || got.Common.Status != state || !reflect.DeepEqual(got.Gap, c.want) {
				t.Fatalf("unexpected common point or gap: common=%+v gap=%+v", got.Common, got.Gap)
			}
			t.Logf("synthetic common delta=%d status=%s single_source=%v unseen=%v", got.Common.Delta, got.Common.Status, got.Gap.SingleSourceHeights, got.Gap.UnseenRanges)
		})
	}
	t.Run("huge-gap-near-max-int64", func(t *testing.T) {
		a := testHeader(math.MaxInt64-1, -3*time.Second, 55)
		b := testHeader(math.MaxInt64, -2*time.Second, 56)
		b.ParentHash = unhex(independentID99(t, a))
		far := pairWindow122(t, next, pairSolids122(a, a), pairSolids122(b, b))
		got, _ := checkWindowPair122(t, older, far)
		want := []unobservedRange{{102, math.MaxInt64 - 2, math.MaxInt64 - 103}}
		if got.Common.After.Height != math.MaxInt64-1 || got.Common.Delta != math.MaxInt64-102 ||
			got.Gap.UnseenCount != math.MaxInt64-103 || got.Gap.MissingDualSourceCount != got.Gap.UnseenCount ||
			!reflect.DeepEqual(got.Gap.UnseenRanges, want) || !reflect.DeepEqual(got.Gap.MissingDualSourceRanges, want) ||
			len(got.Gap.SingleSourceHeights) != 0 {
			t.Fatalf("large gap wrong: %+v", got)
		}
		t.Logf("synthetic gap represented by one interval: %+v", want[0])
	})
	both := pairWindow122(t, start, pairSolids122(h[0], h[0]), pairSolids122(h[2], h[2]), h[1])
	complete := start.Add(2*time.Second + 3*time.Nanosecond)
	for _, c := range []struct {
		name   string
		offset time.Duration
	}{
		{"after-last-batch-but-overlaps-final-supplement", -time.Nanosecond},
		{"equal-to-final-supplement-end", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer restore(t)
			later := pairWindow122(t, complete.Add(c.offset), pairSolids122(h[2], h[2]), pairSolids122(h[3], h[3]))
			requirePairReject122(t, bytes.NewReader(both), bytes.NewReader(later), "later window must start after the complete earlier window finished")
		})
	}
	t.Run("one-nanosecond-after-final-supplement", func(t *testing.T) {
		later := pairWindow122(t, complete.Add(time.Nanosecond), pairSolids122(h[2], h[2]), pairSolids122(h[3], h[3]))
		got, _ := checkWindowPair122(t, both, later)
		if !got.EarlierWindow.FinishedAt.Equal(complete) || !got.LaterWindow.StartedAt.Equal(complete.Add(time.Nanosecond)) {
			t.Fatalf("wrong full window bounds: %+v", got)
		}
	})
	branched := func(original, parent *core.BlockHeaderRaw, edit func(*core.BlockHeaderRaw)) *core.BlockHeaderRaw {
		copy := proto.CloneOf(original)
		if parent != nil {
			copy.ParentHash = unhex(independentID99(t, parent))
		}
		if edit != nil {
			edit(copy)
		}
		return copy
	}
	tag := func(h *core.BlockHeaderRaw) { h.TxTrieRoot[0] ^= 0xff }
	highOlder := pairWindow122(t, start, pairSolids122(h[0], h[2]), pairSolids122(h[1], h[3]))
	h2 := branched(h[2], nil, tag)
	h3 := branched(h[3], h2, nil)
	h4 := branched(h[4], h3, nil)
	mid := branched(h[3], nil, tag)
	end := branched(h[4], mid, nil)
	badParent := branched(h[2], nil, func(v *core.BlockHeaderRaw) { v.ParentHash[31] ^= 1 })
	badClock := branched(h[2], nil, func(v *core.BlockHeaderRaw) { v.Timestamp = h[1].Timestamp })
	for _, c := range []struct {
		name string
		a, b []byte
		want string
	}{
		{"visible-single-source-conflict", highOlder,
			pairWindow122(t, next, pairSolids122(h2, h4), pairSolids122(h3, h4)),
			"earlier window height 102 vs later window height 102: same-height header conflict"},
		{"visible-supplement-conflict", highOlder,
			pairWindow122(t, next, pairSolids122(h[2], end), pairSolids122(end, end), mid),
			"earlier window height 103 vs later window height 103: same-height header conflict"},
		{"equal-source-boundary-conflict", highOlder,
			pairWindow122(t, next, pairSolids122(h[2], mid), pairSolids122(mid, end)),
			"source 2 across windows: same-height header conflict"},
		{"source-regression-despite-common-forward",
			pairWindow122(t, start, pairSolids122(h[0], h[2]), pairSolids122(h[1], h[4])),
			pairWindow122(t, next, pairSolids122(h[2], h[3]), pairSolids122(h[3], h[4])),
			"source 2 across windows: height regressed"},
		{"adjacent-parent-conflict", older,
			pairWindow122(t, next, pairSolids122(badParent, badParent), pairSolids122(branched(h[3], badParent, nil), branched(h[3], badParent, nil))),
			"earlier window height 101 vs later window height 102: direct parent does not match the adjacent header"},
		{"cross-window-time-conflict", older,
			pairWindow122(t, next, pairSolids122(badClock, badClock), pairSolids122(branched(h[3], badClock, nil), branched(h[3], badClock, nil))),
			"earlier window height 101 vs later window height 102: block timestamps are not strictly increasing with height"},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer restore(t)
			for i, local := range [][]byte{c.a, c.b} {
				if _, err := ReplayWindow(bytes.NewReader(local)); err != nil {
					t.Fatalf("test window %d must be valid in isolation: %v", i+1, err)
				}
			}
			requirePairReject122(t, bytes.NewReader(c.a), bytes.NewReader(c.b), c.want)
		})
	}
	tooLong := make([]byte, maxWindowRecording+7)
	stale := marshal58(t, shiftedAgeWindow116(t, older, 4*time.Minute, time.UTC))
	badProof := editWindow105(t, older, func(m map[string]any) { m["verification"] = map[string]any{} })
	for _, c := range []struct {
		name  string
		input []byte
		size  int
		want  string
	}{
		{"earlier-stale", stale, len(stale), "earlier window: earlier_recording: header is stale"},
		{"earlier-bad-verification", badProof, len(badProof), "earlier window: window verification does not match"},
		{"earlier-oversize", tooLong, maxWindowRecording + 1, "earlier window: input exceeds size limit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer restore(t)
			e := &pairCountReader122{r: bytes.NewReader(c.input)}
			l := &pairCountReader122{r: bytes.NewReader(adjacent)}
			requirePairReject122(t, e, l, c.want)
			if e.n != c.size || l.calls != 0 {
				t.Fatalf("bad first input read bytes=%d, second calls=%d", e.n, l.calls)
			}
			t.Logf("earlier bytes=%d; later reader calls=%d", e.n, l.calls)
		})
	}
	t.Run("later-oversize", func(t *testing.T) {
		defer restore(t)
		l := &pairCountReader122{r: bytes.NewReader(tooLong)}
		requirePairReject122(t, bytes.NewReader(older), l, "later window: input exceeds size limit")
		if l.n != maxWindowRecording+1 {
			t.Fatalf("second reader not bounded at cap plus one: %d", l.n)
		}
	})
	t.Run("read-error-redacted", func(t *testing.T) {
		defer restore(t)
		boom := readerFunc107(func([]byte) (int, error) { return 0, errors.New("private reader content") })
		l := &pairCountReader122{r: bytes.NewReader(adjacent)}
		got, err := ReplayWindowPair(boom, l)
		if got != nil || err == nil || err.Error() != "earlier window: input read failed" || l.calls != 0 {
			t.Fatalf("reader error was not redacted or second reader was read: bytes=%d calls=%d", len(got), l.calls)
		}
	})
}
