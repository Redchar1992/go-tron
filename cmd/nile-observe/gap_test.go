package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/nileobserve"
)

var (
	archive65    = flag.String("g65-archive", "", "optional pinned six-read archive")
	supplement65 = flag.String("g65-supplement", "", "optional pinned two-read supplement")
)

func runOffline65(t *testing.T, args []string, out io.Writer) int {
	t.Helper()
	return runWithLive(args, out, func(context.Context) (*nileobserve.Observation, error) {
		t.Fatal("invalid or offline command called live observation")
		return nil, nil
	}, func(context.Context) ([]byte, error) {
		t.Fatal("invalid or offline command called live recording")
		return nil, nil
	})
}

func TestGapCLIUsage65(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"alone", []string{"--gap"}},
		{"alone-with-file", []string{"--gap", "supplement"}},
		{"missing-original", []string{"--replay", "", "--gap", "supplement"}},
		{"missing-supplement", []string{"--replay", "original", "--gap"}},
		{"empty-supplement", []string{"--replay", "original", "--gap", ""}},
		{"flag-supplement", []string{"--replay", "original", "--gap", "--live"}},
		{"duplicate", []string{"--replay", "original", "--gap", "supplement", "--gap", "supplement"}},
		{"mixed-live", []string{"--live", "--gap", "supplement"}},
		{"mixed-record", []string{"--live", "--record-headers", "--gap", "supplement"}},
		{"mixed-replay", []string{"--replay", "original", "--gap", "supplement", "--record-headers"}},
		{"wrong-order", []string{"--gap", "supplement", "--replay", "original"}},
		{"extra", []string{"--replay", "original", "--gap", "supplement", "extra"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			var body map[string]string
			if status := runOffline65(t, tc.args, &out); status != 2 ||
				json.Unmarshal(out.Bytes(), &body) != nil || len(body) != 1 || body["error"] == "" {
				t.Fatalf("usage exit=%d output=%s", status, out.String())
			}
		})
	}
}

func TestGapCLIPinned65(t *testing.T) {
	if *archive65 == "" || *supplement65 == "" {
		t.Skip("optional pinned inputs not supplied")
	}
	full := []string{"--replay", *archive65, "--gap", *supplement65}
	for _, tc := range []struct {
		name string
		args []string
		exit int
	}{
		{"old-replay", full[:2], 0},
		{"with-gap", full, 0},
		{"format-rejected", []string{"--replay", *archive65, "--gap", *archive65}, 1},
		{"missing-file", []string{"--replay", *archive65, "--gap", "unreadable-supplement-65"}, 1},
		{"write-error", full, 1},
		{"short-write", full, 1},
		{"restore", full, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			writes := 0
			writer := recordWriter64(func(p []byte) (int, error) {
				writes++
				switch tc.name {
				case "write-error":
					return 0, errors.New("write error")
				case "short-write":
					return len(p) - 1, nil
				}
				return out.Write(p)
			})
			status := runOffline65(t, tc.args, writer)
			t.Logf("exit=%d writes=%d bytes=%d", status, writes, out.Len())
			if status != tc.exit || writes != 1 {
				t.Fatalf("unexpected exit or writes")
			}
			if tc.name == "write-error" || tc.name == "short-write" {
				return
			}
			var result map[string]json.RawMessage
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatal("expected one result document", err)
			}
			switch {
			case tc.exit != 0:
				if len(result) != 1 || len(result["error"]) == 0 || strings.Contains(out.String(), *archive65) ||
					strings.Contains(out.String(), "unreadable-supplement-65") {
					t.Fatalf("not a redacted error: %s", out.String())
				}
			case tc.name == "old-replay":
				if string(result["mode"]) != `"replay"` || string(result["schema"]) != `"gotron.nile.observation.v1"` ||
					len(result["missing_height"]) != 0 {
					t.Fatalf("legacy replay changed: %s", out.String())
				}
			default:
				if string(result["mode"]) != `"replay-gap"` || string(result["schema"]) != `"gotron.nile.historical_gap.v1"` ||
					string(result["ready"]) != "false" || string(result["missing_height"]) != "73819932" ||
					string(result["historical_links_verified"]) != "true" || len(result["original_batch"]) == 0 ||
					len(result["later_batch"]) == 0 || strings.Contains(out.String(), "transactions") ||
					strings.Contains(out.String(), "signature") {
					t.Fatalf("incorrect historical output: %s", out.String())
				}
			}
		})
	}
}
