// nile-observe prints an external-only observation, recording, historical check, or JSON error.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Redchar1992/go-tron/internal/nileobserve"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout))
}

func openRecording(path string) (*os.File, error) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errors.New("replay requires a readable regular recording")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open replay recording")
	}
	return f, nil
}

func replayFile(path string) (*nileobserve.Observation, error) {
	f, err := openRecording(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return nileobserve.Replay(f)
}

func replayWindowFile(path string, replay func(io.Reader) ([]byte, error)) ([]byte, error) {
	f, err := openRecording(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return replay(f)
}

func compareWindowFile(window, path, windowRole string, compare func(io.Reader, io.Reader) ([]byte, error)) ([]byte, error) {
	f, err := openRecording(window)
	if err != nil {
		if windowRole != "" {
			return nil, fmt.Errorf("%s: %w", windowRole, err)
		}
		return nil, err
	}
	defer f.Close()
	// Keep an invalid first window from opening the second input at all.
	candidate := &bridgeRecording{path: path}
	defer func() {
		if candidate.file != nil {
			_ = candidate.file.Close()
		}
	}()
	return compare(f, candidate)
}

// An expectation is only admissible after a complete offline window
// invocation. File order also defines the order of the expected digests.
type expectedWindow struct {
	window, candidate         string
	windowRole, candidateRole string
	windowSHA, candidateSHA   [sha256.Size]byte
	compare                   func(io.Reader, io.Reader) ([]byte, error)
}

func parseExpectedSHA256(s string) ([sha256.Size]byte, bool) {
	var digest [sha256.Size]byte
	if len(s) != hex.EncodedLen(len(digest)) || strings.ToLower(s) != s {
		return digest, false
	}
	_, err := hex.Decode(digest[:], []byte(s))
	return digest, err == nil
}

func parseExpectedWindow(args []string) (expectedWindow, bool) {
	var p expectedWindow
	if (len(args) != 4 && len(args) != 7) || args[0] != "--replay-window" || !recordingArg(args[1]) {
		return p, false
	}
	p.window = args[1]
	if len(args) == 4 {
		if args[2] != "--expect-sha256" {
			return p, false
		}
		var ok bool
		p.windowSHA, ok = parseExpectedSHA256(args[3])
		return p, ok
	}

	if !recordingArg(args[3]) || args[4] != "--expect-sha256" {
		return p, false
	}
	switch args[2] {
	case "--compare-header":
		p.compare = nileobserve.CompareWindowHeader
	case "--compare-block":
		p.compare = nileobserve.CompareWindowBlock
	case "--next-window":
		p.compare = nileobserve.ReplayWindowPair
		p.windowRole, p.candidateRole = "earlier window", "later window"
	default:
		return p, false
	}
	p.candidate = args[3]
	var windowOK, candidateOK bool
	p.windowSHA, windowOK = parseExpectedSHA256(args[5])
	p.candidateSHA, candidateOK = parseExpectedSHA256(args[6])
	return p, windowOK && candidateOK && p.windowSHA != p.candidateSHA
}

var errExpectedSHA256 = errors.New("SHA-256 mismatch")

// Hash the bytes as they enter the existing bounded readers. Reject a digest
// mismatch at EOF, before replay or compare can use the completed document.
type expectedSHAReader struct {
	source                 io.Reader
	digest                 hash.Hash
	want                   [sha256.Size]byte
	eof, checked, mismatch bool
}

func (r *expectedSHAReader) Read(p []byte) (int, error) {
	if !r.eof {
		n, err := r.source.Read(p)
		_, _ = r.digest.Write(p[:n])
		if err != io.EOF {
			return n, err
		}
		r.eof = true
		// Let the original limit reader process the final bytes first.
		// If they fill its cap+1 budget, the original size error wins.
		if n != 0 {
			return n, nil
		}
	}
	if !r.checked {
		r.checked = true
		r.mismatch = !bytes.Equal(r.digest.Sum(nil), r.want[:])
	}
	if r.mismatch {
		return 0, errExpectedSHA256
	}
	return 0, io.EOF
}

func (r *expectedSHAReader) check(role string, replaySucceeded bool) error {
	if r.mismatch {
		return fmt.Errorf("%s %w", role, errExpectedSHA256)
	}
	if replaySucceeded && !r.checked {
		return fmt.Errorf("%s SHA-256 was not verified", role)
	}
	return nil
}

func (p expectedWindow) replay(window, candidate io.Reader) ([]byte, error) {
	w := &expectedSHAReader{source: window, digest: sha256.New(), want: p.windowSHA}
	var c *expectedSHAReader
	var data []byte
	var err error
	if p.compare == nil {
		data, err = nileobserve.ReplayWindow(w)
	} else {
		c = &expectedSHAReader{source: candidate, digest: sha256.New(), want: p.candidateSHA}
		data, err = p.compare(w, c)
	}
	// The original library redacts underlying read errors. Only replace
	// those attributable to our digest checks, not other read/semantic errors.
	windowRole, candidateRole := "window", "candidate"
	if p.windowRole != "" {
		windowRole, candidateRole = p.windowRole, p.candidateRole
	}
	if mismatch := w.check(windowRole, err == nil); mismatch != nil {
		return nil, mismatch
	}
	if c != nil {
		if mismatch := c.check(candidateRole, err == nil); mismatch != nil {
			return nil, mismatch
		}
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (p expectedWindow) readFiles() ([]byte, error) {
	if p.compare != nil {
		return compareWindowFile(p.window, p.candidate, p.windowRole, p.replay)
	}
	return replayWindowFile(p.window, func(r io.Reader) ([]byte, error) {
		return p.replay(r, nil)
	})
}

const compareHeaderRangeFlag = "--compare-header-range"

type expectedHeaderRange struct {
	paths   []string
	digests [][sha256.Size]byte
}

func parseExpectedHeaderRange(args []string) (expectedHeaderRange, bool) {
	var p expectedHeaderRange
	// Three leading arguments, N header paths, the pin flag and N+1 pins.
	size := len(args)
	if size < 9 || size > 15 || size%2 == 0 || args[0] != "--replay-window" || args[2] != compareHeaderRangeFlag {
		return p, false
	}
	count := (size - 5) / 2
	pins := 3 + count
	if args[pins] != "--expect-sha256" {
		return p, false
	}
	p.paths = append([]string{args[1]}, args[3:pins]...)
	p.digests = make([][sha256.Size]byte, count+1)
	seenPaths := make(map[string]bool, len(p.paths))
	for i, path := range p.paths {
		if !recordingArg(path) {
			return expectedHeaderRange{}, false
		}
		// Detect repeated path spellings without probing or opening any input.
		key, err := filepath.Abs(path)
		if err != nil || seenPaths[key] {
			return expectedHeaderRange{}, false
		}
		seenPaths[key] = true
		digest, ok := parseExpectedSHA256(args[pins+1+i])
		if !ok || slices.Contains(p.digests[:i], digest) {
			return expectedHeaderRange{}, false
		}
		p.digests[i] = digest
	}
	return p, true
}

// Use the same lazy regular-file reader as the bridge. Close each stream at
// EOF or a terminal read error; the caller also closes cap-limited streams.
type headerRangeRecording struct {
	bridgeRecording
	terminal error
}

func (r *headerRangeRecording) Read(p []byte) (int, error) {
	if r.terminal != nil {
		return 0, r.terminal
	}
	n, err := r.bridgeRecording.Read(p)
	if err != nil {
		r.terminal = err
		r.close()
	}
	return n, err
}

func (r *headerRangeRecording) close() {
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
}

func (p expectedHeaderRange) replay(sources []io.Reader) ([]byte, error) {
	pins := make([]expectedSHAReader, len(sources))
	readers := make([]io.Reader, len(sources))
	for i, source := range sources {
		pins[i] = expectedSHAReader{source: source, digest: sha256.New(), want: p.digests[i]}
		readers[i] = &pins[i]
	}
	data, err := nileobserve.CompareWindowHeaderRange(readers[0], readers[1:])
	// G127 redacts reader errors. Surface the pin mismatch, if any,
	// in the same (window, then candidate) order in which it read them.
	for i := range pins {
		role := "window"
		if i != 0 {
			role = fmt.Sprintf("candidate %d", i)
		}
		if pinErr := pins[i].check(role, err == nil); pinErr != nil {
			return nil, pinErr
		}
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (p expectedHeaderRange) readFiles() ([]byte, error) {
	files := make([]headerRangeRecording, len(p.paths))
	readers := make([]io.Reader, len(files))
	for i, path := range p.paths {
		files[i].path = path
		readers[i] = &files[i]
		defer files[i].close()
	}
	return p.replay(readers)
}

func replayGapFile(original, later string) (*nileobserve.HistoricalGap, error) {
	f, err := openRecording(original)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	g, err := openRecording(later)
	if err != nil {
		return nil, err
	}
	defer g.Close()
	return nileobserve.ReplayGap(f, g)
}

func replayNextFile(earlier, later string) (*nileobserve.Handover, error) {
	f, err := openRecording(earlier)
	if err != nil {
		return nil, fmt.Errorf("earlier recording: %w", err)
	}
	defer f.Close()
	g, err := openRecording(later)
	if err != nil {
		return nil, fmt.Errorf("later recording: %w", err)
	}
	defer g.Close()
	return nileobserve.ReplayNext(f, g)
}

// bridgeRecording opens a bounded supplemental file only after both
// recordings and the bridge interval/count have been verified.
type bridgeRecording struct {
	path string
	file *os.File
}

func (r *bridgeRecording) Read(p []byte) (int, error) {
	if r.file == nil {
		f, err := openRecording(r.path)
		if err != nil {
			return 0, err
		}
		r.file = f
	}
	return r.file.Read(p)
}

func replayBridgeFiles(earlier, later string, paths []string) ([]byte, error) {
	if len(paths) > 15 { // At most 16 links, hence at most 15 intermediate heights.
		return nil, errors.New("too many bridge supplements")
	}
	f, err := openRecording(earlier)
	if err != nil {
		return nil, fmt.Errorf("earlier recording: %w", err)
	}
	defer f.Close()
	g, err := openRecording(later)
	if err != nil {
		return nil, fmt.Errorf("later recording: %w", err)
	}
	defer g.Close()
	readers := make([]io.Reader, 0, len(paths))
	files := make([]*bridgeRecording, 0, len(paths))
	defer func() {
		for _, file := range files {
			if file.file != nil {
				_ = file.file.Close()
			}
		}
	}()
	for _, path := range paths {
		r := &bridgeRecording{path: path}
		files = append(files, r)
		readers = append(readers, r)
	}
	return nileobserve.ReplayBridge(f, g, readers)
}

func recordingArgs(args []string) bool {
	for _, arg := range args {
		if !recordingArg(arg) {
			return false
		}
	}
	return true
}

func recordingArg(arg string) bool {
	return arg != "" && !strings.HasPrefix(arg, "-")
}

func writeDocument(out io.Writer, data []byte) int {
	n, err := out.Write(data)
	if err != nil || n != len(data) {
		return 1
	}
	return 0
}

func run(args []string, out io.Writer) int {
	return runWithWindow(args, out, nileobserve.Live, nileobserve.LiveHeaderRecording, nileobserve.LiveGapRecording, nileobserve.LiveBridgeRecording, nileobserve.LiveWindowRecording)
}

func runWithLive(args []string, out io.Writer, observe func(context.Context) (*nileobserve.Observation, error), record func(context.Context) ([]byte, error)) int {
	return runWithGap(args, out, observe, record, nil)
}

func runWithGap(args []string, out io.Writer, observe func(context.Context) (*nileobserve.Observation, error), record func(context.Context) ([]byte, error), gapRecord func(context.Context, string) ([]byte, error)) int {
	return runWithBridge(args, out, observe, record, gapRecord, nil)
}

func runWithBridge(args []string, out io.Writer, observe func(context.Context) (*nileobserve.Observation, error), record func(context.Context) ([]byte, error), gapRecord func(context.Context, string) ([]byte, error), bridgeRecord func(context.Context, string, string) ([]byte, error)) int {
	return runWithWindow(args, out, observe, record, gapRecord, bridgeRecord, nil)
}

func runWithWindow(args []string, out io.Writer, observe func(context.Context) (*nileobserve.Observation, error), record func(context.Context) ([]byte, error), gapRecord func(context.Context, string) ([]byte, error), bridgeRecord func(context.Context, string, string) ([]byte, error), windowRecord func(context.Context) ([]byte, error)) int {
	if len(args) == 1 && args[0] == "--help" {
		return writeObserveHelp(out)
	}
	enc := json.NewEncoder(out)
	var obs *nileobserve.Observation
	var err error
	code := 1
	pinned, pinOK := parseExpectedWindow(args)
	rangePins, rangeOK := parseExpectedHeaderRange(args)
	switch {
	case rangeOK:
		var data []byte
		data, err = rangePins.readFiles()
		if err == nil {
			return writeDocument(out, data)
		}
	case slices.Contains(args, compareHeaderRangeFlag):
		code = 2
		err = errors.New("choose exactly one: " + windowHeaderRangeSyntax)
	case pinOK:
		var data []byte
		data, err = pinned.readFiles()
		if err == nil {
			return writeDocument(out, data)
		}
	case windowRecord != nil && len(args) == 2 && args[0] == "--live" && args[1] == "--record-window":
		var data []byte
		data, err = windowRecord(context.Background())
		if err == nil {
			return writeDocument(out, data)
		}
	case len(args) == 1 && args[0] == "--live":
		obs, err = observe(context.Background())
	case len(args) == 2 && ((args[0] == "--live" && args[1] == "--record-headers") ||
		(args[0] == "--record-headers" && args[1] == "--live")):
		var data []byte
		data, err = record(context.Background())
		if err == nil {
			return writeDocument(out, data)
		}
	case gapRecord != nil && len(args) == 3 && args[0] == "--live" && args[1] == "--record-gap" && recordingArg(args[2]):
		var data []byte
		data, err = gapRecord(context.Background(), args[2])
		if err == nil {
			return writeDocument(out, data)
		}
	case bridgeRecord != nil && len(args) == 4 && args[0] == "--live" && args[1] == "--record-bridge" &&
		recordingArg(args[2]) && recordingArg(args[3]):
		var data []byte
		data, err = bridgeRecord(context.Background(), args[2], args[3])
		if err == nil {
			return writeDocument(out, data)
		}
	case len(args) == 4 && args[0] == "--replay-window" && recordingArg(args[1]) &&
		(args[2] == "--compare-header" || args[2] == "--compare-block") && recordingArg(args[3]):
		compare := nileobserve.CompareWindowHeader
		if args[2] == "--compare-block" {
			compare = nileobserve.CompareWindowBlock
		}
		var data []byte
		data, err = compareWindowFile(args[1], args[3], "", compare)
		if err == nil {
			return writeDocument(out, data)
		}
	case len(args) == 2 && args[0] == "--replay-window" && recordingArg(args[1]):
		var data []byte
		data, err = replayWindowFile(args[1], nileobserve.ReplayWindow)
		if err == nil {
			return writeDocument(out, data)
		}
	case len(args) == 2 && args[0] == "--replay" && recordingArg(args[1]):
		obs, err = replayFile(args[1])
	case len(args) == 4 && args[0] == "--replay" && recordingArg(args[1]) &&
		args[2] == "--gap" && recordingArg(args[3]):
		gap, gapErr := replayGapFile(args[1], args[3])
		err = gapErr
		if err == nil {
			data, marshalErr := json.Marshal(gap)
			if marshalErr != nil {
				err = errors.New("cannot encode historical gap result")
			} else {
				return writeDocument(out, append(data, '\n'))
			}
		}
	case len(args) >= 5 && len(args) <= 20 && args[0] == "--replay" && recordingArg(args[1]) &&
		args[2] == "--next" && recordingArg(args[3]) && args[4] == "--bridge" && recordingArgs(args[5:]):
		var data []byte
		data, err = replayBridgeFiles(args[1], args[3], args[5:])
		if err == nil {
			return writeDocument(out, data)
		}
	case len(args) == 4 && args[0] == "--replay" && recordingArg(args[1]) &&
		args[2] == "--next" && recordingArg(args[3]):
		handover, nextErr := replayNextFile(args[1], args[3])
		err = nextErr
		if err == nil {
			data, marshalErr := json.Marshal(handover)
			if marshalErr != nil {
				err = errors.New("cannot encode historical handover result")
			} else {
				return writeDocument(out, append(data, '\n'))
			}
		}
	default:
		code = 2
		usage := "choose exactly one: --replay <file> [--gap <file> | --next <file>] or --live [--record-headers]"
		if gapRecord != nil {
			usage += " or --live --record-gap <file>"
		}
		for _, arg := range args {
			if arg == "--next-window" || (arg == "--replay-window" && slices.Contains(args, "--next-window")) {
				usage += " or " + windowPairSyntax
				break
			}
			if arg == "--replay-window" || arg == "--compare-header" || arg == "--compare-block" {
				usage += " or --replay-window <file>"
				if slices.Contains(args, "--compare-block") {
					usage += " --compare-block <block-file>"
				} else if slices.Contains(args, "--compare-header") {
					usage += " --compare-header <header-file>"
				}
				break
			} else if arg == "--bridge" {
				usage += " or --replay <file> --next <file> --bridge [<height-file> ...]"
				break
			} else if arg == "--record-bridge" && bridgeRecord != nil {
				usage += " or --live --record-bridge <earlier> <later>"
				break
			} else if arg == "--record-window" && windowRecord != nil {
				usage += " or --live --record-window"
				break
			}
		}
		err = errors.New(usage)
	}
	if err != nil {
		_ = enc.Encode(map[string]string{"error": err.Error()})
		return code
	}
	if enc.Encode(obs) != nil {
		return 1
	}
	return 0
}
