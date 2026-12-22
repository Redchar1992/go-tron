//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

func TestCheckpointScanHandoff(t *testing.T) {
	o, review := bundleControl(t, completeBlock)
	built, err := run(t.Context(), o)
	must(t, err)
	bundle := built.(*bundleReceipt)
	verify := options{verifyBundle: o.out, expect: bundle.BundleSHA, handoff: o.handoff, review: review}

	// Include the raw archive in the before/after physical checksums.
	must(t, os.Chmod(review.archive, 0500))
	t.Cleanup(func() { must(t, os.Chmod(review.archive, 0700)) })
	inventory := func() [4]databaseDigest {
		t.Helper()
		var result [4]databaseDigest
		for i, path := range []string{review.archive, review.dir, o.out, o.handoff} {
			tree, err := lockTree(t.Context(), path)
			must(t, err)
			result[i], err = tree.checksum(t.Context())
			tree.close()
			must(t, err)
		}
		return result
	}
	before := inventory()
	got, err := run(t.Context(), verify)
	must(t, err)
	r := got.(*bundleReceipt)
	if r.Status != "BUNDLE_VERIFIED" || r.BundleSHA != bundle.BundleSHA || r.Scan == nil || r.Scan.Status != "SCAN_VERIFIED" ||
		r.Scan.Transactions != 556 || r.Scan.Scanned != 1 || r.Scan.Eligible != 1 || r.Scan.ReportSHA != review.pin ||
		r.Scan.BlockSHA != digest(read(t, filepath.Join(o.out, "child.pb"))) ||
		r.Scan.ReceiptsSHA != digest(read(t, filepath.Join(o.out, "receipts.json"))) || inventory() != before {
		t.Fatalf("incorrect or mutating review: %+v", r.Scan)
	}
	t.Logf("read-only review: %s, %d ordered transactions, four unchanged input trees", r.Scan.Status, r.Scan.Transactions)

	reject := func(t *testing.T, bad options, want string, exit int) {
		t.Helper()
		got, err := run(t.Context(), bad)
		wantFailure(t, err, want)
		var buf bytes.Buffer
		if code := printScan(&buf, got, err); code != exit {
			t.Fatalf("expected exit %d, got %d: %s", exit, code, buf.String())
		}
	}
	t.Run("no fallback or writes", func(t *testing.T) {
		bad := verify
		bad.review.pin = ""
		reject(t, bad, "together", 2)
		bad = verify
		bad.review.pin = verify.expect
		reject(t, bad, "report SHA-256", 1)
		bad = verify
		bad.review.archive = filepath.Join(t.TempDir(), "missing")
		reject(t, bad, "missing scan input", 2)
		bad = verify
		bad.out = filepath.Join(t.TempDir(), "forbidden")
		reject(t, bad, "use only", 1)
		absent(t, bad.out)
		bad = o
		bad.review = review
		bad.out = filepath.Join(t.TempDir(), "forbidden")
		reject(t, bad, "read-only", 1)
		absent(t, bad.out)
	})
	t.Run("different published scan rows", func(t *testing.T) {
		bad := verify
		bad.review.dir = t.TempDir()
		must(t, writeNew(filepath.Join(bad.review.dir, "report.json"), read(t, filepath.Join(review.dir, "report.json"))))
		must(t, writeNew(filepath.Join(bad.review.dir, "scan.json"), []byte("{}")))
		must(t, os.Chmod(bad.review.dir, 0500))
		t.Cleanup(func() { must(t, os.Chmod(bad.review.dir, 0700)) })
		reject(t, bad, "published scan.json differs", 1)
	})
	t.Run("reordered txIDs even under a fresh pin", func(t *testing.T) {
		bad := verify
		var report scanReport
		must(t, json.Unmarshal(read(t, filepath.Join(review.dir, "report.json")), &report))
		ids := report.Candidate.TxIDs
		ids[3], ids[4] = ids[4], ids[3]
		wantFailure(t, report.checkChild(read(t, filepath.Join(o.out, "child.pb"))), "txID at index 3")
		raw := pretty(t, report)
		bad.review.dir = t.TempDir()
		bad.review.pin = digest(raw)
		must(t, writeNew(filepath.Join(bad.review.dir, "report.json"), raw))
		must(t, writeNew(filepath.Join(bad.review.dir, "scan.json"), read(t, filepath.Join(review.dir, "scan.json"))))
		must(t, os.Chmod(bad.review.dir, 0500))
		t.Cleanup(func() { must(t, os.Chmod(bad.review.dir, 0700)) })
		reject(t, bad, "rescanned interval differs", 1)
	})
	// Each replacement is independently scannable and even generates the
	// SAME scan.json counters. The stronger report and the frozen pair are
	// both needed to reject these substitutions.
	for _, tc := range []struct{ name, want string }{
		{"source timestamp", "capture plan differs"},
		{"solid height", "bundle selection"},
		{"HTTP whitespace", "HTTP receipt bytes differ"},
		{"different witness signature", "native signed child bytes differ"},
		{"different bridge signature", "differs from frozen scan precheck"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string][]byte{}
			for _, name := range []string{"registration.json", "solid.json", "3.pb", "3.receipts.json", "4.pb"} {
				files[name] = read(t, filepath.Join(review.archive, name))
			}
			var plan replay.CheckpointScanPlan
			var solid solidRecord
			must(t, json.Unmarshal(files["registration.json"], &plan))
			must(t, json.Unmarshal(files["solid.json"], &solid))
			switch tc.name {
			case "source timestamp":
				plan.Source.Timestamp--
				files["registration.json"] = pretty(t, plan)
				solid.RegistrationSHA = digest(files["registration.json"])
			case "solid height":
				var original scanReport
				must(t, json.Unmarshal(read(t, filepath.Join(review.dir, "report.json")), &original))
				solid.Solid = original.Candidate.Child
				solid.BlockSHA = digest(files["3.pb"])
			case "HTTP whitespace":
				files["3.receipts.json"] = append(files["3.receipts.json"], ' ')
			case "different witness signature", "different bridge signature":
				name := "3.pb"
				if tc.name == "different bridge signature" {
					name = "4.pb"
				}
				var b core.Block
				must(t, proto.Unmarshal(files[name], &b))
				signer, err := crypto.NewBlockSignerHex(fmt.Sprintf("%064x", 9))
				must(t, err)
				hash, err := block.HeaderRawHash(b.BlockHeader.RawData)
				must(t, err)
				b.BlockHeader.WitnessSignature, err = signer.Sign(hash)
				must(t, err)
				files[name] = encode(t, &b)
				solid.BlockSHA = digest(files["4.pb"])
			}
			files["solid.json"] = pretty(t, solid)
			alternate := scanOptions(t, files)
			scanOutput(t, alternate, 0, "CANDIDATE")
			if !bytes.Equal(read(t, filepath.Join(review.dir, "scan.json")), read(t, filepath.Join(alternate.out, "scan.json"))) {
				t.Fatal("control must preserve the scan counters and IDs")
			}
			bad := verify
			bad.review.archive = alternate.scan
			if tc.name == "HTTP whitespace" {
				reject(t, bad, "rescanned interval differs", 1)
			}
			bad.review.dir = alternate.out
			bad.review.pin = digest(read(t, filepath.Join(alternate.out, "report.json")))
			reject(t, bad, tc.want, 1)
		})
	}
}
