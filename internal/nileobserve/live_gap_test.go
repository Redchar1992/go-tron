package nileobserve

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGapFilePreflight82(t *testing.T) {
	dir := t.TempDir()
	old, _ := gapFixture65(t, 1, -27*time.Second, false)
	for _, c := range []struct {
		name string
		data []byte
		want string
	}{
		{"missing", nil, "requires a readable regular recording"},
		{"directory", nil, "requires a readable regular recording"},
		{"oversized", make([]byte, maxRecording+1), "exceeds size limit"},
		{"bad-original", []byte("private raw content82"), "original recording"},
		{"adjacent", old, "not applicable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(dir, c.name+"-private-file82")
			if c.name == "directory" {
				path = dir
			}
			if c.data != nil {
				if err := os.WriteFile(path, c.data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			rt := roundTrip(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, errors.New("unexpected read")
			})
			now := func() time.Time {
				t.Fatal("inapplicable file reached the clock")
				return time.Time{}
			}
			out, err := recordGapFile(t.Context(), path, rt, now)
			if out != nil || err == nil || !strings.Contains(err.Error(), c.want) ||
				strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "private raw content82") || calls != 0 {
				t.Fatalf("file preflight: err=%v bytes=%d calls=%d", err, len(out), calls)
			}
			t.Logf("file preflight: bytes=%d calls=%d err=%v", len(out), calls, err)
		})
	}
}

func TestGapFileBindsOneBoundedRead82(t *testing.T) {
	original, later := gapFixture65(t, 2, -27*time.Second, false)
	padded := append(bytes.Clone(original), bytes.Repeat([]byte(" "), maxRecording-len(original))...)
	path := filepath.Join(t.TempDir(), "original")
	if err := os.WriteFile(path, padded, 0600); err != nil {
		t.Fatal(err)
	}
	x := newGapExchange81(t, planFromSupplement81(t, later))
	x.mutate = func(i int, _ *http.Request, _ *http.Response, _ *trackedGapBody81) error {
		if i == 0 {
			// A later read of the original path must not be needed for replay.
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		return nil
	}
	b, err := recordGapFile(t.Context(), path, x, x.now)
	x.checkClosed(2)
	if err != nil || len(b) == 0 {
		t.Fatalf("one bounded read did not suffice: %v", err)
	}
	gap, err := ReplayGap(bytes.NewReader(original), bytes.NewReader(b))
	if err != nil || !gap.HistoricalLinksVerified || gap.Ready || gap.MissingHeight != 101 {
		t.Fatalf("supplement not replayable: %v", err)
	}
	t.Logf("original bytes=%d calls=%d closed=2 verified=%t ready=%t", len(padded), len(x.calls), gap.HistoricalLinksVerified, gap.Ready)
}
