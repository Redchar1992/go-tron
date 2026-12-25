package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/Redchar1992/go-tron/internal/nileobserve"
)

func forbiddenLive82(t *testing.T) func(context.Context) (*nileobserve.Observation, error) {
	t.Helper()
	return func(context.Context) (*nileobserve.Observation, error) {
		t.Fatal("unexpected live six-read observation")
		return nil, nil
	}
}

func forbiddenRecord82(t *testing.T) func(context.Context) ([]byte, error) {
	t.Helper()
	return func(context.Context) ([]byte, error) {
		t.Fatal("unexpected live six-read recording")
		return nil, nil
	}
}

func requireCLIError82(t *testing.T, raw []byte, expected string) string {
	t.Helper()
	var obj map[string]string
	err := json.Unmarshal(raw, &obj)
	if err != nil || len(obj) != 1 || obj["error"] == "" || (expected != "" && obj["error"] != expected) {
		t.Fatalf("expected a single error document; bytes=%d decode=%v", len(raw), err)
	}
	return obj["error"]
}

func TestRecordGapCLIUsage82(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
	}{
		{"no-live", []string{"--record-gap", "original"}},
		{"missing-file", []string{"--live", "--record-gap"}},
		{"empty-file", []string{"--live", "--record-gap", ""}},
		{"flag-file", []string{"--live", "--record-gap", "--replay"}},
		{"bare-dash-file", []string{"--live", "--record-gap", "-"}},
		{"reversed", []string{"--record-gap", "--live", "original"}},
		{"trailing-live", []string{"--record-gap", "original", "--live"}},
		{"extra-output", []string{"--live", "--record-gap", "original", "out"}},
		{"duplicate-live", []string{"--live", "--live", "--record-gap", "original"}},
		{"duplicate-mode", []string{"--live", "--record-gap", "original", "--record-gap", "original"}},
		{"record-headers", []string{"--live", "--record-gap", "original", "--record-headers"}},
		{"replay", []string{"--replay", "original", "--record-gap", "original"}},
		{"gap", []string{"--live", "--record-gap", "original", "--gap", "recording"}},
		{"next", []string{"--live", "--record-gap", "original", "--next", "later"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			gap := func(context.Context, string) ([]byte, error) {
				calls++
				return nil, errors.New("unexpected supplement call")
			}
			var out bytes.Buffer
			code := runWithGap(c.args, &out, forbiddenLive82(t), forbiddenRecord82(t), gap)
			requireCLIError82(t, out.Bytes(), "choose exactly one: --replay <file> [--gap <file> | --next <file>] or --live [--record-headers] or --live --record-gap <file>")
			if code != 2 || calls != 0 {
				t.Fatalf("usage exit=%d gap calls=%d", code, calls)
			}
			t.Logf("exit=%d gap calls=%d", code, calls)
		})
	}
}

func TestRecordGapCLIOutput82(t *testing.T) {
	const path = "synthetic-path82/original.json"
	result := []byte("{\"format\":\"nile-height.v1\",\"reads\":[]}\n")
	for _, c := range []struct {
		name string
		want int
	}{
		{"capture-error", 1}, {"write-error", 1}, {"short-write", 1}, {"restored", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			calls, writes := 0, 0
			gap := func(_ context.Context, got string) ([]byte, error) {
				calls++
				if got != path {
					t.Fatal("wrong original path passed to supplement capture")
				}
				if c.name == "capture-error" {
					return result, errors.New("supplement read failed")
				}
				return result, nil
			}
			writer := recordWriter64(func(p []byte) (int, error) {
				writes++
				switch c.name {
				case "write-error":
					return 0, io.ErrClosedPipe
				case "short-write":
					return out.Write(p[:len(p)-1])
				default:
					return out.Write(p)
				}
			})
			code := runWithGap([]string{"--live", "--record-gap", path}, writer, forbiddenLive82(t), forbiddenRecord82(t), gap)
			if code != c.want || calls != 1 || writes != 1 {
				t.Fatalf("exit=%d gap calls=%d writes=%d", code, calls, writes)
			}
			switch c.name {
			case "capture-error":
				requireCLIError82(t, out.Bytes(), "supplement read failed")
			case "write-error":
				if out.Len() != 0 {
					t.Fatal("unexpected output after write error")
				}
			case "short-write":
				if !bytes.Equal(out.Bytes(), result[:len(result)-1]) {
					t.Fatal("more than the initial document reached a short writer")
				}
			default:
				if !bytes.Equal(out.Bytes(), result) {
					t.Fatal("capture was reframed or appended to")
				}
			}
			t.Logf("exit=%d gap calls=%d writes=%d bytes=%d", code, calls, writes, out.Len())
		})
	}
}
