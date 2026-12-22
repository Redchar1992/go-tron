//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/tools/jtron-oracle/trace"
)

func TestCheckpointScanOriginalTarget(t *testing.T) {
	const path = "../../test/differential/testdata/contract_block"
	raw := read(t, path+".target.json")
	var target fixedTarget
	must(t, json.Unmarshal(raw, &target))
	_, child, err := replay.LoadPinnedCheckpoint(path+".json", digest(raw))
	must(t, err)
	if child.BlockHeader.RawData.Version != originalTarget.ChildVersion {
		t.Fatal("fixed version differs from the pinned original child")
	}
	p := &plan{Parent: target.Parent, Child: target.Child}
	var review scanReview
	scan, err := review.preflight(t.Context(), p, originalTarget)
	must(t, err)
	if scan != nil {
		t.Fatal("original target acquired a scan receipt")
	}
	p.TraceRevision, p.TraceHookSHA = trace.Compat, trace.HookSHA256()
	_, err = review.preflight(t.Context(), p, originalTarget)
	wantFailure(t, err, "child #86495208: trace source does not cover block version 37")
	p.TraceRevision = trace.Target
	_, err = review.preflight(t.Context(), p, originalTarget)
	must(t, err)
	for _, tip := range []*checkpoint.Anchor{&p.Parent, &p.Child} {
		tip.Timestamp++
		_, err = review.preflight(t.Context(), p, originalTarget)
		wantFailure(t, err, "missing scan input")
		tip.Timestamp--
	}
	// An explicit review request cannot silently fall back, even here.
	review.dir = t.TempDir()
	_, err = review.preflight(t.Context(), p, originalTarget)
	wantFailure(t, err, "together")
}

// Re-sign the synthetic H and rebuild its solid bridge for each version.
// Only H's version varies; using the parent, bridge or schema would miss it.
func TestCheckpointScanTraceVersions(t *testing.T) {
	o, p, _ := preparedCapture(t, completeBlock)
	body := read(t, filepath.Join(o.review.archive, "3.pb"))
	http := read(t, filepath.Join(o.review.archive, "3.receipts.json"))
	signer, err := crypto.NewBlockSignerHex(fmt.Sprintf("%064x", 2))
	must(t, err)
	for _, tc := range []struct {
		version  int32
		revision string
		allowed  bool
	}{
		{0, trace.Compat, true}, {35, trace.Compat, true}, {36, trace.Compat, false},
		{36, trace.Target, true}, {37, trace.Target, true}, {38, trace.Target, false},
		{-1, trace.Target, false},
	} {
		t.Run(fmt.Sprintf("v%d/%s", tc.version, tc.revision[:9]), func(t *testing.T) {
			var child core.Block
			must(t, proto.Unmarshal(body, &child))
			child.BlockHeader.RawData.Version = tc.version
			hash, err := block.HeaderRawHash(child.BlockHeader.RawData)
			must(t, err)
			child.BlockHeader.WitnessSignature, err = signer.Sign(hash)
			must(t, err)
			id, err := block.ID(&child)
			must(t, err)
			args, plan := o, p
			plan.Child.ID, plan.TraceRevision = fmt.Sprintf("%x", id), tc.revision
			args.file = filepath.Join(t.TempDir(), "plan.json")
			savePlan(t, args, plan)
			_, args.review = scanControl(t, p.Source, plan.Child, encode(t, &child), http)
			args.execute = false
			got, err := run(t.Context(), args)
			if tc.allowed {
				must(t, err)
				r := got.(*report)
				if r.Status != "PLANNED" || r.Scan == nil || r.Scan.ReportSHA != args.review.pin || *r.Plan != plan {
					t.Fatalf("wrong trace plan: %+v", r)
				}
			} else {
				wantFailure(t, err, fmt.Sprintf("does not cover block version %d", tc.version))
			}
			absent(t, args.out)
		})
	}
}

// Move S back one block for a real signed bridge into H-1. This makes the
// source, parent and child checks separately observable. No JVM or peers.
func TestCheckpointScanPreflight(t *testing.T) {
	o, p, _ := preparedCapture(t, completeBlock)
	later := o.review
	base := filepath.Dir(o.file)
	db, err := checkpoint.Open(o.source, p.Parent)
	must(t, err)
	parent, err := db.TipBlockBytes()
	must(t, err)
	must(t, db.Close())
	o.source = filepath.Join(base, "1")
	src, err := checkpoint.InspectLevelDB(o.source)
	must(t, err)
	p.Source = src.Anchor
	files := map[string][]byte{"registration.json": pretty(t, scanPlan(p.Source)), "2.pb": parent}
	for _, name := range []string{"3.pb", "3.receipts.json", "4.pb"} {
		files[name] = read(t, filepath.Join(later.archive, name))
	}
	var solid solidRecord
	must(t, json.Unmarshal(read(t, filepath.Join(later.archive, "solid.json")), &solid))
	solid.RegistrationSHA = digest(files["registration.json"])
	files["solid.json"] = pretty(t, solid)
	first := scanOptions(t, files)
	selected := scanOutput(t, first, 0, "CANDIDATE")
	o.review = scanReview{dir: first.out, archive: first.scan, pin: digest(read(t, filepath.Join(first.out, "report.json")))}

	// Record even a -version invocation outside the proposed output tree.
	launcher := strings.Replace(fakeJava, "set -eu", "set -eu\necho \"$1\" >> \"$(dirname \"$0\")/launches\"", 1)
	must(t, os.WriteFile(o.java, []byte(launcher), 0700))
	p.JavaSHA, p.TraceRevision, p.TraceHookSHA = digest([]byte(launcher)), "", ""
	savePlan(t, o, p)
	launches := filepath.Join(base, "launches")
	dry := o
	dry.execute = false
	got, err := run(t.Context(), dry)
	must(t, err)
	r := got.(*report)
	if r.Status != "PLANNED" || r.Source.Anchor != p.Source || !r.Parent.Launch ||
		r.Scan == nil || r.Scan.Status != "SCAN_PRECHECKED" || r.Scan.ReportSHA != o.review.pin ||
		r.Scan.ArchiveSHA != selected.ArchiveSHA256 || r.Scan.BlockSHA != digest(files["3.pb"]) || r.Scan.Transactions != 556 {
		t.Fatalf("bad dry run: %+v", r.Scan)
	}
	absent(t, o.out)
	absent(t, launches)

	reject := func(t *testing.T, bad options, want string, exit int) {
		t.Helper()
		out, err := run(t.Context(), bad)
		wantFailure(t, err, want)
		var buf bytes.Buffer
		if code := printScan(&buf, out, err); code != exit {
			t.Fatalf("expected exit %d, got %d: %s", exit, code, buf.String())
		}
		absent(t, bad.out)
		absent(t, launches)
	}
	for _, tc := range []struct {
		name, want string
		exit       int
	}{
		{"no review", "together", 2}, {"partial review", "together", 2}, {"wrong pin", "report SHA-256", 1},
		{"wrong native tip", "source tip differs", 1}, {"wrong registration", "capture plan differs", 1},
		{"wrong parent", "capture plan differs", 1}, {"wrong child", "capture plan differs", 1},
		{"incompatible overlay", "child #3: trace source does not cover block version 37", 1},
		{"missing bridge", "height 2", 2}, {"replaced HTTP", "rescanned interval differs", 1},
		{"inside archive", "outside", 1}, {"inside result", "outside", 1},
		{"inspect", "scan review requires", 1}, {"publish scan", "scan review requires", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad, plan := o, p
			switch tc.name {
			case "no review":
				bad.review = scanReview{}
			case "partial review":
				bad.review.archive = ""
			case "wrong pin":
				bad.review.pin = selected.ScanSHA256
			case "wrong native tip":
				plan.Source.Timestamp++
			case "wrong registration":
				bad.review = later // valid scan of the same child from a different S
			case "wrong parent":
				plan.Parent.Timestamp++
			case "wrong child":
				plan.Child.ID = fmt.Sprintf("%016x%048x", 3, 123)
			case "incompatible overlay":
				plan.TraceRevision, plan.TraceHookSHA = trace.Compat, trace.HookSHA256()
				// The saved report alone is not a source of version evidence.
				wantFailure(t, selected.checkPlan(&plan), "missing child header version")
			case "missing bridge", "replaced HTTP":
				changed := make(map[string][]byte)
				for name, raw := range files {
					changed[name] = raw
				}
				if tc.name == "missing bridge" {
					delete(changed, "2.pb")
				} else {
					changed["3.receipts.json"] = append(bytes.Clone(files["3.receipts.json"]), ' ')
				}
				bad.review.archive = scanOptions(t, changed).scan
			case "inside archive":
				alias := filepath.Join(t.TempDir(), "alias")
				must(t, os.Symlink(o.review.archive, alias))
				bad.out = filepath.Join(alias, "new")
			case "inside result":
				bad.out = filepath.Join(o.review.dir, "new")
			case "inspect":
				bad.inspect, bad.execute = true, false
			case "publish scan":
				bad.scan = o.review.archive
			}
			if plan != p {
				bad.file = filepath.Join(t.TempDir(), "bad.json")
				savePlan(t, bad, plan)
			}
			reject(t, bad, tc.want, tc.exit)
			if tc.name == "wrong child" || tc.name == "no review" || tc.name == "incompatible overlay" {
				bad.execute = false
				reject(t, bad, tc.want, tc.exit)
			}
		})
	}
	got, err = run(t.Context(), o)
	must(t, err)
	frozen := got.(*report)
	if frozen.Status != "FROZEN" || frozen.Scan == nil || *frozen.Scan != *r.Scan ||
		string(read(t, launches)) != "-version\n-jar\n-jar\n" {
		t.Fatalf("wrong capture evidence: %+v", frozen.Scan)
	}
	t.Logf("S=%d H=%d, %d signed transactions: dry run and two-stage freeze agree", p.Source.Number, p.Child.Number, r.Scan.Transactions)
}

func TestCheckpointScanFreezeRejectsDrift(t *testing.T) {
	o, p, _ := preparedCapture(t, completeBlock)
	base := filepath.Dir(o.file)
	t.Run("same ID but different signed child", func(t *testing.T) {
		var b core.Block
		must(t, proto.Unmarshal(read(t, filepath.Join(o.review.archive, "3.pb")), &b))
		b.BlockHeader.WitnessSignature[0] ^= 1
		child := filepath.Join(base, "3")
		if capsule(t, child, &b) != p.Child {
			t.Fatal("expected unchanged header anchor")
		}
		_, err := run(t.Context(), o)
		wantFailure(t, err, "native signed child bytes differ")
		absent(t, filepath.Join(o.out, "frozen"))
		b.BlockHeader.WitnessSignature[0] ^= 1
		capsule(t, child, &b)
	})
	t.Run("unsealed report before publication", func(t *testing.T) {
		// Change the test-owned scan marker after the child launcher ran.
		o.out = filepath.Join(base, "changed")
		marker := filepath.Join(o.review.dir, "report.json")
		must(t, os.Symlink(marker, filepath.Join(base, "marker")))
		java := append(read(t, o.java), []byte("chmod 600 \"$root/marker\"\n")...)
		must(t, os.WriteFile(o.java, java, 0700))
		p.JavaSHA = digest(java)
		savePlan(t, o, p)
		_, err := run(t.Context(), o)
		wantFailure(t, err, "sealed regular")
		read(t, filepath.Join(o.out, "child", "requested"))
		absent(t, filepath.Join(o.out, "frozen"))
		absent(t, filepath.Join(o.out, ".pending", "manifest.json"))
	})
}
