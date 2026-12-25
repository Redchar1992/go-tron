package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

func TestRecordWindowCLI103(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
	}{
		{"alone", []string{"--record-window"}},
		{"reversed", []string{"--record-window", "--live"}},
		{"extra-file", []string{"--live", "--record-window", "a"}},
		{"duplicate", []string{"--live", "--record-window", "--record-window"}},
		{"duplicate-live", []string{"--live", "--live", "--record-window"}},
		{"mixed-headers", []string{"--live", "--record-window", "--record-headers"}},
		{"mixed-gap", []string{"--live", "--record-window", "--record-gap", "a"}},
		{"mixed-bridge", []string{"--live", "--record-window", "--record-bridge", "a", "b"}},
		{"mixed-replay", []string{"--replay", "a", "--next", "b", "--record-window"}},
		{"mixed-offline-bridge", []string{"--replay", "a", "--next", "b", "--bridge", "h", "--record-window"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			calls := 0
			window := func(context.Context) ([]byte, error) { calls++; return nil, errors.New("unexpected window") }
			gap := func(context.Context, string) ([]byte, error) { t.Fatal("unexpected gap"); return nil, nil }
			bridge := func(context.Context, string, string) ([]byte, error) { t.Fatal("unexpected bridge"); return nil, nil }
			code := runWithWindow(c.args, &out, forbiddenLive82(t), forbiddenRecord82(t), gap, bridge, window)
			if code != 2 || calls != 0 {
				t.Fatalf("exit=%d window calls=%d", code, calls)
			}
			requireCLIError82(t, out.Bytes(), "")
			t.Logf("invalid mode exit=%d window calls=%d", code, calls)
		})
	}
	doc := []byte("{\"schema\":\"gotron.nile.recorded_window.v1\",\"scope\":\"external_headers_only\",\"ready\":false}\n")
	for _, name := range []string{"capture-error", "write-error", "short-write", "restored"} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			calls, writes := 0, 0
			window := func(context.Context) ([]byte, error) {
				calls++
				if name == "capture-error" {
					return doc, errors.New("window capture failed")
				}
				return doc, nil
			}
			writer := recordWriter64(func(p []byte) (int, error) {
				writes++
				switch name {
				case "write-error":
					return 0, io.ErrClosedPipe
				case "short-write":
					return out.Write(p[:len(p)-1])
				default:
					return out.Write(p)
				}
			})
			code := runWithWindow([]string{"--live", "--record-window"}, writer, forbiddenLive82(t), forbiddenRecord82(t), nil, nil, window)
			want := 1
			if name == "restored" {
				want = 0
			}
			if code != want || calls != 1 || writes != 1 {
				t.Fatalf("exit=%d calls=%d writes=%d", code, calls, writes)
			}
			switch name {
			case "capture-error":
				requireCLIError82(t, out.Bytes(), "window capture failed")
			case "write-error":
				if out.Len() != 0 {
					t.Fatal("unexpected output")
				}
			case "short-write":
				if !bytes.Equal(out.Bytes(), doc[:len(doc)-1]) {
					t.Fatal("extra output")
				}
			default:
				if !bytes.Equal(out.Bytes(), doc) {
					t.Fatal("unexpected output document")
				}
			}
			t.Logf("exit=%d window calls=%d writes=%d", code, calls, writes)
		})
	}
	var old bytes.Buffer
	if code := runWithBridge([]string{"--live", "--record-window"}, &old, forbiddenLive82(t), forbiddenRecord82(t), nil, nil); code != 2 {
		t.Fatalf("old injected dispatcher unexpectedly gained live behavior: %d", code)
	}
}
