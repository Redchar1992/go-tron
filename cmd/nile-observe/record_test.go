package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Redchar1992/go-tron/internal/nileobserve"
)

type recordWriter64 func([]byte) (int, error)

func (w recordWriter64) Write(data []byte) (int, error) { return w(data) }

func TestRecordHeadersCLI(t *testing.T) {
	live, record := 0, 0
	observe := func(context.Context) (*nileobserve.Observation, error) {
		live++
		return &nileobserve.Observation{Mode: "live"}, nil
	}
	doc := []byte("{\"format\":\"nile-headers.v1\",\"reads\":[]}\n")
	capture := func(context.Context) ([]byte, error) {
		record++
		return doc, nil
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"alone", []string{"--record-headers"}},
		{"mixed", []string{"--live", "--record-headers", "--replay", "x"}},
		{"mixed-replay", []string{"--replay", "x", "--record-headers"}},
		{"flag-filename", []string{"--replay", "--record-headers"}},
		{"dup-record", []string{"--live", "--record-headers", "--record-headers"}},
		{"dup-live", []string{"--live", "--live", "--record-headers"}},
		{"destination", []string{"--live", "--record-headers", "x.json"}},
		{"extra", []string{"--live", "--extra"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			code := runWithLive(tc.args, &out, observe, capture)
			var result map[string]string
			if code != 2 || live != 0 || record != 0 || json.Unmarshal(out.Bytes(), &result) != nil ||
				len(result) != 1 || result["error"] == "" {
				t.Fatalf("invalid arguments exit=%d live=%d record=%d out=%q", code, live, record, out.String())
			}
			t.Logf("exit=%d live=%d record=%d", code, live, record)
		})
	}
	args := []string{"--live", "--record-headers"}
	t.Run("failed-capture", func(t *testing.T) {
		var out bytes.Buffer
		code := runWithLive(args, &out, observe, func(context.Context) ([]byte, error) {
			return doc, errors.New("read failed")
		})
		if code != 1 || out.String() != "{\"error\":\"read failed\"}\n" || live != 0 || record != 0 {
			t.Fatalf("failed capture exit=%d out=%q", code, out.String())
		}
	})
	for _, name := range []string{"write-error", "short-write", "restored", "reversed-flags", "legacy-live"} {
		t.Run(name, func(t *testing.T) {
			live, record = 0, 0
			var out bytes.Buffer
			writes, wantExit, wantLive, wantRecord := 0, 0, 0, 1
			useArgs := args
			if name == "reversed-flags" {
				useArgs = []string{"--record-headers", "--live"}
			}
			if name == "legacy-live" {
				useArgs, wantLive, wantRecord = []string{"--live"}, 1, 0
			}
			writer := recordWriter64(func(p []byte) (int, error) {
				writes++
				switch name {
				case "write-error":
					return 0, errors.New("cannot write")
				case "short-write":
					return out.Write(p[:len(p)-1])
				default:
					return out.Write(p)
				}
			})
			if name == "write-error" || name == "short-write" {
				wantExit = 1
			}
			code := runWithLive(useArgs, writer, observe, capture)
			t.Logf("exit=%d live=%d record=%d writes=%d bytes=%d", code, live, record, writes, out.Len())
			if code != wantExit || writes != 1 || live != wantLive || record != wantRecord {
				t.Fatal("unexpected dispatch or output")
			}
			if wantExit == 0 && wantRecord != 0 && !bytes.Equal(out.Bytes(), doc) {
				t.Fatalf("stdout differs from staged recording: %q", out.String())
			}
			if wantLive != 0 {
				var got nileobserve.Observation
				if json.Unmarshal(out.Bytes(), &got) != nil || got.Mode != "live" {
					t.Fatal("ordinary live output changed", out.String())
				}
			}
		})
	}
}
