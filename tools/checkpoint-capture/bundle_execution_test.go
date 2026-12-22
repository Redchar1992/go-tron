//go:build linux || darwin

package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Redchar1992/go-tron/internal/node"
)

func TestBundleStrictExecution(t *testing.T) {
	o, review := bundleControl(t, completeBlock)
	built, err := run(t.Context(), o)
	must(t, err)
	result := built.(*bundleReceipt)
	if os.Getenv("GOTRON_BUNDLE_GATE") == "1" {
		o.review = review
		checkStrictRepeat(t, o, result)
		return
	}
	// Keep the Go-only suite useful without Python or subprocess builds.
	r, err := node.CheckpointReplayWithTarget(filepath.Join(o.out, "block.json"), filepath.Join(o.handoff, "parent"), filepath.Join(o.handoff, "child"), "", result.TargetSHA)
	if err != nil {
		if r != nil {
			t.Logf("first divergences: %+v", r.Divergences[:min(5, len(r.Divergences))])
		}
		t.Fatal(err)
	}
	checkExecution(t, r)
}

func checkStrictRepeat(t *testing.T, o options, result *bundleReceipt) {
	t.Helper()
	out, v := runBundleGate(t, o, result, 2)
	if v.Status != "BLOCKED" || v.Stage != "evidence" || v.Reason != "independent source, finality and real capture review required" ||
		!v.RepeatMatched || v.FirstDifference != nil || len(v.Runs) != 2 {
		t.Fatalf("matching synthetic data must remain BLOCKED: %+v", v)
	}
	if proof := v.Bundle.Scan; proof == nil || proof.Status != "SCAN_VERIFIED" || proof.ReportSHA != o.review.pin || proof.Transactions != 556 {
		t.Fatalf("missing fresh scan verification in verdict: %+v", proof)
	}
	first, repeat := v.Runs[0], v.Runs[1]
	if first.Input != "leveldb" || repeat.Input != "readset" || first.ExitCode != 0 || repeat.ExitCode != 0 ||
		len(first.SemanticSHA256) != 64 || first.SemanticSHA256 != repeat.SemanticSHA256 ||
		first.DiffSHA256 != repeat.DiffSHA256 || first.Summary != repeat.Summary {
		t.Fatalf("inconsistent strict runs: %+v", v.Runs)
	}
	s := first.Summary
	if !s.allReceiptsMatched() || s.Differences != 0 ||
		s.ChildKeysChecked != s.ChildKeysRequired || s.ChildKeysMatched != s.ChildKeysRequired {
		t.Fatalf("incomplete strict comparison: %+v", s)
	}
	var parentExport, childExport string
	for i, dir := range []string{out, filepath.Join(out, "repeat")} {
		var probe node.CheckpointInputs
		must(t, json.Unmarshal(read(t, filepath.Join(dir, "preflight.json")), &probe))
		if probe.Parent == nil || probe.Child == nil || probe.Parent.Format != v.Runs[i].Input || probe.Child.Format != v.Runs[i].Input {
			t.Fatalf("unexpected preflight sources at run %d: %+v", i, probe)
		}
		if i == 1 && (probe.Parent.ReadSetSHA256+".readset.json.gz" != parentExport || probe.Child.ReadSetSHA256+".readset.json.gz" != childExport) {
			t.Fatal("second preflight did not reopen both first-run exports")
		}
		var report node.CheckpointReport
		must(t, json.Unmarshal(read(t, filepath.Join(dir, "report.json")), &report))
		checkExecution(t, &report)
		parentExport, childExport = filepath.Base(report.ParentReadSet), filepath.Base(report.ChildReadSet)
		if digest(read(t, filepath.Join(dir, "diff.json"))) != first.DiffSHA256 ||
			s.ChildKeysRequired != report.ChildKeysRequired || s.ChildKeysSHA256 != report.ChildKeysSHA256 {
			t.Fatalf("run %d artifacts differ from the verdict", i)
		}
	}
	t.Logf("%s: %s, leveldb/readset matched; no source or finality credit", v.Status, v.Bundle.Scan.Status)
}

func TestBundleStrictChildMismatch(t *testing.T) {
	if os.Getenv("GOTRON_BUNDLE_GATE") != "1" {
		t.Skip("requires the Python gate and both Go binaries")
	}
	o, _ := bundleControl(t, wrongReceiverBalance)
	built, err := run(t.Context(), o)
	must(t, err)
	out, v := runBundleGate(t, o, built.(*bundleReceipt), 1)
	// Rebuild all pins over this pair. The one-SUN difference must be
	// found by execution, not a stale digest, receipt mismatch or preflight.
	d := v.FirstDifference
	field := "postState:" + hex.EncodeToString(append([]byte("a/"), controlAddress(0x81)...))
	if v.Status != "FAIL" || v.Stage != "replay" || v.RepeatMatched || len(v.Runs) != 1 ||
		d == nil || d.Index != nil || d.Source != "nativeChild" || d.Field != field || d.Got == d.Want {
		t.Fatalf("expected a native receiver mismatch: %+v first=%+v", v, d)
	}
	s := v.Runs[0].Summary
	if !s.allReceiptsMatched() || s.Differences != 1 || s.ChildKeysRequired <= 557 ||
		s.ChildKeysChecked != s.ChildKeysRequired || s.ChildKeysMatched != s.ChildKeysRequired-1 {
		t.Fatalf("unexpected child comparison: %+v", s)
	}
	absent(t, filepath.Join(out, "repeat"))
	t.Logf("rejected despite %d matching receipts: %d/%d child keys matched, first=%s", s.Matched, s.ChildKeysMatched, s.ChildKeysRequired, d.Field)
}

func checkExecution(t *testing.T, r *node.CheckpointReport) {
	t.Helper()
	if r.AcceptedTransactions != 556 || r.BillsMatched != 556 || r.Matched != 208 || r.Unverified != 0 ||
		r.TransactionIndex == nil || r.TransactionIndex.ChildRowsMatched != 557 || len(r.Transactions) != 556 ||
		r.ChildKeysRequired <= 557 || r.ChildKeysMatched != r.ChildKeysRequired || len(r.ChildKeysSHA256) != 64 {
		t.Fatalf("incomplete replay: accepted=%d bills=%d vm=%d unverified=%d index=%+v child=%d/%d", r.AcceptedTransactions, r.BillsMatched, r.Matched, r.Unverified, r.TransactionIndex, r.ChildKeysMatched, r.ChildKeysRequired)
	}
	if r.ReceiptOracle == nil || r.ReceiptOracle.Storage == nil || r.ReceiptOracle.Storage.WithWrites != 1 || r.ReceiptOracle.Storage.Empty != 207 || r.ReceiptOracle.Storage.Unknown != 0 {
		t.Fatal("missing explicit storage evidence")
	}
	commit, revert, ret := r.Transactions[0], r.Transactions[1], r.Transactions[2]
	if commit.State != "COMMIT" || len(commit.Writes) != 1 || commit.Writes[0].After != fmt.Sprintf("%064x", 2) ||
		len(commit.Logs) != 1 || commit.Logs[0].Data != "07" || revert.State != "REVERT" || revert.EnergyFee != 2_001_200 ||
		len(revert.Writes) != 0 || len(revert.Logs) != 0 || ret.Return != fmt.Sprintf("%064x", 42) {
		t.Fatalf("unexpected applied receipts: %+v %+v %+v", commit, revert, ret)
	}
	if r.Settlement == nil || r.Settlement.Rewards == nil || r.Settlement.Stats == nil {
		t.Fatal("missing native settlement")
	}
	pay, stats := r.Settlement.Rewards, r.Settlement.Stats
	if pay.Candidates != 28 || pay.Standby != 2 || pay.Votes != 3 || pay.AllowanceSun != 25_600_000 || pay.VoterSun != 102_400_000 ||
		stats.SolidHeight != 1 || stats.NextFilledIndex != 0 || stats.MissedSlots != 0 {
		t.Fatalf("incorrect rewards or production: %+v %+v", pay, stats)
	}
	var net, energy, multi int64
	for _, tx := range r.Transactions {
		net += tx.NetFee
		energy += tx.EnergyFee
		multi += tx.MultiSignFee
	}
	if net <= 0 || energy != 4_409_100 || multi != 556 {
		t.Fatalf("unexpected charges: net=%d energy=%d multisig=%d", net, energy, multi)
	}
	deltas := map[string]int64{"BURN_TRX_AMOUNT": net + energy + multi, "TOTAL_TRANSACTION_COST": net, "TOTAL_CREATE_ACCOUNT_COST": 0}
	for _, counter := range r.NativeFeeCounters {
		if v, ok := deltas[counter.Property]; !ok || counter.GoChildSun != counter.NativeChildSun || counter.GoChildSun-counter.ParentSun != v {
			t.Fatalf("wrong fee stock: %+v", counter)
		}
		delete(deltas, counter.Property)
	}
	if len(deltas) != 0 {
		t.Fatalf("missing fee stocks: %v", deltas)
	}
	t.Logf("synthetic: bills=%d VM=%d keys=%d/%d net=%d energy=%d multisig=%d SUN", r.BillsMatched, r.Matched, r.ChildKeysMatched, r.ChildKeysRequired, net, energy, multi)
}
