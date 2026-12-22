//go:build linux || darwin

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/tools/jtron-oracle/trace"
)

// The external recipe pin selects the block AND the independent inputs.
// The handoff in turn commits to the plan, native manifest, both databases
// and the exact trace. No paths or wall-clock fields enter the bundle.
type bundleRecipe struct {
	Version     int                        `json:"schemaVersion"`
	ParentID    string                     `json:"parentID"`
	ChildID     string                     `json:"childID"`
	HandoffSHA  string                     `json:"handoffSHA256"`
	ReceiptsSHA string                     `json:"receiptArchiveSHA256"`
	Selection   replay.CheckpointSelection `json:"selection"`
}

type bundleFile struct {
	Bytes int    `json:"bytes"`
	SHA   string `json:"sha256"`
}

type bundleManifest struct {
	Version   int                   `json:"schemaVersion"`
	Network   string                `json:"network"`
	ParentID  string                `json:"parentID"`
	ChildID   string                `json:"childID"`
	ParentDB  databaseDigest        `json:"parentDatabase"`
	ChildDB   databaseDigest        `json:"childDatabase"`
	RecipeSHA string                `json:"recipeSHA256"`
	TargetSHA string                `json:"targetSHA256"`
	Files     map[string]bundleFile `json:"files"`
}

type bundleReceipt struct {
	Status    string     `json:"status"`
	ChildID   string     `json:"childID"`
	BundleSHA string     `json:"bundleSHA256"`
	TargetSHA string     `json:"targetSHA256"`
	Files     int        `json:"files"`
	Scan      *scanProof `json:"scan,omitempty"`
}

func runBundle(ctx context.Context, o options) (*bundleReceipt, error) {
	verify := o.verifyBundle != ""
	if o.handoff == "" || o.file != "" || o.traceFile != "" || o.probes != "" ||
		o.source != "" || o.java != "" || o.jar != "" || o.config != "" || o.execute || o.inspect ||
		(verify && (o.bundle != "" || o.out != "")) || (!verify && o.out == "") {
		return nil, errors.New("use only -handoff, -expect-sha256 and either -bundle DIR -out NEW or -verify-bundle DIR")
	}
	dir, pin := o.bundle, o.expect
	if verify {
		dir = o.verifyBundle
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || (verify && st.Mode().Perm()&0222 != 0) {
		return nil, errors.New("expected an input directory or sealed published bundle")
	}
	if verify {
		var m bundleManifest
		if err := readPinned(filepath.Join(dir, "bundle.json"), pin, &m); err != nil {
			return nil, err
		}
		pin = m.RecipeSHA
	} else {
		for _, protected := range []string{dir, o.handoff} {
			if err := o.newOutput(protected); err != nil {
				return nil, err
			}
		}
	}

	var scan *scanReport
	if o.review != (scanReview{}) {
		scan, err = o.review.rescan(ctx)
		if err != nil {
			return nil, err
		}
	}
	files, m, err := rebuildBundle(ctx, dir, o.handoff, pin, scan)
	if err != nil {
		return nil, err
	}
	marker, err := canonicalJSON(m)
	if err != nil {
		return nil, err
	}
	result := &bundleReceipt{Status: "BUNDLED", ChildID: m.ChildID, BundleSHA: digest(marker),
		TargetSHA: m.TargetSHA, Files: len(files) + 1}
	if verify {
		if result.BundleSHA != o.expect {
			return nil, errors.New("rebuilt bundle manifest differs from trusted pin")
		}
		files["bundle.json"] = marker
		if err := compareBundle(ctx, dir, files, m.TargetSHA); err != nil {
			return nil, err
		}
		if scan != nil {
			// The native checksums may take hours. Recheck the sealed
			// markers before returning a receipt for this pair of pins.
			if err := o.review.recheck(ctx, scan); err != nil {
				return nil, err
			}
			result.Scan = scan.proof("SCAN_VERIFIED")
		}
		result.Status = "BUNDLE_VERIFIED"
	} else if err := publishBundle(ctx, o.out, files, m.TargetSHA, marker); err != nil {
		return nil, err
	}
	return result, nil
}

// Only the five original bundle inputs are seeds. An independent scan, if
// requested, is a constraint, never a substitute for a missing bundle file.
func rebuildBundle(ctx context.Context, dir, frozen, pin string, scan *scanReport) (map[string][]byte, *bundleManifest, error) {
	files := make(map[string][]byte)
	var recipe bundleRecipe
	var err error
	files["recipe.json"], err = pinnedBytes(ctx, filepath.Join(dir, "recipe.json"), pin, &recipe)
	if err != nil {
		return nil, nil, err
	}
	var saved handoffReport
	files["handoff.json"], err = pinnedBytes(ctx, filepath.Join(dir, "handoff.json"), recipe.HandoffSHA, &saved)
	if err != nil {
		return nil, nil, err
	}
	if recipe.Version != 1 || saved.Status != "HANDOFF_OK" || saved.Trace == nil ||
		saved.Plan.Parent.ID != recipe.ParentID || saved.Plan.Child.ID != recipe.ChildID ||
		recipe.Selection.FirstEligibleID != recipe.ChildID || recipe.Selection.SourceHeight != saved.Plan.Source.Number {
		return nil, nil, errors.New("recipe requires a matching traced HANDOFF_OK and selection")
	}
	files["plan.json"], err = canonicalJSON(saved.Plan)
	if err != nil {
		return nil, nil, err
	}
	p, err := parsePlan(files["plan.json"])
	if err != nil {
		return nil, nil, err
	}
	for _, input := range []struct{ name, sha string }{
		{"receipts.json", recipe.ReceiptsSHA}, {"scan.json", recipe.Selection.ScanSHA256},
	} {
		raw, err := readSealed(ctx, filepath.Join(dir, input.name), "JSON", 32<<20)
		if err != nil {
			return nil, nil, err
		}
		if digest(raw) != input.sha {
			return nil, nil, fmt.Errorf("SHA-256 mismatch for %s", input.name)
		}
		files[input.name] = raw
	}
	if scan != nil {
		if err := scan.checkCapture(p, recipe, files); err != nil {
			return nil, nil, err
		}
	}
	// Recheck the native databases, not exported admission probes. Extract
	// the actual signed bytes before closing the locked snapshots.
	o := options{handoff: frozen, expect: saved.ManifestSHA, traceFile: filepath.Join(dir, "trace.json")}
	var blocks [2][]byte
	actual, err := verifyFrozen(ctx, o, p, &blocks)
	if err != nil {
		return nil, nil, err
	}
	actual.Exported = saved.Exported // this run never publishes probe read sets
	if !reflect.DeepEqual(actual, &saved) {
		return nil, nil, errors.New("native observations differ from pinned handoff")
	}
	files["parent.pb"], files["child.pb"] = blocks[0], blocks[1]
	if scan != nil {
		if err := scan.checkChild(blocks[1]); err != nil {
			return nil, nil, err
		}
	}
	var native report
	files["native-manifest.json"], err = pinnedBytes(ctx, filepath.Join(frozen, "manifest.json"), saved.ManifestSHA, &native)
	if err != nil {
		return nil, nil, err
	}
	files["trace.json"], err = readTrace(ctx, o.traceFile, actual.Trace)
	if err != nil {
		return nil, nil, err
	}
	obs, err := observations(files["trace.json"])
	if err != nil {
		return nil, nil, err
	}
	files["block.json"], files["target.json"], err = replay.BuildCheckpointFixture(replay.CheckpointInputs{
		Source: p.Source, Selection: recipe.Selection, RecipeSHA256: pin,
		Parent: blocks[0], Child: blocks[1], Scan: files["scan.json"], Receipts: files["receipts.json"], Observations: obs,
	})
	if err != nil {
		return nil, nil, err
	}
	// Older frozen pairs have no precheck. A sender's precheck constrains
	// subsequent packaging, but it can never issue a SCAN_VERIFIED receipt.
	if pre := native.Scan; pre != nil {
		if pre.ScanSHA != recipe.Selection.ScanSHA256 || pre.ReceiptsSHA != recipe.ReceiptsSHA ||
			(scan != nil && *pre != *scan.proof("SCAN_PRECHECKED")) {
			return nil, nil, errors.New("bundle or independent scan differs from frozen scan precheck")
		}
	}
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf) // fixed empty name, zero timestamp
	if _, err := z.Write(files["receipts.json"]); err != nil {
		return nil, nil, err
	}
	if err := z.Close(); err != nil {
		return nil, nil, err
	}
	files["block.receipts.json.gz"] = buf.Bytes()
	m := &bundleManifest{Version: 1, Network: p.Network, ParentID: p.Parent.ID, ChildID: p.Child.ID,
		ParentDB: actual.ParentDB, ChildDB: actual.ChildDB, RecipeSHA: pin, TargetSHA: digest(files["target.json"]),
		Files: make(map[string]bundleFile)}
	for name, raw := range files {
		m.Files[name] = bundleFile{len(raw), digest(raw)}
	}
	return files, m, ctx.Err()
}

// Only called on the exact bytes checked by trace.Verify against both tips.
func observations(raw []byte) ([]replay.CheckpointObservation, error) {
	var b trace.Block
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	out := make([]replay.CheckpointObservation, len(b.Transactions))
	for i, tx := range b.Transactions {
		encoded, err := hex.DecodeString(tx.Info)
		if err != nil {
			return nil, err
		}
		info := new(core.TransactionInfo)
		if err := proto.Unmarshal(encoded, info); err != nil {
			return nil, err
		}
		out[i].Info = info
		if tx.State == "NATIVE" {
			continue
		}
		writes := make(map[string]map[string]string)
		for _, w := range tx.Writes {
			if writes[w.Address] == nil {
				writes[w.Address] = make(map[string]string)
			}
			writes[w.Address][w.Slot] = w.After
		}
		out[i].Writes = writes // explicit {} includes rollback and empty commits
	}
	return out, nil
}
