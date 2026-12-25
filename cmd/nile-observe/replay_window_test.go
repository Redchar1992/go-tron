package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func replayWindowCLI105(t *testing.T) (string, []byte, []byte) {
	t.Helper()
	a, b, h, _ := cliFixture99(t)
	want, err := replayBridgeFiles(a, b, []string{h})
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) json.RawMessage {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return json.RawMessage(data)
	}
	window, err := json.Marshal(map[string]any{
		"schema": "gotron.nile.recorded_window.v1", "mode": "record-window",
		"network": "nile", "scope": "external_headers_only", "ready": false,
		"earlier_recording": read(a), "later_recording": read(b),
		"supplements": []json.RawMessage{read(h)}, "verification": json.RawMessage(want),
	})
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(filepath.Dir(a), "window.json"), window, want
}

func TestReplayWindowCLIUsage105(t *testing.T) {
	const file = "private-g105.missing/window.json"
	for _, c := range []struct {
		name string
		args []string
	}{
		{"missing-file-argument", []string{"--replay-window"}},
		{"empty", []string{"--replay-window", ""}},
		{"dash", []string{"--replay-window", "-"}},
		{"flag-as-file", []string{"--replay-window", "--live"}},
		{"extra-argument", []string{"--replay-window", file, "extra"}},
		{"mixed-live", []string{"--live", "--replay-window", file}},
		{"mixed-record-window", []string{"--replay-window", file, "--record-window"}},
		{"mixed-replay", []string{"--replay", file, "--replay-window", file}},
		{"mixed-next", []string{"--replay-window", file, "--next", file}},
		{"mixed-bridge", []string{"--replay-window", file, "--bridge", file}},
		{"duplicate", []string{"--replay-window", file, "--replay-window", file}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			code := runOffline65(t, c.args, &out)
			msg := requireCLIError82(t, out.Bytes(), "")
			if code != 2 || !strings.HasPrefix(msg, "choose exactly one") || strings.Contains(msg, "private-g105") {
				t.Fatalf("invalid argument fell through dispatch: code=%d error=%q", code, msg)
			}
			t.Logf("exit=%d usage only", code)
		})
	}
}

func TestReplayWindowCLIOutputAndRecovery105(t *testing.T) {
	file, window, expected := replayWindowCLI105(t)
	args := []string{"--replay-window", file}
	put := func(data []byte) {
		t.Helper()
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(window)
	for _, name := range []string{"not-found", "directory", "bad-json", "forged-claim", "write-error", "short-write"} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			use := append([]string(nil), args...)
			wantError := ""
			switch name {
			case "not-found":
				use[1] = filepath.Join(filepath.Dir(file), "private-g105-missing")
				wantError = "replay requires a readable regular recording"
			case "directory":
				use[1] = filepath.Dir(file)
				wantError = "replay requires a readable regular recording"
			case "bad-json":
				put([]byte("private-g105 invalid content"))
				wantError = "window recording: expected JSON object"
			case "forged-claim":
				if !bytes.Contains(window, []byte(`"links":2`)) {
					t.Fatal("invalid forged-claim fixture")
				}
				put(bytes.Replace(window, []byte(`"links":2`), []byte(`"links":3`), 1))
				wantError = "window verification does not match the recomputed bridge"
			}
			writes := 0
			writer := recordWriter64(func(p []byte) (int, error) {
				writes++
				switch name {
				case "write-error":
					return 0, io.ErrClosedPipe
				case "short-write":
					return out.Write(p[:len(p)/2])
				default:
					return out.Write(p)
				}
			})
			if code := runOffline65(t, use, writer); code != 1 || writes != 1 {
				t.Fatalf("failure exit=%d writes=%d", code, writes)
			}
			switch {
			case wantError != "":
				requireCLIError82(t, out.Bytes(), wantError)
			case name == "write-error":
				if out.Len() != 0 {
					t.Fatal("write failure produced output")
				}
			case name == "short-write":
				if !bytes.Equal(out.Bytes(), expected[:len(expected)/2]) || json.Valid(out.Bytes()) {
					t.Fatal("short writer received an extra document or unexpected bytes")
				}
			}
			put(window)
			out.Reset()
			if code := runOffline65(t, args, &out); code != 0 || !bytes.Equal(out.Bytes(), expected) {
				t.Fatalf("original file did not recover in the same process: %d %s", code, out.String())
			}
			t.Log("failure exit=1; original restored exit=0, output matches the independent bridge command")
		})
	}
}
