package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/nileobserve"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

var pairInputs123 = flag.String("g123-pair-inputs", "", "pinned earlier window|later window|expected pair output")

func pairArgs123(a, b, aSHA, bSHA string) []string {
	return []string{"--replay-window", a, "--next-window", b, "--expect-sha256", aSHA, bSHA}
}

func pairJSON123(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Synthesize a later window from the existing two-link fixture, without
// using archive paths or a transport. Re-derive its single-window proof.
func syntheticPair123(t *testing.T) ([]byte, []byte) {
	t.Helper()
	_, earlier, proof := replayWindowCLI105(t)
	oldEnd := bridgeHeaders107(t, proof, 3)[2]
	var window map[string]json.RawMessage
	if err := json.Unmarshal(earlier, &window); err != nil {
		t.Fatal(err)
	}
	parent, err := hex.DecodeString(oldEnd.ID)
	if err != nil {
		t.Fatal(err)
	}
	h := &core.BlockHeaderRaw{
		Number: oldEnd.Height + 1, Timestamp: oldEnd.TimestampMS + 3000, Version: 41, ParentHash: parent,
		TxTrieRoot: bytes.Repeat([]byte{0x53}, 32), WitnessAddress: append([]byte{0x41}, make([]byte, 20)...),
	}
	newHeader, _ := cliHeader99(t, h)
	shift := func(change time.Duration, replacement []byte) json.RawMessage {
		t.Helper()
		var recording map[string]json.RawMessage
		if err := json.Unmarshal(window["later_recording"], &recording); err != nil {
			t.Fatal(err)
		}
		move := func(m map[string]json.RawMessage, key string) {
			t.Helper()
			var at time.Time
			if err := json.Unmarshal(m[key], &at); err != nil {
				t.Fatal(err)
			}
			m[key] = pairJSON123(t, at.Add(change))
		}
		move(recording, "started_at")
		move(recording, "finished_at")
		var rows []map[string]json.RawMessage
		if err := json.Unmarshal(recording["reads"], &rows); err != nil || len(rows) != 6 {
			t.Fatal("wrong synthetic six-read fixture")
		}
		for i, row := range rows {
			move(row, "received_at")
			if replacement != nil {
				switch i {
				case 1, 3:
					row["response"] = replacement
				case 4, 5:
					row["response"] = replacement
					row["request"] = pairJSON123(t, "/walletsolidity/getblockbynum?num=103")
				}
			}
		}
		recording["reads"] = pairJSON123(t, rows)
		return pairJSON123(t, recording)
	}
	a, b := shift(4*time.Second, nil), shift(5*time.Second, newHeader)
	proof, err = nileobserve.ReplayBridge(bytes.NewReader(a), bytes.NewReader(b), nil)
	if err != nil {
		t.Fatal(err)
	}
	window["earlier_recording"], window["later_recording"] = a, b
	window["supplements"] = json.RawMessage("[]")
	window["verification"] = proof
	return earlier, pairJSON123(t, window)
}

func runPairOffline123(t *testing.T, args []string, out io.Writer) int {
	t.Helper()
	forbid := forbiddenRecord82(t)
	return runWithWindow(args, out, forbiddenLive82(t), forbid,
		func(ctx context.Context, _ string) ([]byte, error) { return forbid(ctx) },
		func(ctx context.Context, _, _ string) ([]byte, error) { return forbid(ctx) }, forbid)
}

func checkRealPair123(t *testing.T, out []byte) {
	t.Helper()
	type interval struct{ First, Last, Count int64 }
	var p struct {
		Schema  string
		Mode    string
		Network string
		Scope   string
		Ready   *bool
		Common  struct {
			Before, After cliHeaderRef107
			Delta         int64 `json:"height_delta"`
		}
		Sources []struct {
			Delta int64 `json:"height_delta"`
		}
		Gap struct {
			Missing      []interval `json:"missing_dual_source_ranges"`
			MissingCount int64      `json:"missing_dual_source_count"`
			Single       []int64    `json:"single_source_heights"`
			Unseen       []interval `json:"unseen_ranges"`
			UnseenCount  int64      `json:"unseen_count"`
		}
	}
	if json.Unmarshal(out, &p) != nil || p.Schema != "gotron.nile.window_pair.v1" || p.Mode != "replay-window-pair" ||
		p.Network != "nile" || p.Scope != "external_headers_only" || p.Ready == nil || *p.Ready ||
		p.Common.Before.Height != 73858768 || p.Common.After.Height != 73859599 || p.Common.Delta != 831 ||
		len(p.Sources) != 2 || p.Sources[0].Delta != 831 || p.Sources[1].Delta != 831 ||
		p.Gap.MissingCount != 830 || p.Gap.UnseenCount != 829 ||
		!reflect.DeepEqual(p.Gap.Missing, []interval{{73858769, 73859598, 830}}) ||
		!reflect.DeepEqual(p.Gap.Unseen, []interval{{73858769, 73858769, 1}, {73858771, 73859598, 828}}) ||
		!slices.Equal(p.Gap.Single, []int64{73858770}) {
		t.Fatal("actual CLI output does not give the pinned boundary and independently expected gap counts")
	}
}

func writePairTestFile123(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func frozenPairCLI123(t *testing.T) {
	t.Helper()
	paths := strings.Split(*pairInputs123, "|")
	if len(paths) != 3 || slices.Contains(paths, "") {
		t.Fatal("expected EARLIER_WINDOW|LATER_WINDOW|PAIR_OUTPUT")
	}
	const aSHA = "485d80905f73ee57dcafc9770d2ef8b723b478308947d5ccebd1f527ce927427"
	const bSHA = "73649ffb4bea76cf7de205ff4f590f3f1b3ffa3a283b49dfb1b07fef989d52da"
	const outSHA = "6757eaeb57f1d4f0892ae3655bffad055c1901baf73e398a6bf3c45170ebe26f"
	readHeaderInput107(t, paths[0], aSHA, 11139)
	later := readHeaderInput107(t, paths[1], bSHA, 9140)
	expected := readHeaderInput107(t, paths[2], outSHA, 2069)
	good := pairArgs123(paths[0], paths[1], aSHA, bSHA)
	code, actual := compareHeaderProcess107(t, good...)
	if code != 0 || !bytes.Equal(actual, expected) || actual[len(actual)-1] != '\n' {
		t.Fatalf("pinned pair must return the exact frozen output: exit=%d bytes=%d", code, len(actual))
	}
	checkRealPair123(t, actual)
	t.Logf("G123_ARCHIVED_RESULT %s", bytes.TrimSuffix(actual, []byte{'\n'}))
	dir := t.TempDir()
	withLF := filepath.Join(dir, "private-g123-later-with-lf.json")
	mutated := append(bytes.Clone(later), '\n')
	writePairTestFile123(t, withLF, mutated)
	bad := filepath.Join(dir, "private-g123-bad-earlier.json")
	invalid := []byte("private-g123-non-json")
	writePairTestFile123(t, bad, invalid)
	for _, c := range []struct {
		name       string
		args       []string
		diagnostic string
	}{
		{"reversed-with-matching-digests", pairArgs123(paths[1], paths[0], bSHA, aSHA), "later window must start after the complete earlier window finished"},
		{"swapped-digests", pairArgs123(paths[0], paths[1], bSHA, aSHA), "earlier window SHA-256 mismatch"},
		{"later-raw-lf", pairArgs123(paths[0], withLF, aSHA, bSHA), "later window SHA-256 mismatch"},
		{"bad-earlier-and-missing-later", pairArgs123(bad, filepath.Join(dir, "private-g123-missing"), checksum114(invalid), bSHA),
			"earlier window: window recording: expected JSON object"},
	} {
		t.Run(c.name, func(t *testing.T) {
			exit, body := compareHeaderProcess107(t, c.args...)
			requireCLIError82(t, body, c.diagnostic)
			if exit != 1 {
				t.Fatalf("archive counterexample exit=%d", exit)
			}
			if exit, body = compareHeaderProcess107(t, good...); exit != 0 || !bytes.Equal(body, expected) {
				t.Fatalf("original pair not restored after failure: exit=%d bytes=%d", exit, len(body))
			}
			t.Logf("archive error exit=1; original exit=0 restored SHA-256=%s", checksum114(body))
		})
	}
}

func TestWindowPairCLI123(t *testing.T) {
	supplied := false
	flag.Visit(func(f *flag.Flag) { supplied = supplied || f.Name == "g123-pair-inputs" })
	if supplied {
		t.Run("frozen-R01-R03", frozenPairCLI123)
	}
	const a, b = "private-g123-earlier", "private-g123-later"
	sum, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	valid := pairArgs123(a, b, sum, other)
	for _, c := range []struct {
		name string
		args []string
	}{
		{"missing-pin-flag", valid[:4]},
		{"one-pin", valid[:6]},
		{"duplicate-pin", pairArgs123(a, b, sum, sum)},
		{"uppercase-pin", pairArgs123(a, b, strings.ToUpper(sum), other)},
		{"short-pin", pairArgs123(a, b, sum[:63], other)},
		{"bad-hex-pin", pairArgs123(a, b, sum, strings.Repeat("g", 64))},
		{"empty-first-path", pairArgs123("", b, sum, other)},
		{"flag-as-later", pairArgs123(a, "--live", sum, other)},
		{"duplicate-next-window", append(pairArgs123(a, b, sum, other), "--next-window", b)},
		{"duplicate-pin-flag", append(pairArgs123(a, b, sum, other), "--expect-sha256", sum)},
		{"mixed-live", append([]string{"--live"}, valid...)},
		{"mixed-six-read-next", []string{"--replay-window", a, "--next", b, "--expect-sha256", sum, other}},
		{"mixed-bridge", append(pairArgs123(a, b, sum, other), "--bridge")},
		{"mixed-candidate", append(pairArgs123(a, b, sum, other), "--compare-header", b)},
		{"extra-file", append(pairArgs123(a, b, sum, other), "extra")},
	} {
		t.Run("usage/"+c.name, func(t *testing.T) {
			var out bytes.Buffer
			code := runPairOffline123(t, c.args, &out)
			msg := requireCLIError82(t, out.Bytes(), "")
			if code != 2 || !strings.HasPrefix(msg, "choose exactly one:") || strings.Contains(msg, "private-g123") ||
				strings.Contains(msg, sum) || strings.Contains(msg, other) {
				t.Fatalf("syntax rejection must precede file reads or live dispatch: exit=%d", code)
			}
			t.Log("exit=2 redacted usage only; no live dispatcher")
		})
	}
	t.Run("help", func(t *testing.T) {
		code, body := observeHelpMain110(t, "--help")
		if code != 0 {
			t.Fatalf("help exit=%d", code)
		}
		requireHelp110(t, body)
		if !bytes.Contains(body, []byte("--next-window LATER_WINDOW --expect-sha256 EARLIER_SHA LATER_SHA")) ||
			!bytes.Contains(body, []byte("A parent reference is not a complete observed head")) {
			t.Fatal("missing offline pair syntax or evidence boundary")
		}
	})
	earlier, later := syntheticPair123(t)
	want, err := nileobserve.ReplayWindowPair(bytes.NewReader(earlier), bytes.NewReader(later))
	if err != nil || len(want) == 0 {
		t.Fatalf("independently prepared synthetic windows must replay: %v", err)
	}
	d := t.TempDir()
	pathA, pathB := filepath.Join(d, a), filepath.Join(d, b)
	writePairTestFile123(t, pathA, earlier)
	writePairTestFile123(t, pathB, later)
	use := pairArgs123(pathA, pathB, checksum114(earlier), checksum114(later))
	t.Run("synthetic-main", func(t *testing.T) {
		status, body := compareHeaderProcess107(t, use...)
		if status != 0 || !bytes.Equal(body, want) {
			t.Fatalf("synthetic main result differs from library: exit=%d bytes=%d", status, len(body))
		}
	})
	t.Run("same-pass-EOF-and-size-priority", func(t *testing.T) {
		p := mustExpected114(t, use...)
		left, right := &countedEOF114{left: earlier}, &countedEOF114{left: later}
		result, err := p.replay(left, right)
		if err != nil || !bytes.Equal(result, want) || left.bytes != len(earlier) || right.bytes != len(later) || left.eofs != 1 || right.eofs != 1 {
			t.Fatalf("expected one bounded read per input including final EOF: %v", err)
		}
		left, right = &countedEOF114{left: earlier}, &countedEOF114{left: make([]byte, (4<<20)+1)}
		result, err = p.replay(left, right)
		if result != nil || err == nil || err.Error() != "later window: input exceeds size limit" || right.bytes != (4<<20)+1 {
			t.Fatalf("size limit must win over digest mismatch: %v", err)
		}
		t.Log("one EOF per valid reader; cap+1 later input rejected for size")
	})
	t.Run("bad-earlier-leaves-existing-later-unopened", func(t *testing.T) {
		bad := []byte("not a JSON window")
		p := mustExpected114(t, pairArgs123(pathA, pathB, checksum114(bad), checksum114(later))...)
		next := &bridgeRecording{path: pathB}
		result, err := p.replay(bytes.NewReader(bad), next)
		if next.file != nil {
			_ = next.file.Close()
			t.Fatal("invalid earlier window opened the later file")
		}
		if result != nil || err == nil || err.Error() != "earlier window: window recording: expected JSON object" {
			t.Fatalf("unexpected earlier-window error: %v", err)
		}
		t.Log("bad earlier window leaves later file unopened")
	})
	for _, c := range []struct {
		name  string
		short bool
	}{
		{"write-error", false}, {"short-write", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			writes := 0
			fail := recordWriter64(func(p []byte) (int, error) {
				writes++
				if c.short {
					return out.Write(p[:len(p)/2])
				}
				return 0, io.ErrClosedPipe
			})
			code := runPairOffline123(t, use, fail)
			if code != 1 || writes != 1 || (!c.short && out.Len() != 0) || (c.short && !bytes.Equal(out.Bytes(), want[:len(want)/2])) {
				t.Fatalf("output failure must exit 1 without another document: code=%d writes=%d bytes=%d", code, writes, out.Len())
			}
			t.Logf("synthetic writer exit=%d calls=%d bytes=%d", code, writes, out.Len())
			out.Reset()
			if code := runPairOffline123(t, use, &out); code != 0 || !bytes.Equal(out.Bytes(), want) {
				t.Fatalf("same-process synthetic recovery failed: exit=%d bytes=%d", code, out.Len())
			}
			t.Log("synthetic restored byte-for-byte; exit=0")
		})
	}
}
