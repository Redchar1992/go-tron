//go:build linux || darwin

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

func TestBundleRebuild(t *testing.T) {
	o, _ := bundleControl(t, missingFeePool)
	base := filepath.Dir(o.bundle)
	first, err := run(t.Context(), o)
	must(t, err)
	result := first.(*bundleReceipt)
	if result.Status != "BUNDLED" || result.Files != 13 || result.BundleSHA != digest(read(t, filepath.Join(o.out, "bundle.json"))) {
		t.Fatal(result)
	}
	// Rebuild from only the first bundle and the external frozen pair.
	second := o
	second.bundle, second.out = o.out, filepath.Join(base, "second")
	got, err := run(t.Context(), second)
	must(t, err)
	if *got.(*bundleReceipt) != *result {
		t.Fatal("rebuild returned different pins")
	}
	entries, err := os.ReadDir(o.out)
	must(t, err)
	if len(entries) != result.Files {
		t.Fatal("incorrect inventory")
	}
	for _, entry := range entries {
		path := filepath.Join(o.out, entry.Name())
		st, err := os.Lstat(path)
		must(t, err)
		if st.Mode().Perm() != 0400 || !bytes.Equal(read(t, path), read(t, filepath.Join(second.out, entry.Name()))) {
			t.Fatalf("nonrepeatable or unsealed %s", entry.Name())
		}
	}
	verify := options{verifyBundle: second.out, expect: result.BundleSHA, handoff: o.handoff}
	verified, err := run(t.Context(), verify)
	must(t, err)
	if verified.(*bundleReceipt).Status != "BUNDLE_VERIFIED" || verified.(*bundleReceipt).Scan != nil {
		t.Fatal(verified)
	}
	checkFixture(t, o, result)
	t.Logf("two identical offline builds and one read-only rebuild: %d files", len(entries))

	t.Run("foreign evidence rejected even with new recipe pin", func(t *testing.T) {
		for _, tc := range []struct{ name, from, to, want string }{
			{"handoff.json", `"taposMatched": 556`, `"taposMatched": 555`, "native observations differ"},
			{"handoff.json", `"status": "HANDOFF_OK"`, `"status": "PROBES_OK"`, "matching traced HANDOFF_OK"},
			{"trace.json", `"energyTotal":20783`, `"energyTotal":20784`, "SHA-256 mismatch"},
			{"scan.json", `"multisigned": 556`, `"multisigned": 555`, "selected scan row"},
			{"receipts.json", `"blockNumber":3`, `"blockNumber":4`, "identity mismatch"},
			{"receipts.json", `"energy_penalty_total":0`, `"energy_penalty_total":1`, "fee or resource mismatch"},
			{"receipts.json", " \n", "\n", "differs from frozen scan precheck"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				bad := o
				bad.bundle, bad.out = t.TempDir(), filepath.Join(base, "rejected")
				var rec bundleRecipe
				must(t, json.Unmarshal(read(t, filepath.Join(o.bundle, "recipe.json")), &rec))
				for _, name := range []string{"handoff.json", "trace.json", "receipts.json", "scan.json"} {
					raw := read(t, filepath.Join(o.bundle, name))
					if name == tc.name {
						if !bytes.Contains(raw, []byte(tc.from)) {
							t.Fatal("mutation missing")
						}
						raw = bytes.Replace(raw, []byte(tc.from), []byte(tc.to), 1)
						switch name {
						case "handoff.json":
							rec.HandoffSHA = digest(raw)
						case "scan.json":
							rec.Selection.ScanSHA256 = digest(raw)
						case "receipts.json":
							rec.ReceiptsSHA = digest(raw)
						}
					}
					must(t, os.WriteFile(filepath.Join(bad.bundle, name), raw, 0400))
				}
				raw := pretty(t, rec)
				bad.expect = digest(raw)
				must(t, os.WriteFile(filepath.Join(bad.bundle, "recipe.json"), raw, 0400))
				_, err := run(t.Context(), bad)
				wantFailure(t, err, tc.want)
				absent(t, bad.out)
			})
		}
	})
	t.Run("pins, directories and modes", func(t *testing.T) {
		bad := o
		_, err := run(t.Context(), bad)
		wantFailure(t, err, "new directory")
		bad.out = filepath.Join(o.bundle, "inside")
		_, err = run(t.Context(), bad)
		wantFailure(t, err, "outside")
		bad.out = filepath.Join(o.handoff, "child", "inside")
		_, err = run(t.Context(), bad)
		wantFailure(t, err, "outside")
		bad.out = filepath.Join(base, "rejected")
		bad.expect = result.BundleSHA
		_, err = run(t.Context(), bad)
		wantFailure(t, err, "SHA-256 mismatch")
		absent(t, bad.out)
		bad = verify
		bad.expect = result.TargetSHA
		_, err = run(t.Context(), bad)
		wantFailure(t, err, "SHA-256 mismatch")
		for _, wrong := range []options{{bundle: o.bundle}, {verifyBundle: o.out, handoff: o.handoff, out: "x"},
			{bundle: o.bundle, verifyBundle: o.out, handoff: o.handoff}, {bundle: o.bundle, handoff: o.handoff, out: "x", execute: true},
			{bundle: o.bundle, handoff: o.handoff, out: "x", probes: o.out}} {
			_, err = run(t.Context(), wrong)
			wantFailure(t, err, "use only")
		}
	})
	t.Run("do not trust derived files", func(t *testing.T) {
		path := filepath.Join(second.out, "child.pb")
		raw := read(t, path)
		raw[len(raw)-1] ^= 1
		must(t, os.Chmod(path, 0600))
		must(t, os.WriteFile(path, raw, 0600))
		must(t, os.Chmod(path, 0400))
		_, err := run(t.Context(), verify)
		wantFailure(t, err, "rebuilt bytes differ for child.pb")
	})
}

func checkFixture(t *testing.T, o options, result *bundleReceipt) {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(read(t, filepath.Join(o.out, "block.receipts.json.gz"))))
	must(t, err)
	raw, err := io.ReadAll(gz)
	must(t, err)
	must(t, gz.Close())
	if !bytes.Equal(raw, read(t, filepath.Join(o.bundle, "receipts.json"))) {
		t.Fatal("HTTP archive changed")
	}
	path := filepath.Join(o.out, "block.json")
	f, b, err := replay.LoadPinnedCheckpoint(path, result.TargetSHA)
	must(t, err)
	var signed core.Block
	must(t, proto.Unmarshal(read(t, filepath.Join(o.out, "child.pb")), &signed))
	if !proto.Equal(&signed, b) || f.CheckpointRecipeSHA256 != o.expect {
		t.Fatal("signed body or recipe binding changed")
	}
	vm, cov, bills, err := f.CheckpointOracles()
	must(t, err)
	if len(bills) != 556 || len(vm) != 208 || cov.Outcomes["REVERT"] != 1 ||
		cov.Storage.WithWrites != 1 || cov.Storage.Empty != 207 || cov.Storage.Unknown != 0 ||
		vm[bills[1].ID].StorageWrites == nil || bills[1].EnergyTotal != nil ||
		vm[bills[1].ID].EnergyPenaltyTotal != nil || vm[bills[0].ID].EnergyPenaltyTotal == nil ||
		hex.EncodeToString(signed.BlockHeader.WitnessSignature) != f.WitnessSignature {
		t.Fatalf("incorrect fixture coverage: %+v %+v", cov, cov.Storage)
	}
	if os.Getenv("GOTRON_BUNDLE_PYTHON") == "1" {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "python3", "-I", "-B", "-c", `
import sys
sys.path.insert(0, "../../test/differential")
from checkpoint_target import load_target
t = load_target(*sys.argv[1:])
failed = t.manifest["txIDs"][1]
assert not t.historical and t.gaps == [failed + ":energy", failed + ":energyPenaltyTotal"]
assert len(t.energy_checks) == 207
`, filepath.Join(o.out, "target.json"), result.TargetSHA, path)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("independent target reader: %v: %s", err, output)
		}
	}
	if os.Getenv("GOTRON_BUNDLE_GATE") == "1" {
		checkRejectedBundle(t, o, result)
	}
}

type strictSummary struct {
	Required, Checked, Matched, Unverified, Differences   int
	VMRequired, VMChecked, VMMatched                      int
	ChildKeysRequired, ChildKeysChecked, ChildKeysMatched int
	ChildKeysSHA256                                       string
}

func (s strictSummary) allReceiptsMatched() bool {
	return s.Required == 556 && s.Checked == 556 && s.Matched == 556 &&
		s.VMRequired == 208 && s.VMChecked == 208 && s.VMMatched == 208 && s.Unverified == 0
}

type strictVerdict struct {
	Status, Stage, Reason string
	RepeatMatched         bool
	Bundle                struct{ Scan *scanProof }
	FirstDifference       *struct {
		Index                    *int
		Field, Source, Got, Want string
	}
	Runs []struct {
		Input, SemanticSHA256, DiffSHA256 string
		ExitCode                          int
		Summary                           strictSummary
	}
}

// The exit code is part of the public contract. In particular, a matching
// synthetic replay must still exit 2 (BLOCKED), never 0 (PASS).
func runBundleGate(t *testing.T, o options, result *bundleReceipt, wantExit int) (string, strictVerdict) {
	t.Helper()
	out := filepath.Join(filepath.Dir(o.out), "strict")
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-B", "../../test/differential/check_contract_signoff.py",
		"--bundle", o.out, "--bundle-sha256", result.BundleSHA, "--target-sha256", result.TargetSHA,
		"--target", filepath.Join(o.out, "target.json"), "--fixture", filepath.Join(o.out, "block.json"),
		"--parent", filepath.Join(o.handoff, "parent"), "--child", filepath.Join(o.handoff, "child"), "--out", out)
	if o.review != (scanReview{}) {
		cmd.Args = append(cmd.Args, "--scan-dir", o.review.dir, "--scan-archive", o.review.archive,
			"--scan-report-sha256", o.review.pin)
	}
	cmd.Env = append(os.Environ(), "JAVA_TRON_REVISION=", "CHECKPOINT_EXPORTER_REVISION=")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	var verdict strictVerdict
	exit, ok := err.(*exec.ExitError)
	if parseErr := json.Unmarshal(data, &verdict); !ok || exit.ExitCode() != wantExit || parseErr != nil {
		log, _ := os.ReadFile(filepath.Join(out, "stderr.log"))
		t.Fatalf("expected strict gate exit %d, got %v (decode: %v): %.2500s; stderr: %.800s; replay: %.800s", wantExit, err, parseErr, data, stderr.String(), log)
	}
	return out, verdict
}

// A valid handoff does not prove that this synthetic parent can execute
// the block. Exercise both real binaries through the Python strict gate.
func checkRejectedBundle(t *testing.T, o options, result *bundleReceipt) {
	t.Helper()
	out, verdict := runBundleGate(t, o, result, 1)
	if verdict.Status != "FAIL" || verdict.Stage != "replay" ||
		verdict.RepeatMatched || len(verdict.Runs) != 1 || verdict.Runs[0].Summary.Required != 556 ||
		verdict.Runs[0].Summary.Checked != 0 || verdict.Runs[0].Summary.Unverified != 2 ||
		verdict.FirstDifference == nil || verdict.FirstDifference.Index != nil || verdict.FirstDifference.Field != "execution" ||
		!bytes.Contains([]byte(verdict.FirstDifference.Got), []byte("ALLOW_TRANSACTION_FEE_POOL")) {
		t.Fatalf("expected native replay rejection after bundle and preflight: %+v first=%+v", verdict, verdict.FirstDifference)
	}
	t.Logf("strict control rejected (no execution credit): %.400s", read(t, filepath.Join(out, "stderr.log")))
	absent(t, filepath.Join(out, "repeat"))
}

func TestBundleFileBoundary(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("not a fixture")
	path := filepath.Join(dir, "block.json")
	files := map[string][]byte{"block.json": payload}
	check := func() error { return compareBundle(t.Context(), dir, files, digest(payload)) }
	wantFailure(t, check(), "missing bundle files")
	other := filepath.Join(t.TempDir(), "other")
	must(t, os.WriteFile(other, payload, 0400))
	must(t, os.Symlink(other, path))
	wantFailure(t, check(), "sealed regular")
	must(t, os.Rename(path, other+".sym"))
	must(t, os.Link(other, path))
	wantFailure(t, check(), "sealed regular")
	must(t, os.WriteFile(filepath.Join(dir, "extra"), payload, 0400))
	wantFailure(t, check(), "extra")
	out := filepath.Join(t.TempDir(), "incomplete")
	if err := publishBundle(t.Context(), out, files, digest(payload), payload); err == nil {
		t.Fatal("invalid on-disk fixture accepted")
	}
	absent(t, filepath.Join(out, "bundle.json"))
}
