package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/nileobserve"
)

func requireHelp110(t *testing.T, out []byte) {
	t.Helper()
	var doc struct {
		Schema   string `json:"schema"`
		Mode     string `json:"mode"`
		Program  string `json:"program"`
		Ready    *bool  `json:"ready"`
		Commands []struct {
			Syntax      string `json:"syntax"`
			Network     *bool  `json:"network"`
			Description string `json:"description"`
		} `json:"commands"`
		Inputs    map[string]string `json:"inputs"`
		ExitCodes map[string]string `json:"exit_codes"`
		Notes     []string          `json:"notes"`
	}
	if json.Unmarshal(out, &doc) != nil || doc.Schema != "gotron.nile.help.v1" || doc.Mode != "help" ||
		doc.Program != "nile-observe" || doc.Ready == nil || *doc.Ready || out[len(out)-1] != '\n' {
		t.Fatalf("expected one non-observation help document, got %s", out)
	}
	// Enumerate the production parser's public forms, including the
	// intentionally supported reverse spelling of --record-headers.
	want := map[string]bool{
		"--help": false, "--replay RECORDING": false,
		"--replay RECORDING --gap HEIGHT": false, "--replay EARLIER --next LATER": false,
		"--replay EARLIER --next LATER --bridge [HEIGHT ...]": false, "--replay-window WINDOW": false,
		"--replay-window WINDOW --compare-header HEADER": false, "--replay-window WINDOW --compare-block BLOCK": false,
		"--replay-window EARLIER_WINDOW --next-window LATER_WINDOW --expect-sha256 EARLIER_SHA LATER_SHA": false,
		"--live": true, "--live --record-headers": true, "--record-headers --live": true,
		"--live --record-gap RECORDING": true, "--live --record-bridge EARLIER LATER": true, "--live --record-window": true,
		"--replay-window WINDOW --compare-header-range HEADER HEADER [HEADER ...] --expect-sha256 WINDOW_SHA HEADER_SHA HEADER_SHA [HEADER_SHA ...]": false,
	}
	for _, cmd := range doc.Commands {
		net, ok := want[cmd.Syntax]
		if !ok || cmd.Network == nil || *cmd.Network != net || cmd.Description == "" {
			t.Fatalf("help lists incorrect mode/network: %+v", cmd)
		}
		delete(want, cmd.Syntax)
	}
	if len(want) != 0 {
		t.Fatalf("help omits modes %v", want)
	}
	for name, kind := range map[string]string{
		"RECORDING": "nile-headers.v1", "EARLIER": "nile-headers.v1", "LATER": "nile-headers.v1", "HEIGHT": "nile-height.v1",
		"WINDOW": "gotron.nile.recorded_window.v1", "HEADER": "core.BlockHeaderRaw", "BLOCK": "core.Block",
		"EARLIER_WINDOW": "gotron.nile.recorded_window.v1", "LATER_WINDOW": "gotron.nile.recorded_window.v1",
		"EARLIER_SHA": "64-character lowercase hex SHA-256", "LATER_SHA": "64-character lowercase hex SHA-256",
		"WINDOW_SHA": "64-character lowercase hex SHA-256", "HEADER_SHA": "64-character lowercase hex SHA-256",
	} {
		if !strings.Contains(doc.Inputs[name], kind) {
			t.Fatalf("missing input type %s for %s", kind, name)
		}
	}
	if len(doc.ExitCodes) != 3 || doc.ExitCodes["0"] == "" || !strings.Contains(doc.ExitCodes["1"], "retry") ||
		!strings.Contains(doc.ExitCodes["2"], "arguments") {
		t.Fatal("missing mode, failure or recovery interpretation")
	}
	notes := strings.Join(doc.Notes, "\n")
	for _, term := range []string{"not an observation", "local regular files", "single-source", "ready=false"} {
		if !strings.Contains(notes, term) {
			t.Fatalf("missing boundary note %q", term)
		}
	}
}

func TestObserveHelpNoReadsAndWriteFailures110(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		want int
	}{
		{"help", []string{"--help"}, 0},
		{"mixed-live", []string{"--live", "--help"}, 2},
		{"mixed-record-headers", []string{"--record-headers", "--live", "--help"}, 2},
		{"mixed-gap", []string{"--live", "--record-gap", "private-g110-missing", "--help"}, 2},
		{"mixed-bridge", []string{"--live", "--record-bridge", "a", "b", "--help"}, 2},
		{"mixed-window", []string{"--live", "--record-window", "--help"}, 2},
		{"mixed-local-input", []string{"--replay-window", "private-g110-missing", "--help"}, 2},
		{"short-write", []string{"--help"}, 1},
		{"write-error", []string{"--help"}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			forbidden := func(context.Context) ([]byte, error) {
				calls++
				t.Fatal("help/usage unexpectedly tried to record or fetch")
				return nil, nil
			}
			observe := func(ctx context.Context) (*nileobserve.Observation, error) {
				_, _ = forbidden(ctx)
				return nil, nil
			}
			var out bytes.Buffer
			writes := 0
			writer := recordWriter64(func(data []byte) (int, error) {
				writes++
				switch c.name {
				case "short-write":
					return out.Write(data[:len(data)/2])
				case "write-error":
					return 0, io.ErrClosedPipe
				default:
					return out.Write(data)
				}
			})
			run := func(args []string, w io.Writer) int {
				return runWithWindow(args, w, observe, forbidden,
					func(ctx context.Context, _ string) ([]byte, error) { return forbidden(ctx) },
					func(ctx context.Context, _, _ string) ([]byte, error) { return forbidden(ctx) },
					forbidden)
			}
			if code := run(c.args, writer); code != c.want || writes != 1 || calls != 0 {
				t.Fatalf("status=%d writes=%d external calls=%d", code, writes, calls)
			}
			switch c.want {
			case 0:
				requireHelp110(t, out.Bytes())
			case 1:
				if json.Valid(out.Bytes()) {
					t.Fatal("write failure emitted a complete help document")
				}
				t.Logf("exit=1 after %d write; partial stdout=%q", writes, out.Bytes())
				var retry bytes.Buffer
				if status := run([]string{"--help"}, &retry); status != 0 {
					t.Fatalf("help with corrected writer exit=%d", status)
				}
				requireHelp110(t, retry.Bytes())
				t.Log("corrected writer exit=0")
			case 2:
				if msg := requireCLIError82(t, out.Bytes(), ""); strings.Contains(msg, "private-g110") {
					t.Fatal("usage echoed a supplied path")
				}
			}
			t.Logf("exit=%d; calls to all external stubs=%d", c.want, calls)
		})
	}
}

func observeHelpMain110(t *testing.T, args ...string) (int, []byte) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, append([]string{"-test.run=^TestObserveHelpMain110$", "--", "g110-main"}, args...)...)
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

func TestObserveHelpMain110(t *testing.T) {
	if args := flag.Args(); len(args) > 0 && args[0] == "g110-main" {
		a := args[1:]
		// Reuse the already-linked test binary. Whitelist offline help
		// and deliberate usage errors; never dispatch a valid live mode.
		if len(a) != 0 && a[0] != "--help" && a[0] != "--replay-window" &&
			!(len(a) == 1 && a[0] == "--unknown-g110") &&
			!(len(a) == 2 && a[0] == "--live" && a[1] == "--help") {
			t.Fatal("test child received a non-offline invocation")
		}
		os.Args = append(os.Args[:1], a...)
		main()
		t.Fatal("main should exit")
	}

	const usage = "choose exactly one: --replay <file> [--gap <file> | --next <file>] or --live [--record-headers] or --live --record-gap <file>"
	for _, c := range []struct {
		name string
		args []string
		msg  string
	}{
		{"help", []string{"--help"}, ""},
		{"no-args", nil, usage},
		{"unknown", []string{"--unknown-g110"}, usage},
		{"live-then-help", []string{"--live", "--help"}, usage},
		{"help-then-live", []string{"--help", "--live"}, usage},
		{"repeated-help", []string{"--help", "--help"}, usage},
		{"file-then-help", []string{"--replay-window", "private-g110-missing", "--help"}, usage + " or --replay-window <file>"},
		{"help-after-error", []string{"--help"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out := observeHelpMain110(t, c.args...)
			if c.msg == "" {
				if code != 0 {
					t.Fatalf("help exit=%d", code)
				}
				requireHelp110(t, out)
			} else {
				if code != 2 {
					t.Fatalf("usage exit=%d", code)
				}
				requireCLIError82(t, out, c.msg)
			}
		})
	}
}

var handoffInputs110 = flag.String("g110-offline-inputs", "", "pipe-separated pinned window, bridge, common raw header, higher single-source raw header, and empty block")

func TestObserveOfflineHandoff110(t *testing.T) {
	supplied := false
	flag.Visit(func(f *flag.Flag) { supplied = supplied || f.Name == "g110-offline-inputs" })
	if !supplied {
		t.Skip("archival handoff requires explicit -g110-offline-inputs")
	}
	files := strings.Split(*handoffInputs110, "|")
	if len(files) != 5 {
		t.Fatal("supply five pinned files in the documented acceptance order")
	}
	code, help := observeHelpMain110(t, "--help")
	if code != 0 {
		t.Fatalf("handoff help exit=%d", code)
	}
	requireHelp110(t, help)

	// README step 1: verify supplied files before using them.
	readHeaderInput107(t, files[0], "73649ffb4bea76cf7de205ff4f590f3f1b3ffa3a283b49dfb1b07fef989d52da", 9140)
	expected := readHeaderInput107(t, files[1], "563452d09d5617d8174ea3d825774127acc61d543dc487040cdfc83633372f76", 1787)
	readHeaderInput107(t, files[2], "45a87ab34ac5aa8f18069ea0bd46fe21ab064a553de832f44402402a432fa8c3", 105)
	readHeaderInput107(t, files[3], "e037723ffdb4048d843e0353e1b412c00c118c447d24452cce21e9dff0d9c643", 105)
	readHeaderInput107(t, files[4], "94f77f64f8a01d65e2a09459153981d8c0b7fdc118402f3656df7e600a03622f", 109)
	t.Log("README step 1: five expected SHA-256 digests matched")

	// README step 2: recompute without using the expected output as input.
	code, out := observeHelpMain110(t, "--replay-window", files[0])
	if code != 0 || !bytes.Equal(out, expected) {
		t.Fatalf("README step 2: rebuilt bridge not byte-identical, exit=%d", code)
	}
	headers := bridgeHeaders107(t, expected, 2)
	if headers[0].Height != 73859599 || headers[1].Height != 73859600 || headers[1].Parent != headers[0].ID {
		t.Fatal("wrong historical common points")
	}
	t.Logf("README step 2: %d bytes equal to independent bridge", len(out))

	// README step 3: compare the common point, reject single-source and
	// missing body data, then use the unchanged correct inputs again.
	code, good := observeHelpMain110(t, "--replay-window", files[0], "--compare-header", files[2])
	if code != 0 {
		t.Fatalf("common-point header exit=%d", code)
	}
	checkCLIHeader107(t, good, "before", headers[0])
	code, out = observeHelpMain110(t, "--replay-window", files[0], "--compare-header", files[3])
	if code != 1 {
		t.Fatalf("single-source header exit=%d", code)
	}
	requireCLIError82(t, out, "candidate height is not a window common point")
	code, out = observeHelpMain110(t, "--replay-window", files[0], "--compare-block", files[4])
	if code != 1 {
		t.Fatalf("negative empty-body fixture exit=%d", code)
	}
	requireCLIError82(t, out, "candidate block transaction root does not match the recorded header")
	code, out = observeHelpMain110(t, "--replay-window", files[0], "--compare-header", files[2])
	if code != 0 || !bytes.Equal(out, good) {
		t.Fatalf("unchanged valid inputs did not recover: exit=%d", code)
	}
	t.Log("README step 3: common header accepted, single-source and same-head empty body rejected, then original header reuse matched byte-for-byte")
}
