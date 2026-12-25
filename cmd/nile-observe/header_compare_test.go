package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

type cliHeaderRef107 struct {
	Height      int64  `json:"height"`
	ID          string `json:"id"`
	Parent      string `json:"parent"`
	TimestampMS int64  `json:"timestamp_ms"`
}

func checkCLIHeader107(t *testing.T, data []byte, point string, header cliHeaderRef107) {
	t.Helper()
	var got struct {
		Schema          string          `json:"schema"`
		Mode            string          `json:"mode"`
		Network         string          `json:"network"`
		Scope           string          `json:"scope"`
		Ready           *bool           `json:"ready"`
		CommonPoint     string          `json:"common_point"`
		Header          cliHeaderRef107 `json:"header"`
		HistoricalMatch bool            `json:"historical_match"`
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &got) != nil || json.Unmarshal(data, &fields) != nil || len(fields) != 8 ||
		got.Schema != "gotron.nile.window_header_comparison.v1" || got.Mode != "compare-window-header" ||
		got.Network != "nile" || got.Scope != "external_headers_only" || got.Ready == nil || *got.Ready ||
		!got.HistoricalMatch || got.CommonPoint != point || got.Header != header ||
		len(data) == 0 || data[len(data)-1] != '\n' {
		t.Fatalf("wrong CLI comparison: %s", data)
	}
	t.Logf("comparison response: %s", data)
}

func bridgeHeaders107(t *testing.T, data []byte, count int) []cliHeaderRef107 {
	t.Helper()
	var proof struct {
		Headers []cliHeaderRef107 `json:"headers"`
	}
	if json.Unmarshal(data, &proof) != nil || len(proof.Headers) != count {
		t.Fatal("bad independent bridge fixture")
	}
	return proof.Headers
}

func TestCompareHeaderCLIUsage107(t *testing.T) {
	const w, h = "private-g107-missing-window", "private-g107-missing-header"
	for _, c := range []struct {
		name string
		args []string
	}{
		{"no-window", []string{"--compare-header", h}},
		{"no-candidate", []string{"--replay-window", w, "--compare-header"}},
		{"empty-candidate", []string{"--replay-window", w, "--compare-header", ""}},
		{"empty-window", []string{"--replay-window", "", "--compare-header", h}},
		{"candidate-as-flag", []string{"--replay-window", w, "--compare-header", "--live"}},
		{"window-as-flag", []string{"--replay-window", "--live", "--compare-header", h}},
		{"wrong-order", []string{"--compare-header", h, "--replay-window", w}},
		{"duplicate", []string{"--replay-window", w, "--compare-header", h, "--compare-header", h}},
		{"extra-file", []string{"--replay-window", w, "--compare-header", h, h}},
		{"mixed-live", []string{"--live", "--replay-window", w, "--compare-header", h}},
		{"mixed-replay", []string{"--replay", w, "--compare-header", h}},
		{"mixed-next", []string{"--replay-window", w, "--next", w, "--compare-header", h}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			code := runOffline65(t, c.args, &out)
			err := requireCLIError82(t, out.Bytes(), "")
			if code != 2 || !strings.Contains(err, "--compare-header <header-file>") || strings.Contains(err, "private-g107") {
				t.Fatalf("want usage rejection before any open, got exit=%d err=%s", code, err)
			}
			t.Logf("exit=%d usage only, both paths unavailable", code)
		})
	}
}

func TestCompareHeaderCLIOutputAndRecovery107(t *testing.T) {
	w, window, proof := replayWindowCLI105(t)
	ref := bridgeHeaders107(t, proof, 3)[0]
	put := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	h := filepath.Join(filepath.Dir(w), "candidate.pb")
	parent, err := hex.DecodeString(ref.Parent)
	if err != nil {
		t.Fatal(err)
	}
	candidate := &core.BlockHeaderRaw{Number: ref.Height, Timestamp: ref.TimestampMS, ParentHash: parent,
		TxTrieRoot: bytes.Repeat([]byte{1}, 32), WitnessAddress: append([]byte{0x41}, make([]byte, 20)...), Version: 41}
	wire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(candidate)
	if err != nil {
		t.Fatal(err)
	}
	_, id := cliHeader99(t, candidate)
	if hex.EncodeToString(id) != ref.ID {
		t.Fatal("candidate does not independently reproduce the old bridge endpoint")
	}
	args := []string{"--replay-window", w, "--compare-header", h}
	for _, c := range []struct {
		name string
		want string
	}{
		{"missing-window", "replay requires a readable regular recording"},
		{"not-regular-header", "candidate header: input read failed"},
		{"missing-header", "candidate header: input read failed"},
		{"invalid-window-before-open", "window recording: expected JSON object"},
		{"invalid-header", "invalid canonical BlockHeaderRaw"},
		{"oversized-header", "candidate header: input exceeds size limit"},
		{"write-error", ""},
		{"short-write", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			put(w, window)
			put(h, wire)
			use := append([]string(nil), args...)
			missing := filepath.Join(filepath.Dir(w), "private-g107-missing")
			switch c.name {
			case "missing-window":
				use[1] = missing
			case "not-regular-header":
				use[3] = filepath.Dir(w)
			case "missing-header":
				use[3] = missing
			case "invalid-window-before-open":
				put(w, []byte("private-g107 bad window"))
				use[3] = missing
			case "invalid-header":
				put(h, []byte("private-g107 invalid wire"))
			case "oversized-header":
				put(h, make([]byte, (4<<10)+1))
			}
			var out bytes.Buffer
			writes := 0
			writer := recordWriter64(func(data []byte) (int, error) {
				writes++
				switch c.name {
				case "write-error":
					return 0, io.ErrClosedPipe
				case "short-write":
					return out.Write(data[:len(data)/2])
				default:
					return out.Write(data)
				}
			})
			if code := runOffline65(t, use, writer); code != 1 || writes != 1 {
				t.Fatalf("failure should exit 1 without a second write: exit=%d writes=%d", code, writes)
			}
			if c.want != "" {
				msg := requireCLIError82(t, out.Bytes(), c.want)
				if strings.Contains(msg, "private-g107") {
					t.Fatalf("private path or contents escaped: %q", msg)
				}
			} else if json.Valid(out.Bytes()) {
				t.Fatal("failed write published a complete result")
			}

			put(w, window)
			put(h, wire)
			out.Reset()
			if status := runOffline65(t, args, &out); status != 0 {
				t.Fatalf("restore failed: exit=%d %s", status, out.Bytes())
			}
			checkCLIHeader107(t, out.Bytes(), "before", ref)
			out.Reset()
			if status := runOffline65(t, args[:2], &out); status != 0 || !bytes.Equal(out.Bytes(), proof) {
				t.Fatalf("old replay-window changed: exit=%d %s", status, out.Bytes())
			}
			t.Log("failure exit=1, restored comparison and old replay exit=0")
		})
	}
}

var headerInputs107 = flag.String("g107-r03-inputs", "", "pipe-separated R03 window, independent bridge, and four pinned raw header files")

func readHeaderInput107(t *testing.T, path, hash string, size int) []byte {
	t.Helper()
	f, err := openRecording(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(size+1)))
	if err != nil || len(b) != size || fmt.Sprintf("%x", sha256.Sum256(b)) != hash {
		t.Fatal("wrong pinned R03 file")
	}
	return b
}

func compareHeaderProcess107(t *testing.T, args ...string) (int, []byte) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Use the already built test binary to call production main, exercising
	// its actual os.Exit codes without another command build or live mode.
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, append([]string{"-test.run=^TestCompareHeaderPinnedCLI107$", "--", "g107-main"}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil || stderr.Len() != 0 {
		t.Fatalf("CLI did not finish cleanly: %v; stderr=%s", err, stderr.Bytes())
	}
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		code = exit.ExitCode()
	}
	t.Logf("production main exit=%d stdout=%s", code, out)
	return code, out
}

func TestCompareHeaderPinnedCLI107(t *testing.T) {
	if args := flag.Args(); len(args) > 0 && args[0] == "g107-main" {
		if len(args) < 2 || args[1] != "--replay-window" {
			t.Fatal("CLI test child only permits offline window replay")
		}
		os.Args = append(os.Args[:1], args[1:]...)
		main()
		t.Fatal("main should exit")
	}
	supplied := false
	flag.Visit(func(f *flag.Flag) { supplied = supplied || f.Name == "g107-r03-inputs" })
	if !supplied {
		t.Skip("R03 archival CLI acceptance requires explicit -g107-r03-inputs")
	}
	inputs := strings.Split(*headerInputs107, "|")
	if len(inputs) != 6 {
		t.Fatal("expected R03 window, bridge and four raw header inputs")
	}
	readHeaderInput107(t, inputs[0], "73649ffb4bea76cf7de205ff4f590f3f1b3ffa3a283b49dfb1b07fef989d52da", 9140)
	bridge := readHeaderInput107(t, inputs[1], "563452d09d5617d8174ea3d825774127acc61d543dc487040cdfc83633372f76", 1787)
	refs := bridgeHeaders107(t, bridge, 2)
	if refs[0].Height != 73859599 || refs[1].Height != 73859600 || refs[1].Parent != refs[0].ID {
		t.Fatal("wrong independently pinned common points")
	}
	for i, c := range []struct {
		height int64
		sha    string
		point  string
	}{
		{73859599, "45a87ab34ac5aa8f18069ea0bd46fe21ab064a553de832f44402402a432fa8c3", "before"},
		{73859600, "2107226a54a9342bcafc273f8ca2775baf301f7756ef257ec70d29df2ac709d5", "after"},
		{73859601, "e037723ffdb4048d843e0353e1b412c00c118c447d24452cce21e9dff0d9c643", ""},
		{73859602, "37cf7fe6933057e3cc90ffb8d716738ac5b64f0cee12fab73c491cfe3f358848", ""},
	} {
		t.Run(fmt.Sprint(c.height), func(t *testing.T) {
			raw := readHeaderInput107(t, inputs[2+i], c.sha, 105)
			var native core.BlockHeaderRaw
			if proto.Unmarshal(raw, &native) != nil || native.Number != c.height {
				t.Fatal("unexpected height in offline re-encoded raw header")
			}
			_, nativeID := cliHeader99(t, &native)
			status, out := compareHeaderProcess107(t, "--replay-window", inputs[0], "--compare-header", inputs[2+i])
			if c.point == "" {
				if status != 1 {
					t.Fatalf("single-source header should exit 1, got %d", status)
				}
				requireCLIError82(t, out, "candidate height is not a window common point")
				t.Logf("single-source height=%d id=%x not selected", c.height, nativeID)
				return
			}
			if status != 0 || hex.EncodeToString(nativeID) != refs[i].ID {
				t.Fatalf("common candidate exit=%d or candidate full ID mismatched", status)
			}
			checkCLIHeader107(t, out, c.point, refs[i])
		})
	}
	t.Run("mixed-then-restored", func(t *testing.T) {
		status, out := compareHeaderProcess107(t, "--replay-window", inputs[0], "--compare-header", inputs[2], "--next", inputs[0])
		if status != 2 {
			t.Fatalf("mixed command acquired a different mode: exit=%d", status)
		}
		requireCLIError82(t, out, "")
		status, out = compareHeaderProcess107(t, "--replay-window", inputs[0], "--compare-header", inputs[2])
		if status != 0 {
			t.Fatalf("restoring the before point failed: exit=%d", status)
		}
		checkCLIHeader107(t, out, "before", refs[0])
	})
	t.Run("old-replay", func(t *testing.T) {
		status, out := compareHeaderProcess107(t, "--replay-window", inputs[0])
		if status != 0 || !bytes.Equal(out, bridge) {
			t.Fatalf("old R03 replay not byte-identical to the independent bridge: exit=%d", status)
		}
	})
}
