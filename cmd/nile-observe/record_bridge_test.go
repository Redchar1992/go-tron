package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestRecordBridgeCLIUsageAndRestore101(t *testing.T) {
	earlier, later := "synthetic-a101.json", "synthetic-b101.json"
	fakeDocument := []byte("{\"schema\":\"gotron.nile.bridge_recording.v1\",\"scope\":\"external_headers_only\",\"ready\":false}\n")
	for _, c := range []struct {
		name string
		args []string
	}{
		{"no-live", []string{"--record-bridge", earlier, later}},
		{"missing-earlier", []string{"--live", "--record-bridge"}},
		{"missing-later", []string{"--live", "--record-bridge", earlier}},
		{"empty-earlier", []string{"--live", "--record-bridge", "", later}},
		{"empty-later", []string{"--live", "--record-bridge", earlier, ""}},
		{"flag-earlier", []string{"--live", "--record-bridge", "--replay", later}},
		{"flag-later", []string{"--live", "--record-bridge", earlier, "--live"}},
		{"reversed", []string{"--record-bridge", "--live", earlier, later}},
		{"extra", []string{"--live", "--record-bridge", earlier, later, "out"}},
		{"duplicate-live", []string{"--live", "--live", "--record-bridge", earlier, later}},
		{"duplicate-mode", []string{"--live", "--record-bridge", earlier, later, "--record-bridge"}},
		{"mixed-replay", []string{"--replay", earlier, "--next", later, "--record-bridge", earlier, later}},
		{"mixed-gap", []string{"--live", "--record-bridge", earlier, later, "--gap", earlier}},
		{"mixed-bridge", []string{"--live", "--record-bridge", earlier, later, "--bridge", earlier}},
		{"mixed-record-gap", []string{"--live", "--record-gap", earlier, "--record-bridge", earlier, later}},
		{"mixed-record-headers", []string{"--live", "--record-bridge", earlier, later, "--record-headers"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			calls := 0
			bridge := func(context.Context, string, string) ([]byte, error) { calls++; return nil, errors.New("unexpected") }
			gap := func(context.Context, string) ([]byte, error) {
				t.Fatal("unexpected single-gap capture")
				return nil, nil
			}
			code := runWithBridge(c.args, &out, forbiddenLive82(t), forbiddenRecord82(t), gap, bridge)
			if code != 2 || calls != 0 {
				t.Fatalf("exit=%d bridge-calls=%d", code, calls)
			}
			requireCLIError82(t, out.Bytes(), "")
			t.Logf("invalid mode: exit=%d bridge-calls=%d", code, calls)
		})
	}
	args := []string{"--live", "--record-bridge", earlier, later}
	for _, name := range []string{"capture-error", "write-error", "short-write", "restored"} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			calls, writes := 0, 0
			bridge := func(_ context.Context, a, b string) ([]byte, error) {
				calls++
				if a != earlier || b != later {
					t.Fatal("recording order changed")
				}
				if name == "capture-error" {
					return fakeDocument, errors.New("bridge capture failed")
				}
				return fakeDocument, nil
			}
			writer := recordWriter64(func(data []byte) (int, error) {
				writes++
				switch name {
				case "write-error":
					return 0, io.ErrClosedPipe
				case "short-write":
					return out.Write(data[:len(data)-1])
				default:
					return out.Write(data)
				}
			})
			code := runWithBridge(args, writer, forbiddenLive82(t), forbiddenRecord82(t), nil, bridge)
			want := 1
			if name == "restored" {
				want = 0
			}
			if code != want || calls != 1 || writes != 1 {
				t.Fatalf("exit=%d calls=%d writes=%d", code, calls, writes)
			}
			switch name {
			case "capture-error":
				requireCLIError82(t, out.Bytes(), "bridge capture failed")
			case "write-error":
				if out.Len() != 0 {
					t.Fatal("unexpected output")
				}
			case "short-write":
				if !bytes.Equal(out.Bytes(), fakeDocument[:len(fakeDocument)-1]) {
					t.Fatal("extra output after short write")
				}
			default:
				if !bytes.Equal(out.Bytes(), fakeDocument) {
					t.Fatal("unexpected returned bundle")
				}
			}
			t.Logf("exit=%d bridge-calls=%d writes=%d", code, calls, writes)
		})
	}
	var old bytes.Buffer
	if code := runWithGap(args, &old, forbiddenLive82(t), forbiddenRecord82(t), nil); code != 2 {
		t.Fatalf("old injected dispatcher unexpectedly added live behavior: %d", code)
	}
	var result map[string]string
	if json.Unmarshal(old.Bytes(), &result) != nil || !strings.Contains(result["error"], "choose exactly one") {
		t.Fatal("old dispatcher usage changed")
	}
}
