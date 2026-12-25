package nileobserve

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

var headerRangeInputs127 = flag.String("g127-range-inputs", "", "ten explicit pinned offline header-range paths separated by |")

const privateRangeText127 = "/private/g127-invalid-reader"

type rangeRead127 struct {
	src          io.Reader
	calls, bytes int
}

func (r *rangeRead127) Read(p []byte) (int, error) {
	r.calls++
	n, err := r.src.Read(p)
	r.bytes += n
	return n, err
}

func countedRange127(wire [][]byte) ([]io.Reader, []*rangeRead127) {
	readers := make([]io.Reader, len(wire))
	counts := make([]*rangeRead127, len(wire))
	for i, b := range wire {
		counts[i] = &rangeRead127{src: bytes.NewReader(b)}
		readers[i] = counts[i]
	}
	return readers, counts
}

func checkRangeReadPrefix127(t *testing.T, counts []*rangeRead127, visited int) {
	t.Helper()
	for i, r := range counts {
		if (r.calls > 0) != (i < visited) {
			t.Fatalf("candidate position %d: %d Read calls, expected to visit only the first %d", i+1, r.calls, visited)
		}
	}
}

func idFromRangeWire127(t *testing.T, wire []byte) Header {
	t.Helper()
	var raw core.BlockHeaderRaw
	if proto.Unmarshal(wire, &raw) != nil {
		t.Fatal("pinned witness is not native header wire data")
	}
	// Hash the exact input bytes, not the implementation's decoded or
	// reserialized header, and replace the first eight hash bytes.
	sum := sha256.Sum256(wire)
	binary.BigEndian.PutUint64(sum[:8], uint64(raw.Number))
	return Header{Height: raw.Number, ID: hex.EncodeToString(sum[:]), Parent: hex.EncodeToString(raw.ParentHash), TimestampMS: raw.Timestamp}
}

func verifyRange127(t *testing.T, window, expectedBridge []byte, wire [][]byte) []byte {
	t.Helper()
	var frozen historicalBridge
	if json.Unmarshal(expectedBridge, &frozen) != nil || len(frozen.Headers) != len(wire) {
		t.Fatal("invalid independent bridge comparison fixture")
	}
	readers, counts := countedRange127(wire)
	capture := &rangeRead127{src: bytes.NewReader(window)}
	got, err := CompareWindowHeaderRange(capture, readers)
	if err != nil || capture.bytes != len(window) || !bytes.HasSuffix(got, []byte{'\n'}) || bytes.Count(got, []byte{'\n'}) != 1 {
		t.Fatalf("range output invalid: bytes=%d window bytes read=%d err=%v", len(got), capture.bytes, err)
	}
	checkRangeReadPrefix127(t, counts, len(wire))
	var result windowHeaderRangeComparison
	fields, shapeErr := exactWindowObject(got, "schema", "mode", "network", "scope", "ready", "links", "headers", "historical_match")
	if shapeErr != nil || json.Unmarshal(got, &result) != nil ||
		result.Schema != "gotron.nile.window_header_range.v1" || result.Mode != "compare-window-header-range" ||
		result.Network != "nile" || result.Scope != "external_headers_only" || result.Ready ||
		!bytes.Equal(fields["ready"], []byte("false")) || !result.HistoricalMatch ||
		result.Links != int64(len(wire)-1) || result.Links != frozen.Links || len(result.Headers) != len(wire) {
		t.Fatal("range envelope did not match the frozen bridge or the offline-only contract")
	}
	for i, b := range wire {
		want := idFromRangeWire127(t, b)
		role := "supplement"
		if i == 0 {
			role = "before"
		} else if i == len(wire)-1 {
			role = "after"
		}
		current := result.Headers[i]
		if counts[i].bytes != len(b) || current.Role != role || current.Header != want || want != frozen.Headers[i] {
			t.Fatalf("candidate position %d did not match the exact wire and bridge", i+1)
		}
		if i > 0 {
			prev := result.Headers[i-1].Header
			if want.Height != prev.Height+1 || want.Parent != prev.ID || want.TimestampMS <= prev.TimestampMS {
				t.Fatalf("candidate position %d is not a strict direct successor", i+1)
			}
		}
	}
	return got
}

func rejectRange127(t *testing.T, window io.Reader, candidates []io.Reader, marker error, pos int, height int64) {
	t.Helper()
	out, err := CompareWindowHeaderRange(window, candidates)
	if out != nil || !errors.Is(err, marker) || strings.Contains(err.Error(), privateRangeText127) {
		t.Fatalf("expected %v without output or private input text, got %d bytes and %v", marker, len(out), err)
	}
	if pos != 0 && err.Error() != fmt.Sprintf("candidate %d (expected height %d): %s", pos, height, marker) {
		t.Fatalf("candidate first error location is wrong: %v", err)
	}
	t.Logf("rejected without output: %v", err)
}

func wireRange127(t *testing.T, headers []*core.BlockHeaderRaw) [][]byte {
	t.Helper()
	out := make([][]byte, len(headers))
	for i, h := range headers {
		out[i] = nativeHeader107(t, h)
	}
	return out
}

func TestCompareWindowHeaderRange127(t *testing.T) {
	t.Run("synthetic-adjacent", func(t *testing.T) {
		window, bridge, h := windowFixture105(t, 1)
		wire := wireRange127(t, h[:2])
		got := verifyRange127(t, window, bridge, wire)
		if !bytes.Equal(got, verifyRange127(t, window, bridge, wire)) {
			t.Fatal("adjacent result differed on repeat")
		}
		t.Log("synthetic two-header lower bound: byte-identical on repeat")
	})

	window, bridge, raw := windowFixture105(t, 4)
	wire := wireRange127(t, raw[:5])
	baseline := verifyRange127(t, window, bridge, wire)
	restore := func(t *testing.T) {
		t.Helper()
		if !bytes.Equal(baseline, verifyRange127(t, window, bridge, wire)) {
			t.Fatal("original five-header range did not recover byte-for-byte")
		}
		t.Log("original synthetic five-header range restored byte-for-byte")
	}
	t.Run("synthetic-five-headers", restore)
	extra := append(slices.Clone(wire), nativeHeader107(t, raw[5]))
	for _, tc := range []struct {
		name string
		wire [][]byte
	}{
		{"missing-middle", append(slices.Clone(wire[:2]), wire[3:]...)},
		{"too-many-with-single-source", extra},
		{"no-candidates", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, counters := countedRange127(tc.wire)
			rejectRange127(t, bytes.NewReader(window), r, errRangeCount, 0, 0)
			checkRangeReadPrefix127(t, counters, 0)
			restore(t)
		})
	}

	mutated := func(index int, edit func(*core.BlockHeaderRaw)) []byte {
		h := proto.CloneOf(raw[index])
		edit(h)
		return nativeHeader107(t, h)
	}
	for _, tc := range []struct {
		name string
		wire [][]byte
		at   int
		want error
	}{
		{"repeat-middle", [][]byte{wire[0], wire[1], wire[1], wire[3], wire[4]}, 2, errRangeCandidateHeight},
		{"swap-middle", [][]byte{wire[0], wire[2], wire[1], wire[3], wire[4]}, 1, errRangeCandidateHeight},
		{"middle-parent-tail", [][]byte{wire[0], mutated(1, func(h *core.BlockHeaderRaw) { h.ParentHash[31] ^= 1 }), wire[2], wire[3], wire[4]}, 1, errRangeCandidateParent},
		{"middle-equal-time", [][]byte{wire[0], mutated(1, func(h *core.BlockHeaderRaw) { h.Timestamp = raw[0].Timestamp }), wire[2], wire[3], wire[4]}, 1, errRangeCandidateTime},
		{"middle-changed-version", [][]byte{wire[0], mutated(1, func(h *core.BlockHeaderRaw) { h.Version++ }), wire[2], wire[3], wire[4]}, 1, errRangeCandidateConflict},
		{"before-changed-version", [][]byte{mutated(0, func(h *core.BlockHeaderRaw) { h.Version++ }), wire[1], wire[2], wire[3], wire[4]}, 0, errRangeCandidateConflict},
		{"after-changed-version", [][]byte{wire[0], wire[1], wire[2], wire[3], mutated(4, func(h *core.BlockHeaderRaw) { h.Version++ })}, 4, errRangeCandidateConflict},
		{"truncated-wire", [][]byte{wire[0], {0x08, 0x80}, wire[2], wire[3], wire[4]}, 1, errInvalidCandidateHeader},
		{"duplicate-wire-fields", [][]byte{wire[0], bytes.Join([][]byte{wire[1], wire[1]}, nil), wire[2], wire[3], wire[4]}, 1, errInvalidCandidateHeader},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, counters := countedRange127(tc.wire)
			rejectRange127(t, bytes.NewReader(window), r, tc.want, tc.at+1, raw[tc.at].Number)
			checkRangeReadPrefix127(t, counters, tc.at+1)
			restore(t)
		})
	}

	fault := readerFunc107(func([]byte) (int, error) { return 0, errors.New(privateRangeText127) })
	t.Run("candidate-read-error", func(t *testing.T) {
		r, counters := countedRange127(wire)
		counters[1].src = io.MultiReader(bytes.NewReader(wire[1]), fault)
		rejectRange127(t, bytes.NewReader(window), r, errRangeCandidateRead, 2, raw[1].Number)
		checkRangeReadPrefix127(t, counters, 2)
		if counters[1].bytes != len(wire[1]) {
			t.Fatal("fault must arrive after the complete header bytes")
		}
		restore(t)
	})
	t.Run("candidate-byte-cap", func(t *testing.T) {
		r, counters := countedRange127(wire)
		counters[1].src = bytes.NewReader(make([]byte, maxCandidateHeader+9))
		rejectRange127(t, bytes.NewReader(window), r, errRangeCandidateRead, 2, raw[1].Number)
		checkRangeReadPrefix127(t, counters, 2)
		if counters[1].bytes != maxCandidateHeader+1 {
			t.Fatalf("candidate read %d bytes, want limit plus one", counters[1].bytes)
		}
		restore(t)
	})
	var typedNil *bytes.Reader
	for _, tc := range []struct {
		name string
		r    io.Reader
	}{
		{"nil-candidate", nil}, {"typed-nil-candidate", typedNil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, counters := countedRange127(wire)
			r[1] = tc.r
			rejectRange127(t, bytes.NewReader(window), r, errInvalidCandidateHeader, 2, raw[1].Number)
			checkRangeReadPrefix127(t, counters, 1)
			restore(t)
		})
	}

	for _, tc := range []struct {
		name string
		edit func(map[string]any)
	}{
		{"edited-embedded-verification", func(m map[string]any) { windowMap105(m, "verification")["historical_links_verified"] = false }},
		{"wrong-supplement-request", func(m map[string]any) { windowMap105(m, "supplements", 0, "reads", 1)["request"] = privateRangeText127 }},
		{"wrong-supplement-source", func(m map[string]any) { windowMap105(m, "supplements", 0, "reads", 0)["origin"] = ex }},
		{"supplement-response-disagrees", func(m map[string]any) {
			h := proto.CloneOf(raw[1])
			h.Version++
			windowMap105(m, "supplements", 0, "reads", 1)["response"] = json.RawMessage(encodedHeader(t, h))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, counters := countedRange127(wire)
			rejectRange127(t, bytes.NewReader(editWindow105(t, window, tc.edit)), r, errRangeWindow, 0, 0)
			checkRangeReadPrefix127(t, counters, 0)
			restore(t)
		})
	}
	for _, tc := range []struct {
		name string
		r    io.Reader
	}{
		{"nil-window", nil}, {"typed-nil-window", typedNil}, {"window-read-error", fault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, counters := countedRange127(wire)
			// A bad window wins even if the candidate count is also wrong.
			rejectRange127(t, tc.r, r[:4], errRangeWindow, 0, 0)
			checkRangeReadPrefix127(t, counters, 0)
			restore(t)
		})
	}
	t.Run("window-byte-cap", func(t *testing.T) {
		r, counters := countedRange127(wire)
		large := &rangeRead127{src: bytes.NewReader(make([]byte, maxWindowRecording+7))}
		rejectRange127(t, large, r, errRangeWindow, 0, 0)
		checkRangeReadPrefix127(t, counters, 0)
		if large.bytes != maxWindowRecording+1 {
			t.Fatalf("window read %d bytes, want limit plus one", large.bytes)
		}
		restore(t)
	})

	t.Run("explicit-input-shape", func(t *testing.T) {
		if paths, err := rangePaths127(""); paths != nil || err == nil {
			t.Fatal("explicit empty argument did not fail")
		}
		if paths, err := rangePaths127(strings.Repeat("relative|", 9) + "relative"); paths != nil || err == nil {
			t.Fatal("nonabsolute input paths did not fail")
		}
	})
	supplied := false
	flag.Visit(func(f *flag.Flag) { supplied = supplied || f.Name == "g127-range-inputs" })
	if supplied {
		t.Run("frozen", compareFrozenRanges127)
	}
}

func rangePaths127(spec string) ([]string, error) {
	paths := strings.Split(spec, "|")
	if len(paths) != 10 {
		return nil, errors.New("explicit range archive argument must contain all ten paths")
	}
	for i, path := range paths {
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("range archive input %d must be an absolute path", i+1)
		}
	}
	return paths, nil
}

func readRangeInputs127(paths []string) ([][]byte, error) {
	want := [...]struct {
		size int64
		sha  string
	}{
		{11136, "48a5148802930bfc06fc1737099803d7810361eb5eb36b6fa6138f880144cd2c"},
		{2557, "86d0dc39be0bab3259878f14c353c7e1e88d9757eb48a805027f6fdaa9bbd811"},
		{105, "2418c9f26fbb71bb91af550e37233a8c4602ecf73314d1f3fa5b1d363c66b8ef"},
		{105, "c6ab301025583795a54e2893388c7d50931eded4acb1b724b39512b76a6a9594"},
		{105, "07fd339a879f6e914042b86d205edeb8cadf569a4de3446043c649606103f1bc"},
		{105, "591797fcbc583872e536f13848bc35a55b6a4fa0b232333291073b32bd6812be"},
		{9140, "73649ffb4bea76cf7de205ff4f590f3f1b3ffa3a283b49dfb1b07fef989d52da"},
		{1787, "563452d09d5617d8174ea3d825774127acc61d543dc487040cdfc83633372f76"},
		{105, "45a87ab34ac5aa8f18069ea0bd46fe21ab064a553de832f44402402a432fa8c3"},
		{105, "2107226a54a9342bcafc273f8ca2775baf301f7756ef257ec70d29df2ac709d5"},
	}
	data := make([][]byte, len(want))
	for i, pin := range want {
		path := paths[i]
		fi, err := os.Stat(path)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() != pin.size {
			return nil, fmt.Errorf("range archive input %d missing or wrong size", i+1)
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("cannot open range archive input %d", i+1)
		}
		raw, err := io.ReadAll(io.LimitReader(f, pin.size+1))
		closeErr := f.Close()
		if err != nil || closeErr != nil || int64(len(raw)) != pin.size || fmt.Sprintf("%x", sha256.Sum256(raw)) != pin.sha {
			return nil, fmt.Errorf("range archive input %d failed frozen digest check", i+1)
		}
		data[i] = raw
	}
	return data, nil
}

func compareFrozenRanges127(t *testing.T) {
	t.Helper()
	paths, err := rangePaths127(*headerRangeInputs127)
	if err != nil {
		t.Fatal(err)
	}
	input, err := readRangeInputs127(paths)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("R23-with-supplement", func(t *testing.T) {
		window, bridge, wire, single := input[0], input[1], input[2:5], input[5]
		if proof, err := ReplayWindow(bytes.NewReader(window)); err != nil || !bytes.Equal(proof, bridge) {
			t.Fatal("R23 replay did not exactly reproduce the independent frozen bridge")
		}
		if idFromRangeWire127(t, wire[0]).Height != 73867532 ||
			idFromRangeWire127(t, wire[1]).Height != 73867533 ||
			idFromRangeWire127(t, wire[2]).Height != 73867534 || idFromRangeWire127(t, single).Height != 73867535 {
			t.Fatal("frozen R23 candidate or single-source height changed")
		}
		good := verifyRange127(t, window, bridge, wire)
		if got, err := CompareWindowHeader(bytes.NewReader(window), bytes.NewReader(wire[1])); got != nil || !errors.Is(err, errNoWindowCommonPoint) {
			t.Fatal("G107 single-header comparison incorrectly accepted the supplement")
		}
		r, counters := countedRange127([][]byte{wire[0], single, wire[2]})
		rejectRange127(t, bytes.NewReader(window), r, errRangeCandidateHeight, 2, 73867533)
		checkRangeReadPrefix127(t, counters, 2)
		r, counters = countedRange127(append(slices.Clone(wire), single))
		rejectRange127(t, bytes.NewReader(window), r, errRangeCount, 0, 0)
		checkRangeReadPrefix127(t, counters, 0)
		if !bytes.Equal(verifyRange127(t, window, bridge, wire), good) {
			t.Fatal("R23 did not restore byte-for-byte")
		}
		t.Logf("G127_ARCHIVED_RESULT R23 %s", bytes.TrimSuffix(good, []byte{'\n'}))
		t.Logf("R23 recovered sha256=%x; supplement still rejected by G107", sha256.Sum256(good))
	})
	t.Run("R03-adjacent", func(t *testing.T) {
		window, bridge, wire := input[6], input[7], input[8:10]
		if proof, err := ReplayWindow(bytes.NewReader(window)); err != nil || !bytes.Equal(proof, bridge) {
			t.Fatal("R03 replay did not exactly reproduce the independent frozen bridge")
		}
		if idFromRangeWire127(t, wire[0]).Height != 73859599 || idFromRangeWire127(t, wire[1]).Height != 73859600 {
			t.Fatal("frozen R03 candidate heights changed")
		}
		good := verifyRange127(t, window, bridge, wire)
		r, counters := countedRange127([][]byte{wire[1], wire[0]})
		rejectRange127(t, bytes.NewReader(window), r, errRangeCandidateHeight, 1, 73859599)
		checkRangeReadPrefix127(t, counters, 1)
		if !bytes.Equal(verifyRange127(t, window, bridge, wire), good) {
			t.Fatal("R03 did not restore byte-for-byte")
		}
		t.Logf("G127_ARCHIVED_RESULT R03 %s", bytes.TrimSuffix(good, []byte{'\n'}))
		t.Logf("R03 recovered sha256=%x; no supplement", sha256.Sum256(good))
	})
	t.Run("explicit-bad-pins", func(t *testing.T) {
		bad := slices.Clone(paths)
		bad[2] = filepath.Join(paths[2], "not-a-file")
		if out, err := readRangeInputs127(bad); out != nil || err == nil || err.Error() != "range archive input 3 missing or wrong size" {
			t.Fatal("explicit missing archive did not fail")
		}
		bad[2] = paths[3] // Same file size, but the wrong full digest.
		if out, err := readRangeInputs127(bad); out != nil || err == nil || err.Error() != "range archive input 3 failed frozen digest check" {
			t.Fatal("explicit wrong archive digest did not fail")
		}
	})
}
