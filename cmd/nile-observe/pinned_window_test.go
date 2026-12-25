package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/nileobserve"
)

func checksum114(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestExpectedWindowUsage114(t *testing.T) {
	const w, c = "private-g114-window", "private-g114-candidate"
	sum, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"empty-digest", []string{"--replay-window", w, "--expect-sha256", ""}},
		{"uppercase", []string{"--replay-window", w, "--expect-sha256", strings.ToUpper(sum)}},
		{"non-hex", []string{"--replay-window", w, "--expect-sha256", strings.Repeat("z", 64)}},
		{"too-short", []string{"--replay-window", w, "--expect-sha256", sum[:63]}},
		{"too-long", []string{"--replay-window", w, "--expect-sha256", sum + "a"}},
		{"no-window-sum", []string{"--replay-window", w, "--expect-sha256"}},
		{"extra-sum", []string{"--replay-window", w, "--expect-sha256", sum, other}},
		{"no-candidate-sum", []string{"--replay-window", w, "--compare-header", c, "--expect-sha256", sum}},
		{"no-window-sum-on-compare", []string{"--replay-window", w, "--compare-block", c, "--expect-sha256", "", other}},
		{"repeated-sum-for-two-files", []string{"--replay-window", w, "--compare-block", c, "--expect-sha256", sum, sum}},
		{"repeated-flag", []string{"--replay-window", w, "--expect-sha256", sum, "--expect-sha256", sum}},
		{"repeated-compare-pin", []string{"--replay-window", w, "--compare-header", c, "--expect-sha256", sum, "--expect-sha256", other}},
		{"wrong-flag-order", []string{"--replay-window", w, "--expect-sha256", sum, "--compare-header", c, other}},
		{"both-comparisons", []string{"--replay-window", w, "--compare-block", c, "--compare-header", c, "--expect-sha256", sum, other}},
		{"live", []string{"--live", "--expect-sha256", sum}},
		{"mixed-live-window", []string{"--replay-window", w, "--live", "--expect-sha256", sum}},
		{"record-bridge", []string{"--live", "--record-bridge", w, c, "--expect-sha256", sum, other}},
		{"six-read-replay", []string{"--replay", w, "--expect-sha256", sum}},
		{"gap", []string{"--replay", w, "--gap", c, "--expect-sha256", sum, other}},
		{"next", []string{"--replay", w, "--next", c, "--expect-sha256", sum, other}},
		{"bridge", []string{"--replay", w, "--next", c, "--bridge", "--expect-sha256", sum, other}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forbidden := func(context.Context) ([]byte, error) {
				t.Fatal("invalid digest syntax dispatched a live mode")
				return nil, nil
			}
			var out bytes.Buffer
			code := runWithWindow(tc.args, &out, forbiddenLive82(t), forbidden,
				func(ctx context.Context, _ string) ([]byte, error) { return forbidden(ctx) },
				func(ctx context.Context, _, _ string) ([]byte, error) { return forbidden(ctx) }, forbidden)
			msg := requireCLIError82(t, out.Bytes(), "")
			if code != 2 || !strings.HasPrefix(msg, "choose exactly one:") ||
				strings.Contains(msg, "private-g114") || strings.Contains(msg, sum) {
				t.Fatalf("invalid syntax got exit=%d, %s", code, out.Bytes())
			}
			t.Logf("exit=%d usage only", code)
		})
	}
}

func mustExpected114(t *testing.T, args ...string) expectedWindow {
	t.Helper()
	p, ok := parseExpectedWindow(args)
	if !ok {
		t.Fatal("test fixture must parse as a pinned window invocation")
	}
	return p
}

// This stream yields the last data with EOF and cannot be rewound. Its
// counters check that both bytes and EOF were consumed just once.
type countedEOF114 struct {
	left  []byte
	bytes int
	eofs  int
}

func (r *countedEOF114) Read(p []byte) (int, error) {
	n := copy(p, r.left)
	r.left = r.left[n:]
	r.bytes += n
	if len(r.left) == 0 {
		r.eofs++
		return n, io.EOF
	}
	return n, nil
}

type readFunc114 func([]byte) (int, error)

func (f readFunc114) Read(p []byte) (int, error) { return f(p) }

func TestExpectedWindowReaders114(t *testing.T) {
	window, bridge, wire, ref := cliEmptyBlock108(t)
	base := mustExpected114(t, "--replay-window", "window", "--compare-block", "block",
		"--expect-sha256", checksum114(window), checksum114(wire))
	t.Run("same-pass-bytes-including-final-EOF", func(t *testing.T) {
		w, c := &countedEOF114{left: window}, &countedEOF114{left: wire}
		got, err := base.replay(w, c)
		if err != nil || w.bytes != len(window) || c.bytes != len(wire) || w.eofs != 1 || c.eofs != 1 {
			t.Fatalf("expected EOF and byte count once per original: window=%+v candidate=%+v err=%v", w, c, err)
		}
		checkCLIEmptyBlock108(t, got, ref)
		t.Logf("single pass: window bytes=%d EOFs=%d; block bytes=%d EOFs=%d", w.bytes, w.eofs, c.bytes, c.eofs)
	})
	t.Run("window-mismatch-before-candidate", func(t *testing.T) {
		never := readFunc114(func([]byte) (int, error) {
			t.Fatal("candidate read before window was verified")
			return 0, nil
		})
		altered := append(bytes.Clone(window), '\n')
		got, err := base.replay(bytes.NewReader(altered), never)
		if got != nil || err == nil || err.Error() != "window SHA-256 mismatch" {
			t.Fatalf("window raw-byte mismatch was not terminal: %v", err)
		}
		got, err = nileobserve.ReplayWindow(bytes.NewReader(altered))
		if err != nil || !bytes.Equal(got, bridge) {
			t.Fatalf("old semantic replay changed: %v", err)
		}
	})
	t.Run("matching-digest-still-requires-valid-window", func(t *testing.T) {
		cut := window[:len(window)/2]
		p := mustExpected114(t, "--replay-window", "window", "--compare-block", "block",
			"--expect-sha256", checksum114(cut), checksum114(wire))
		got, err := p.replay(bytes.NewReader(cut), readFunc114(func([]byte) (int, error) {
			t.Fatal("candidate read despite invalid window structure")
			return 0, nil
		}))
		if got != nil || err == nil || !strings.Contains(err.Error(), "window recording:") || errors.Is(err, errExpectedSHA256) {
			t.Fatalf("matching digest hid truncated window, got %d bytes err=%v", len(got), err)
		}
	})
	t.Run("candidate-truncation", func(t *testing.T) {
		cut := wire[:len(wire)-1]
		got, err := base.replay(bytes.NewReader(window), bytes.NewReader(cut))
		if got != nil || err == nil || err.Error() != "candidate SHA-256 mismatch" {
			t.Fatalf("truncated candidate should mismatch original digest: %v", err)
		}
		p := mustExpected114(t, "--replay-window", "window", "--compare-block", "block",
			"--expect-sha256", checksum114(window), checksum114(cut))
		got, err = p.replay(bytes.NewReader(window), bytes.NewReader(cut))
		if got != nil || err == nil || err.Error() != "invalid canonical core.Block" {
			t.Fatalf("correct digest must not make a truncated block valid: %v", err)
		}
	})
	t.Run("read-errors-are-not-digest-errors", func(t *testing.T) {
		fault := readFunc114(func([]byte) (int, error) { return 0, errors.New("private-g114-reader-detail") })
		never := readFunc114(func([]byte) (int, error) {
			t.Fatal("candidate read after window I/O failure")
			return 0, nil
		})
		got, err := base.replay(io.MultiReader(bytes.NewReader(window[:9]), fault), never)
		if got != nil || err == nil || err.Error() != "window recording: input read failed" {
			t.Fatalf("window I/O error was not preserved and redacted: %v", err)
		}
		got, err = base.replay(bytes.NewReader(window), io.MultiReader(bytes.NewReader(wire[:9]), fault))
		if got != nil || err == nil || err.Error() != "candidate block: input read failed" {
			t.Fatalf("candidate I/O error was not preserved and redacted: %v", err)
		}
	})
	for _, bound := range []struct {
		name string
		cap  int
		want string
	}{
		{"window", 4 << 20, "input exceeds size limit"},
		{"header", 4 << 10, "candidate header: input exceeds size limit"},
		{"block", 2_001_000, "candidate block: input exceeds size limit"},
	} {
		t.Run(bound.name+"-old-limit", func(t *testing.T) {
			big := &countedEOF114{left: make([]byte, bound.cap+1)}
			var out []byte
			var err error
			switch bound.name {
			case "window":
				p := mustExpected114(t, "--replay-window", "window", "--expect-sha256", checksum114(window))
				out, err = p.replay(big, nil)
			case "header":
				p := mustExpected114(t, "--replay-window", "window", "--compare-header", "header",
					"--expect-sha256", checksum114(window), checksum114(wire))
				out, err = p.replay(bytes.NewReader(window), big)
			default:
				out, err = base.replay(bytes.NewReader(window), big)
			}
			if out != nil || err == nil || err.Error() != bound.want || big.bytes != bound.cap+1 || big.eofs != 1 {
				t.Fatalf("old %s cap changed: bytes=%d EOFs=%d err=%v", bound.name, big.bytes, big.eofs, err)
			}
			t.Logf("old %s size error at %d bytes", bound.name, big.bytes)
		})
	}
}

func TestExpectedWindowArchives114(t *testing.T) {
	if *headerInputs107 == "" || *emptyBodies108 == "" {
		t.Skip("pinned R03/R04 acceptance requires -g107-r03-inputs and -g108-r04-bodies")
	}
	p := strings.Split(*headerInputs107, "|")
	negative := strings.Split(*emptyBodies108, "|")
	if len(p) != 6 || len(negative) != 2 {
		t.Fatal("expected the pinned R03 and R04 files in their original order")
	}
	const wSHA = "73649ffb4bea76cf7de205ff4f590f3f1b3ffa3a283b49dfb1b07fef989d52da"
	w := readHeaderInput107(t, p[0], wSHA, 9140)
	expected := readHeaderInput107(t, p[1], "563452d09d5617d8174ea3d825774127acc61d543dc487040cdfc83633372f76", 1787)
	refs := bridgeHeaders107(t, expected, 2)
	t.Run("R03-window", func(t *testing.T) {
		status, got := compareHeaderProcess107(t, "--replay-window", p[0], "--expect-sha256", wSHA)
		if status != 0 || !bytes.Equal(got, expected) {
			t.Fatalf("pinned original window did not match the independent bridge: exit=%d", status)
		}
		t.Logf("bridge=%d bytes exact, sha256=%s", len(got), checksum114(got))
	})
	t.Run("R03-append-LF-in-memory", func(t *testing.T) {
		copyWithLF := append(bytes.Clone(w), '\n')
		if checksum114(copyWithLF) != "101fb79180cb14a73ed696433bd2ec42e17fbf9c3e680c48e7b3c8bca1d49bed" {
			t.Fatal("R03 control bytes differ from the frozen expectation")
		}
		pin := mustExpected114(t, "--replay-window", p[0], "--expect-sha256", wSHA)
		got, err := pin.replay(bytes.NewReader(copyWithLF), nil)
		if got != nil || err == nil || err.Error() != "window SHA-256 mismatch" {
			t.Fatalf("R03 with only LF appended was not refused: %v", err)
		}
		if got, err := nileobserve.ReplayWindow(bytes.NewReader(copyWithLF)); err != nil || !bytes.Equal(got, expected) {
			t.Fatalf("LF should not change the unpinned bridge: %v", err)
		}
		if got, err := pin.replay(bytes.NewReader(w), nil); err != nil || !bytes.Equal(got, expected) {
			t.Fatalf("same-process original did not recover: %v", err)
		}
		t.Log("only an appended LF: original pin refuses, legacy unpinned bridge unchanged, original restored")
	})
	for i, tc := range []struct {
		point   string
		hdrSHA  string
		bodySHA string
	}{
		{"before", "45a87ab34ac5aa8f18069ea0bd46fe21ab064a553de832f44402402a432fa8c3",
			"94f77f64f8a01d65e2a09459153981d8c0b7fdc118402f3656df7e600a03622f"},
		{"after", "2107226a54a9342bcafc273f8ca2775baf301f7756ef257ec70d29df2ac709d5",
			"7c641be819258f0611150d3666a7037f353e2c8ffa40013d42958283039f56d6"},
	} {
		t.Run("R03-header-"+tc.point, func(t *testing.T) {
			readHeaderInput107(t, p[i+2], tc.hdrSHA, 105)
			args := []string{"--replay-window", p[0], "--compare-header", p[i+2]}
			status, old := compareHeaderProcess107(t, args...)
			if status != 0 {
				t.Fatalf("legacy matching header exit=%d", status)
			}
			status, got := compareHeaderProcess107(t, append(args, "--expect-sha256", wSHA, tc.hdrSHA)...)
			if status != 0 || !bytes.Equal(got, old) {
				t.Fatalf("pinned header changed the matching result, exit=%d", status)
			}
			checkCLIHeader107(t, got, tc.point, refs[i])
			status, got = compareHeaderProcess107(t, append(args, "--expect-sha256", tc.hdrSHA, wSHA)...)
			if status != 1 {
				t.Fatalf("swapped expected sums exit=%d", status)
			}
			requireCLIError82(t, got, "window SHA-256 mismatch")
		})
		t.Run("R04-empty-body-"+tc.point, func(t *testing.T) {
			readHeaderInput107(t, negative[i], tc.bodySHA, 109)
			status, got := compareHeaderProcess107(t, "--replay-window", p[0], "--compare-block", negative[i],
				"--expect-sha256", wSHA, tc.bodySHA)
			if status != 1 {
				t.Fatalf("correct raw digest must not approve a wrong transaction root, exit=%d", status)
			}
			requireCLIError82(t, got, "candidate block transaction root does not match the recorded header")
		})
	}
}

func TestExpectedWindowBlockAndRecovery114(t *testing.T) {
	window, wire, ref, _ := cliTxWindow109(t, [][2]byte{{1, 1}, {2, 1}, {3, 1}})
	dir := t.TempDir()
	wpath := filepath.Join(dir, "private-g114-window.json")
	bpath := filepath.Join(dir, "private-g114-block.pb")
	for path, data := range map[string][]byte{wpath: window, bpath: wire} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"--replay-window", wpath, "--compare-block", bpath}
	var old bytes.Buffer
	if code := runOffline65(t, args, &old); code != 0 || !bytes.Contains(old.Bytes(), []byte(ref.ID)) {
		t.Fatalf("synthetic legacy block should pass: exit=%d", code)
	}
	var out bytes.Buffer
	wSHA, cSHA := checksum114(window), checksum114(wire)
	if code := runOffline65(t, append(args, "--expect-sha256", wSHA, checksum114([]byte("not the candidate"))), &out); code != 1 {
		t.Fatalf("synthetic wrong candidate digest exit=%d", code)
	}
	requireCLIError82(t, out.Bytes(), "candidate SHA-256 mismatch")
	out.Reset()
	// Use a missing candidate path to exercise the real lazy file open.
	missing := []string{"--replay-window", wpath, "--compare-block", filepath.Join(dir, "private-missing-block")}
	if code := runOffline65(t, append(missing, "--expect-sha256", cSHA, wSHA), &out); code != 1 {
		t.Fatalf("synthetic wrong window digest exit=%d", code)
	}
	requireCLIError82(t, out.Bytes(), "window SHA-256 mismatch")
	out.Reset()
	if code := runOffline65(t, append(missing, "--expect-sha256", wSHA, cSHA), &out); code != 1 {
		t.Fatalf("candidate file read error exit=%d", code)
	}
	requireCLIError82(t, out.Bytes(), "candidate block: input read failed")

	pinned := append(args, "--expect-sha256", wSHA, cSHA)
	for _, short := range []bool{false, true} {
		out.Reset()
		writes := 0
		writer := recordWriter64(func(p []byte) (int, error) {
			writes++
			if short {
				return out.Write(p[:len(p)/2])
			}
			return 0, io.ErrClosedPipe
		})
		if code := runOffline65(t, pinned, writer); code != 1 || writes != 1 || strings.HasSuffix(out.String(), "}\n") {
			t.Fatalf("writing a pinned result should fail without a second output: exit=%d writes=%d", code, writes)
		}
		t.Logf("writer short=%t exit=1 writes=%d partial bytes=%d", short, writes, out.Len())
	}
	out.Reset()
	if code := runOffline65(t, pinned, &out); code != 0 || !bytes.Equal(out.Bytes(), old.Bytes()) {
		t.Fatalf("synthetic original and full writer did not recover unchanged: exit=%d", code)
	}
	t.Log("ordered whole synthetic block with 3 transactions: original output restored in same process")
}
