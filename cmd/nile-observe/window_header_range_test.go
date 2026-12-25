package main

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
	"time"

	"github.com/Redchar1992/go-tron/internal/nileobserve"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

var headerRangeCLIInputs128 = flag.String("g128-range-inputs", "", "ten pinned offline header-range input/reference paths, separated by |")

func headerRangeArgs128(paths, digests []string) []string {
	args := append([]string{"--replay-window", paths[0], "--compare-header-range"}, paths[1:]...)
	return append(append(args, "--expect-sha256"), digests...)
}

func headerRangeTemp128(t *testing.T, files [][]byte) ([]string, []string) {
	t.Helper()
	dir := t.TempDir()
	paths, pins := make([]string, len(files)), make([]string, len(files))
	for i, b := range files {
		paths[i] = filepath.Join(dir, fmt.Sprintf("private-g128-%d", i))
		pins[i] = checksum114(b)
		writePairTestFile123(t, paths[i], b)
	}
	return paths, pins
}

// Extend the existing synthetic capture templates with a local, unsigned
// chain of the chosen length. No frozen archive is needed for normal tests.
func syntheticHeaderRangeCLI128(t *testing.T, count int) [][]byte {
	t.Helper()
	a, b, mid, _ := cliFixture99(t)
	record := func(path string) (map[string]json.RawMessage, []map[string]json.RawMessage) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var env map[string]json.RawMessage
		var reads []map[string]json.RawMessage
		if json.Unmarshal(data, &env) != nil || json.Unmarshal(env["reads"], &reads) != nil {
			t.Fatal("invalid synthetic recording template")
		}
		return env, reads
	}
	var start time.Time
	env, _ := record(a)
	if json.Unmarshal(env["started_at"], &start) != nil {
		t.Fatal("invalid synthetic clock")
	}
	response := make([]json.RawMessage, count)
	inputs := make([][]byte, count+1)
	parent := make([]byte, 32)
	binary.BigEndian.PutUint64(parent, 99)
	for i := 0; i < count; i++ {
		h := &core.BlockHeaderRaw{
			Number: 100 + int64(i), Timestamp: start.Add(time.Duration(i*3-20) * time.Second).UnixMilli(),
			ParentHash: parent, TxTrieRoot: bytes.Repeat([]byte{byte(1 + i)}, 32),
			WitnessAddress: append([]byte{0x41}, make([]byte, 20)...), Version: 41,
		}
		wire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		inputs[i+1] = wire
		response[i], parent = cliHeader99(t, h)
	}
	request := func(i int) json.RawMessage {
		return pairJSON123(t, fmt.Sprintf("/walletsolidity/getblockbynum?num=%d", 100+i))
	}
	batch := func(path string, i int) json.RawMessage {
		env, reads := record(path)
		if len(reads) != 6 {
			t.Fatal("wrong six-read fixture")
		}
		for _, j := range []int{1, 3, 4, 5} {
			reads[j]["response"] = response[i]
			if j >= 4 {
				reads[j]["request"] = request(i)
			}
		}
		env["reads"] = pairJSON123(t, reads)
		return pairJSON123(t, env)
	}
	first, last := batch(a, 0), batch(b, count-1)
	supp := make([]json.RawMessage, count-2)
	readers := make([]io.Reader, len(supp))
	for j := range supp {
		i := j + 1
		env, reads := record(mid)
		if len(reads) != 2 {
			t.Fatal("wrong supplement fixture")
		}
		at := start.Add(time.Duration(i+1) * time.Second)
		env["started_at"] = pairJSON123(t, at)
		env["finished_at"] = pairJSON123(t, at.Add(3*time.Millisecond))
		for k, r := range reads {
			r["request"], r["response"] = request(i), response[i]
			r["received_at"] = pairJSON123(t, at.Add(time.Duration(k+1)*time.Millisecond))
		}
		env["reads"] = pairJSON123(t, reads)
		supp[j] = pairJSON123(t, env)
		readers[j] = bytes.NewReader(supp[j])
	}
	proof, err := nileobserve.ReplayBridge(bytes.NewReader(first), bytes.NewReader(last), readers)
	if err != nil {
		t.Fatal(err)
	}
	inputs[0] = pairJSON123(t, map[string]any{
		"schema": "gotron.nile.recorded_window.v1", "mode": "record-window", "network": "nile",
		"scope": "external_headers_only", "ready": false, "earlier_recording": first, "later_recording": last,
		"supplements": supp, "verification": json.RawMessage(proof),
	})
	return inputs
}

func verifyHeaderRangeCLI128(t *testing.T, out []byte, wires [][]byte) {
	t.Helper()
	var got struct {
		Schema, Mode, Network, Scope string
		Ready                        *bool
		Links                        int
		HistoricalMatch              bool `json:"historical_match"`
		Headers                      []struct {
			Role   string
			Header cliHeaderRef107
		}
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(out, &got) != nil || json.Unmarshal(out, &envelope) != nil || len(envelope) != 8 ||
		got.Schema != "gotron.nile.window_header_range.v1" || got.Mode != "compare-window-header-range" ||
		got.Network != "nile" || got.Scope != "external_headers_only" || got.Ready == nil || *got.Ready ||
		!got.HistoricalMatch || got.Links != len(wires)-1 || len(got.Headers) != len(wires) ||
		!bytes.HasSuffix(out, []byte{'\n'}) || bytes.Count(out, []byte{'\n'}) != 1 {
		t.Fatal("invalid CLI range document")
	}
	for i, wire := range wires {
		var h core.BlockHeaderRaw
		if err := proto.Unmarshal(wire, &h); err != nil {
			t.Fatal("invalid native test header")
		}
		id := sha256.Sum256(wire)
		binary.BigEndian.PutUint64(id[:8], uint64(h.Number))
		want := cliHeaderRef107{Height: h.Number, ID: hex.EncodeToString(id[:]), Parent: hex.EncodeToString(h.ParentHash), TimestampMS: h.Timestamp}
		role := "supplement"
		if i == 0 {
			role = "before"
		} else if i == len(wires)-1 {
			role = "after"
		}
		entry := got.Headers[i]
		if entry.Role != role || entry.Header != want {
			t.Fatalf("position %d differs from the independently hashed wire", i+1)
		}
		if i > 0 {
			prev := got.Headers[i-1].Header
			if want.Parent != prev.ID || want.Height != prev.Height+1 || want.TimestampMS <= prev.TimestampMS {
				t.Fatalf("position %d does not follow the previous header", i+1)
			}
		}
	}
}

func checkRangeError128(t *testing.T, code, wantCode int, out []byte, want string, hidden ...string) {
	t.Helper()
	if code != wantCode {
		t.Fatalf("range CLI exit=%d, want=%d", code, wantCode)
	}
	msg := requireCLIError82(t, out, want)
	for _, secret := range hidden {
		if secret != "" && strings.Contains(msg, secret) {
			t.Fatal("CLI error echoed original path, pin or reader text")
		}
	}
}

func checkedRangePin128(t *testing.T, path, want string, size int64) []byte {
	t.Helper()
	sum, err := readRangeArtifact128(path, want, size)
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

func readRangeArtifact128(path, want string, size int64) ([]byte, error) {
	f, err := openRecording(path)
	if err != nil {
		return nil, errors.New("pinned range input unavailable")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, size+1))
	if err != nil || int64(len(raw)) != size || checksum114(raw) != want {
		return nil, errors.New("wrong pinned range input size or digest")
	}
	return raw, nil
}

func explicitHeaderRangePaths128(spec string) ([]string, error) {
	paths := strings.Split(spec, "|")
	if len(paths) != 10 {
		return nil, errors.New("explicit -g128-range-inputs requires ten paths")
	}
	for i, path := range paths {
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("pinned range input %d requires an absolute path", i+1)
		}
	}
	return paths, nil
}

func frozenHeaderRangeCLI128(t *testing.T) {
	paths, err := explicitHeaderRangePaths128(*headerRangeCLIInputs128)
	if err != nil {
		t.Fatal(err)
	}
	want := [...]struct {
		pin  string
		size int64
	}{
		{"48a5148802930bfc06fc1737099803d7810361eb5eb36b6fa6138f880144cd2c", 11136},
		{"2418c9f26fbb71bb91af550e37233a8c4602ecf73314d1f3fa5b1d363c66b8ef", 105},
		{"c6ab301025583795a54e2893388c7d50931eded4acb1b724b39512b76a6a9594", 105},
		{"07fd339a879f6e914042b86d205edeb8cadf569a4de3446043c649606103f1bc", 105},
		{"591797fcbc583872e536f13848bc35a55b6a4fa0b232333291073b32bd6812be", 105},
		{"7440686a022fbcff6186e5cff279aa28e33bf3c779e9503a84398aa0729a9760", 869},
		{"73649ffb4bea76cf7de205ff4f590f3f1b3ffa3a283b49dfb1b07fef989d52da", 9140},
		{"45a87ab34ac5aa8f18069ea0bd46fe21ab064a553de832f44402402a432fa8c3", 105},
		{"2107226a54a9342bcafc273f8ca2775baf301f7756ef257ec70d29df2ac709d5", 105},
		{"ff0573b47410780179d12e339849ac678c41027067d046595b524ab8646980bc", 641},
	}
	data, pins := make([][]byte, len(want)), make([]string, len(want))
	for i, v := range want {
		pins[i] = v.pin
		data[i] = checkedRangePin128(t, paths[i], v.pin, v.size)
	}
	t.Run("R23", func(t *testing.T) {
		expected := data[5]
		good := headerRangeArgs128(paths[:4], pins[:4])
		recoverOriginal := func(t *testing.T) []byte {
			t.Helper()
			code, out := compareHeaderProcess107(t, good...)
			if code != 0 || !bytes.Equal(out, expected) {
				t.Fatalf("R23 original did not match the pinned bytes: exit=%d bytes=%d", code, len(out))
			}
			verifyHeaderRangeCLI128(t, out, data[1:4])
			t.Logf("R23 original restored: exit=%d sha256=%s", code, checksum114(out))
			return out
		}
		out := recoverOriginal(t)
		t.Logf("G128_ARCHIVED_RESULT R23 %s", bytes.TrimSuffix(out, []byte{'\n'}))

		dir := t.TempDir()
		lf := filepath.Join(dir, "private-g128-appended-lf")
		bad := filepath.Join(dir, "private-g128-bad-window")
		missing := filepath.Join(dir, "private-g128-missing")
		withLF := append(bytes.Clone(data[0]), '\n')
		badData := []byte("private-g128-non-json")
		writePairTestFile123(t, lf, withLF)
		writePairTestFile123(t, bad, badData)
		const wrongMiddle = "candidate 2 (expected height 73867533): candidate height does not match the expected position"
		for _, c := range []struct {
			name, diagnostic string
			p, s             []string
		}{
			{"missing-middle", "candidate count does not match window header range: expected 3, got 2",
				[]string{paths[0], paths[1], paths[3]}, []string{pins[0], pins[1], pins[3]}},
			{"swapped-with-matching-pins", wrongMiddle,
				[]string{paths[0], paths[1], paths[3], paths[2]}, []string{pins[0], pins[1], pins[3], pins[2]}},
			{"replacement-single-source", wrongMiddle,
				[]string{paths[0], paths[1], paths[4], paths[3]}, []string{pins[0], pins[1], pins[4], pins[3]}},
			{"extra-single-source", "candidate count does not match window header range: expected 3, got 4", paths[:5], pins[:5]},
			{"swapped-candidate-pins", "candidate 2 SHA-256 mismatch", paths[:4], []string{pins[0], pins[1], pins[3], pins[2]}},
			{"appended-window-lf", "window SHA-256 mismatch", []string{lf, paths[1], paths[2], paths[3]}, pins[:4]},
			{"bad-window-unreadable-first", "cannot verify window for header range",
				[]string{bad, missing, paths[2], paths[3]}, []string{checksum114(badData), pins[1], pins[2], pins[3]}},
			{"wrong-middle-unreadable-last", wrongMiddle,
				[]string{paths[0], paths[1], paths[4], missing}, []string{pins[0], pins[1], pins[4], pins[3]}},
			{"unreadable-last", "candidate 3 (expected height 73867534): cannot read candidate header within the size limit",
				[]string{paths[0], paths[1], paths[2], missing}, pins[:4]},
		} {
			t.Run(c.name, func(t *testing.T) {
				code, body := compareHeaderProcess107(t, headerRangeArgs128(c.p, c.s)...)
				checkRangeError128(t, code, 1, body, c.diagnostic, append(append(slices.Clone(c.p), c.s...), "private-g128")...)
				recoverOriginal(t)
			})
		}
		t.Run("old-single-check-still-rejects-supplement", func(t *testing.T) {
			code, body := compareHeaderProcess107(t, "--replay-window", paths[0], "--compare-header", paths[2], "--expect-sha256", pins[0], pins[2])
			checkRangeError128(t, code, 1, body, "candidate height is not a window common point", paths[0], paths[2])
		})
	})
	t.Run("R03", func(t *testing.T) {
		good := headerRangeArgs128(paths[6:9], pins[6:9])
		code, out := compareHeaderProcess107(t, good...)
		if code != 0 || !bytes.Equal(out, data[9]) {
			t.Fatalf("R03 must match the frozen result: exit=%d bytes=%d", code, len(out))
		}
		verifyHeaderRangeCLI128(t, out, data[7:9])
		t.Logf("G128_ARCHIVED_RESULT R03 %s", bytes.TrimSuffix(out, []byte{'\n'}))
		orderedWrong := headerRangeArgs128([]string{paths[6], paths[8], paths[7]}, []string{pins[6], pins[8], pins[7]})
		code, bad := compareHeaderProcess107(t, orderedWrong...)
		checkRangeError128(t, code, 1, bad, "candidate 1 (expected height 73859599): candidate height does not match the expected position", paths[6])
		code, out = compareHeaderProcess107(t, good...)
		if code != 0 || !bytes.Equal(out, data[9]) {
			t.Fatal("R03 original did not recover byte-for-byte")
		}
		t.Logf("R03 original restored: exit=%d sha256=%s", code, checksum114(out))
	})
}

func TestWindowHeaderRangeCLI128(t *testing.T) {
	secret := "private-g128"
	s1, s2, s3 := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	ps, ds := []string{secret + "-w", secret + "-h1", secret + "-h2"}, []string{s1, s2, s3}
	valid := headerRangeArgs128(ps, ds)
	set := func(i int, value string) []string {
		m := slices.Clone(valid)
		m[i] = value
		return m
	}
	t.Run("usage", func(t *testing.T) {
		for _, c := range []struct {
			name string
			args []string
		}{
			{"missing-pin-flag", valid[:5]},
			{"missing-digest", valid[:8]},
			{"missing-header", headerRangeArgs128(ps[:2], ds[:2])},
			{"six-headers", headerRangeArgs128([]string{"w", "a", "b", "c", "d", "e", "f"}, []string{s1, s2, s3, strings.Repeat("d", 64), strings.Repeat("e", 64), strings.Repeat("f", 64), strings.Repeat("0", 64)})},
			{"repeated-path", set(4, "./"+ps[1])},
			{"window-reused-as-header", set(4, ps[0])},
			{"repeated-digest", set(8, s1)},
			{"uppercase", set(7, strings.ToUpper(s2))},
			{"nonhex", set(7, strings.Repeat("z", 64))},
			{"short-digest", set(6, s1[:63])},
			{"empty-window", set(1, "")},
			{"empty-header", set(3, "")},
			{"empty-digest", set(8, "")},
			{"unknown-argument", set(4, "--private-g128-unknown")},
			{"extra-position", append(slices.Clone(valid), "extra")},
			{"mixed-next", set(4, "--next-window")},
			{"mixed-block", set(4, "--compare-block")},
			{"mixed-live", append([]string{"--live"}, valid...)},
			{"repeated-codec", set(4, "--compare-header-range")},
			{"misplaced-digest-flag", []string{valid[0], valid[1], valid[2], valid[3], valid[5], valid[4], s1, s2, s3}},
		} {
			t.Run(c.name, func(t *testing.T) {
				var out bytes.Buffer
				code := runPairOffline123(t, c.args, &out)
				checkRangeError128(t, code, 2, out.Bytes(), "choose exactly one: "+windowHeaderRangeSyntax, secret, s1, s2, s3)
			})
		}
		t.Run("process-usage", func(t *testing.T) {
			code, out := compareHeaderProcess107(t, valid[:8]...)
			checkRangeError128(t, code, 2, out, "choose exactly one: "+windowHeaderRangeSyntax, secret, s1)
		})
	})
	for _, n := range []int{2, 5} {
		t.Run(fmt.Sprintf("synthetic-%d-headers", n), func(t *testing.T) {
			data := syntheticHeaderRangeCLI128(t, n)
			paths, pins := headerRangeTemp128(t, data)
			args := headerRangeArgs128(paths, pins)
			code, body := compareHeaderProcess107(t, args...)
			if code != 0 {
				t.Fatalf("synthetic range exit=%d", code)
			}
			verifyHeaderRangeCLI128(t, body, data[1:])
			for _, short := range []bool{true, false} {
				var out bytes.Buffer
				writes := 0
				writer := recordWriter64(func(p []byte) (int, error) {
					writes++
					if short {
						return out.Write(p[:len(p)/2])
					}
					return 0, io.ErrClosedPipe
				})
				if code := runPairOffline123(t, args, writer); code != 1 || writes != 1 || json.Valid(out.Bytes()) {
					t.Fatalf("failed/short output exit=%d writes=%d", code, writes)
				}
				if (short && !bytes.Equal(out.Bytes(), body[:len(body)/2])) || (!short && out.Len() != 0) {
					t.Fatal("failed writer received additional or different bytes")
				}
				out.Reset()
				if code := runPairOffline123(t, args, &out); code != 0 || !bytes.Equal(out.Bytes(), body) {
					t.Fatal("corrected writer did not restore CLI output byte-for-byte")
				}
			}
		})
	}
	t.Run("single-pass-and-first-error", testRangeReaders128)
	t.Run("explicit-flag-guards", func(t *testing.T) {
		if _, err := explicitHeaderRangePaths128(""); err == nil {
			t.Fatal("explicit empty acceptance argument did not fail")
		}
		dir := t.TempDir()
		missing := filepath.Join(dir, "missing")
		if _, err := readRangeArtifact128(missing, s1, 1); err == nil {
			t.Fatal("explicit missing archive did not fail")
		}
		other := filepath.Join(dir, "wrong")
		writePairTestFile123(t, other, []byte{42})
		if _, err := readRangeArtifact128(other, s2, 1); err == nil {
			t.Fatal("equal-size wrong archive was not rejected")
		}
	})
	explicit := false
	flag.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "g128-range-inputs" })
	if explicit {
		t.Run("frozen", frozenHeaderRangeCLI128)
	}
}

func testRangeReaders128(t *testing.T) {
	data := syntheticHeaderRangeCLI128(t, 3)
	paths, pins := headerRangeTemp128(t, data)
	parse := func(t *testing.T, inputPaths, inputPins []string) expectedHeaderRange {
		t.Helper()
		p, ok := parseExpectedHeaderRange(headerRangeArgs128(inputPaths, inputPins))
		if !ok {
			t.Fatal("valid range arguments did not parse")
		}
		return p
	}
	p := parse(t, paths, pins)
	t.Run("final-bytes-with-EOF", func(t *testing.T) {
		readers, counts := make([]io.Reader, len(data)), make([]*countedEOF114, len(data))
		for i, b := range data {
			counts[i] = &countedEOF114{left: b}
			readers[i] = counts[i]
		}
		out, err := p.replay(readers)
		if err != nil {
			t.Fatal(err)
		}
		verifyHeaderRangeCLI128(t, out, data[1:])
		for i, r := range counts {
			if r.bytes != len(data[i]) || r.eofs != 1 {
				t.Fatalf("input %d was not consumed just once through its last byte and EOF", i)
			}
		}
	})
	t.Run("lazy-open-and-terminal-close", func(t *testing.T) {
		r := &headerRangeRecording{bridgeRecording: bridgeRecording{path: paths[1]}}
		defer r.close()
		if r.file != nil {
			t.Fatal("candidate opened before the first read")
		}
		if n, err := r.Read(make([]byte, 1)); n != 1 || err != nil || r.file == nil {
			t.Fatal("candidate did not open on demand")
		}
		opened := r.file
		if _, err := io.ReadAll(r); err != nil || r.file != nil {
			t.Fatal("candidate did not close at EOF")
		}
		if _, err := opened.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatal("underlying recording file is still open")
		}
		if n, err := r.Read(make([]byte, 1)); n != 0 || err != io.EOF || r.file != nil {
			t.Fatal("read after EOF reopened the input")
		}
	})

	altered := append(bytes.Clone(data[0]), '\n')
	bad := []byte("private-g128-malformed")
	badPin := slices.Clone(pins)
	badPin[0] = checksum114(bad)
	badMiddlePaths, matchingMiddlePins := slices.Clone(paths), slices.Clone(pins)
	badMiddlePaths[2], badMiddlePaths[3] = paths[3], paths[2]
	matchingMiddlePins[2], matchingMiddlePins[3] = pins[3], pins[2]
	for _, c := range []struct {
		name, diagnostic string
		value            expectedHeaderRange
		prefix           []io.Reader
	}{
		{"window-pin-before-any-candidate", "window SHA-256 mismatch", p, []io.Reader{bytes.NewReader(altered)}},
		{"bad-window-before-any-candidate", "cannot verify window for header range",
			parse(t, paths, badPin), []io.Reader{bytes.NewReader(bad)}},
		{"wrong-count-before-any-candidate", "candidate count does not match window header range: expected 3, got 2",
			parse(t, paths[:3], pins[:3]), []io.Reader{bytes.NewReader(data[0])}},
		{"first-bad-middle", "candidate 2 (expected height 101): candidate height does not match the expected position",
			parse(t, badMiddlePaths, matchingMiddlePins), []io.Reader{bytes.NewReader(data[0]), bytes.NewReader(data[1]), bytes.NewReader(data[3])}},
		{"middle-pin-before-suffix", "candidate 2 SHA-256 mismatch", p,
			[]io.Reader{bytes.NewReader(data[0]), bytes.NewReader(data[1]), bytes.NewReader(append(bytes.Clone(data[2]), '\n'))}},
		{"middle-read-failure", "candidate 2 (expected height 101): cannot read candidate header within the size limit", p,
			[]io.Reader{bytes.NewReader(data[0]), bytes.NewReader(data[1]), io.MultiReader(bytes.NewReader(data[2]), readFunc114(func([]byte) (int, error) {
				return 0, errors.New("private-g128-reader-detail")
			}))}},
	} {
		t.Run(c.name, func(t *testing.T) {
			inputs := make([]io.Reader, len(c.value.digests))
			copy(inputs, c.prefix)
			for i := len(c.prefix); i < len(inputs); i++ {
				inputs[i] = readFunc114(func([]byte) (int, error) {
					t.Fatal("later candidate reader was touched after a prior rejection")
					return 0, io.ErrClosedPipe
				})
			}
			if out, err := c.value.replay(inputs); out != nil || err == nil || err.Error() != c.diagnostic || strings.Contains(err.Error(), "private-g128") {
				t.Fatalf("wrong first error / partial success: bytes=%d err=%v", len(out), err)
			}
			t.Logf("first error without any suffix reads: %s", c.diagnostic)
		})
	}
	t.Run("cap-wins-over-pin", func(t *testing.T) {
		large := &countedEOF114{left: make([]byte, (4<<10)+1)}
		never := readFunc114(func([]byte) (int, error) {
			t.Fatal("read past the first oversized header")
			return 0, io.ErrClosedPipe
		})
		out, err := p.replay([]io.Reader{bytes.NewReader(data[0]), large, never, never})
		const want = "candidate 1 (expected height 100): cannot read candidate header within the size limit"
		if out != nil || err == nil || err.Error() != want || large.bytes != (4<<10)+1 || large.eofs != 1 {
			t.Fatalf("oversize should outrank SHA mismatch: bytes=%d EOF=%d err=%v", large.bytes, large.eofs, err)
		}
	})
}
