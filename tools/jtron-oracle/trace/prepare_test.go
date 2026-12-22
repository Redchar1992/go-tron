package trace

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Optional, offline check against real clean checkouts. The pins cover the
// entire patch, not just the hook sites that happen to match. Re-review both
// patches when changing the embedded recipe or writer; never auto-update.
func TestPinnedTraceOverlays(t *testing.T) {
	for _, tc := range []struct{ env, revision, patchSHA string }{
		{"GOTRON_TRACE_V35_ROOT", Compat, "ff4aba42a6379094cd3032062f28d0def2948793cc2e77dd72f2490dd8517cd3"},
		{"GOTRON_TRACE_V37_ROOT", Target, "df2aeccb05c6fd77d47b97495563d4233171b435f2c0b22486207c80539deb22"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			root, ok := os.LookupEnv(tc.env)
			if !ok {
				t.Skip("set " + tc.env + " to the matching clean java-tron checkout")
			}
			if !filepath.IsAbs(root) {
				t.Fatalf("%s must be an absolute path", tc.env)
			}
			t.Setenv("GIT_NO_LAZY_FETCH", "1")
			t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
			t.Setenv("GIT_TERMINAL_PROMPT", "0")
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			run := func(name string, args ...string) []byte {
				t.Helper()
				raw, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
				if err != nil {
					t.Fatalf("%s: %v\n%s", name, err, raw)
				}
				return raw
			}
			out := filepath.Join(t.TempDir(), "overlay")
			raw := run("python3", "-B", "prepare.py", "--source", root, "--revision", tc.revision, "--out", out)
			var receipt, pins struct {
				Revision string `json:"traceRevision"`
				HookSHA  string `json:"traceHookSHA256"`
				PatchSHA string `json:"patchSHA256"`
			}
			must(t, json.Unmarshal(raw, &receipt))
			data, err := os.ReadFile(filepath.Join(out, "pins.json"))
			must(t, err)
			must(t, json.Unmarshal(data, &pins))
			patch := filepath.Join(out, "trace.patch")
			data, err = os.ReadFile(patch)
			must(t, err)
			if pins.Revision != tc.revision || pins.HookSHA != HookSHA256() ||
				receipt.Revision != pins.Revision || receipt.HookSHA != pins.HookSHA ||
				receipt.PatchSHA != tc.patchSHA || fmt.Sprintf("%x", sha256.Sum256(data)) != tc.patchSHA {
				t.Fatalf("overlay differs from reviewed patch: %+v, pins: %+v", receipt, pins)
			}
			// prepare.py checked the working tree. Check the index separately
			// without staging anything, and require the checkout to stay clean.
			run("git", "--no-optional-locks", "-C", root, "apply", "--check", "--cached", "--whitespace=error", patch)
			if status := run("git", "--no-optional-locks", "-C", root, "status", "--porcelain", "-uall"); len(status) != 0 {
				t.Fatal("source tree changed during overlay verification")
			}
			t.Logf("apply --check passed (worktree and index): %s", receipt.PatchSHA)
		})
	}
}
