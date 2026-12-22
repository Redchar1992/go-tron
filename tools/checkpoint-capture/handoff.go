//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/node"
	"github.com/Redchar1992/go-tron/tools/jtron-oracle/trace"
)

type handoffReport struct {
	Status      string          `json:"status"`
	GenesisID   string          `json:"genesisID"`
	ManifestSHA string          `json:"manifestSHA256"`
	Plan        plan            `json:"plan"`
	ParentDB    databaseDigest  `json:"parentDatabase"`
	ChildDB     databaseDigest  `json:"childDatabase"`
	Trace       *trace.Summary  `json:"javaTrace,omitempty"`
	Stores      []string        `json:"requiredStoresOnBoth"`
	Probe       *node.PairProbe `json:"probe"`
	Exported    bool            `json:"probeReadsExported"`
}

func validDigest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32 && hex.EncodeToString(b) == s
}

// The pin must come from outside the directory being checked. Require the
// exact producer wire format too: omitted booleans and duplicate JSON keys
// must not acquire a meaning through Go's zero values or last-key-wins.
func readPinned(path, expected string, into any) error {
	_, err := pinnedBytes(context.Background(), path, expected, into)
	return err
}

func pinnedBytes(ctx context.Context, path, expected string, into any) ([]byte, error) {
	if !validDigest(expected) {
		return nil, errors.New("a trusted lowercase -expect-sha256 is required")
	}
	raw, err := readSealed(ctx, path, "JSON", 1<<20)
	if err != nil {
		return nil, err
	}
	if digest(raw) != expected {
		return nil, fmt.Errorf("SHA-256 mismatch for %s", path)
	}
	if err = json.Unmarshal(raw, into); err != nil {
		return nil, err
	}
	canonical, err := canonicalJSON(into)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(raw, canonical) {
		return nil, fmt.Errorf("noncanonical or incomplete %s", path)
	}
	return raw, nil
}

func canonicalJSON(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func validateFrozen(r *report, p *plan) error {
	if r.Status != "FROZEN" || r.Plan == nil || *r.Plan != *p || r.Source.Anchor != p.Source {
		return errors.New("expected a FROZEN manifest bound to the supplied mainnet plan")
	}
	if !validDigest(p.JavaSHA) || !validDigest(p.JarSHA) || !validDigest(p.ConfigSHA) {
		return errors.New("invalid Java or configuration digest")
	}
	if pre := r.Scan; pre != nil {
		if pre.Status != "SCAN_PRECHECKED" || pre.Eligible <= 0 || pre.Eligible > pre.Scanned || pre.Transactions <= 0 ||
			!validDigest(pre.ReportSHA) || !validDigest(pre.RegistrationSHA) || !validDigest(pre.SolidSHA) ||
			!validDigest(pre.ArchiveSHA) || !validDigest(pre.ScanSHA) || !validDigest(pre.BlockSHA) || !validDigest(pre.ReceiptsSHA) {
			return errors.New("invalid frozen scan precheck")
		}
	}
	if err := checkStage(r.Parent, p.Parent, p.Source != p.Parent); err != nil {
		return fmt.Errorf("parent: %w", err)
	}
	if err := checkStage(r.Child, p.Child, true); err != nil {
		return fmt.Errorf("child: %w", err)
	}
	if r.Parent.Trace != nil || (p.TraceRevision != "") != (r.Child.Trace != nil) ||
		(r.Child.Trace != nil && !validDigest(r.Child.Trace.SHA256)) {
		return errors.New("missing or unexpected Java trace evidence")
	}
	for _, tip := range []*checkpoint.NativeTip{&r.Source, r.Parent.Tip, r.Child.Tip} {
		prev := checkpoint.Anchor{Number: tip.Number - 1, ID: tip.ParentID}
		if tip.FlushedRows < 0 || prev.Validate() != nil || (prev.Number == 0 && prev.ID != checkpoint.MainnetGenesis) {
			return fmt.Errorf("invalid capture observation at %d", tip.Number)
		}
	}
	if (p.Source == p.Parent && r.Source != *r.Parent.Tip) ||
		(p.Parent.Number-p.Source.Number == 1 && r.Parent.Tip.ParentID != p.Source.ID) ||
		r.Child.Tip.ParentID != p.Parent.ID {
		return errors.New("inconsistent source or parent links in frozen manifest")
	}
	return nil
}

func checkStage(s *stage, want checkpoint.Anchor, launch bool) error {
	if s == nil || s.Tip == nil || s.Tip.Anchor != want || s.Launch != launch {
		return errors.New("missing or inconsistent capture stage")
	}
	if launch {
		if s.ExitCode == nil || *s.ExitCode != 0 || !validDigest(s.ConfigSHA) {
			return errors.New("missing successful Java exit or effective config digest")
		}
	} else if s.ExitCode != nil || s.ConfigSHA != "" {
		return errors.New("unexpected Java evidence for an unlaunched stage")
	}
	if s.Database == nil || !validDigest(s.Database.SHA256) || s.Database.Files <= 0 || s.Database.Bytes <= 0 {
		return errors.New("missing frozen database checksum; a fresh capture is required")
	}
	return nil
}

func verifyHandoff(ctx context.Context, o options) (*handoffReport, error) {
	p, err := readPlan(o.file)
	if err != nil {
		return nil, err
	}
	return verifyFrozen(ctx, o, p, nil)
}

func verifyFrozen(ctx context.Context, o options, p *plan, blocks *[2][]byte) (*handoffReport, error) {
	dir, err := filepath.Abs(o.handoff)
	if err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if filepath.Base(dir) != "frozen" || !st.IsDir() || st.Mode().Perm()&0222 != 0 {
		return nil, errors.New("expected the published read-only frozen/ directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if len(entries) != 3 || entries[0].Name() != "child" || !entries[0].IsDir() ||
		entries[1].Name() != "manifest.json" || entries[2].Name() != "parent" || !entries[2].IsDir() {
		return nil, errors.New("expected exactly child/, manifest.json and parent/ in frozen/")
	}
	var frozen report
	if err := readPinned(filepath.Join(dir, "manifest.json"), o.expect, &frozen); err != nil {
		return nil, err
	}
	if err = validateFrozen(&frozen, p); err != nil {
		return nil, err
	}
	if (p.TraceRevision != "") != (o.traceFile != "") {
		return nil, errors.New("supply -trace exactly for a trace-enabled handoff")
	}
	r := &handoffReport{GenesisID: checkpoint.MainnetGenesis, ManifestSHA: o.expect, Plan: *p,
		ParentDB: *frozen.Parent.Database, ChildDB: *frozen.Child.Database}
	o.handoff = dir
	if err := r.probeNative(ctx, &o, &frozen, blocks); err != nil {
		return nil, err
	}
	// A long checksum pass must not silently accept a swapped manifest.
	if err := readPinned(filepath.Join(dir, "manifest.json"), o.expect, &report{}); err != nil {
		return nil, err
	}
	if r.Trace != nil {
		if _, err := readTrace(ctx, o.traceFile, r.Trace); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.Status = "HANDOFF_OK"
	if o.out != "" {
		if err := publishProbes(ctx, o.out, r); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Hold both sets of locks until after any exports. Check required stores and
// the signed inputs before streaming potentially terabytes of data. Publish
// the marker only after both databases have closed successfully.
func (r *handoffReport) probeNative(ctx context.Context, o *options, frozen *report, blocks *[2][]byte) (err error) {
	signer, err := r.Plan.signer()
	if err != nil {
		return err
	}
	var trees [2]*coldTree
	var sources [2]*checkpoint.Snapshot
	for i, name := range []string{"parent", "child"} {
		tree, e := lockTree(ctx, filepath.Join(o.handoff, name))
		if e != nil {
			return e
		}
		defer tree.close()
		trees[i] = tree
		want := []checkpoint.Anchor{r.Plan.Parent, r.Plan.Child}[i]
		s, e := checkpoint.Open(tree.dir, want)
		if e != nil {
			return fmt.Errorf("%s: %w", name, e)
		}
		defer func() { err = errors.Join(err, s.Close()) }()
		sources[i] = s
		if r.Stores, e = s.CheckHandoffStores(); e != nil {
			return fmt.Errorf("%s: %w", name, e)
		}
	}
	if o.out != "" {
		if err := o.newOutput(o.handoff, trees[:]...); err != nil {
			return err
		}
	}
	if frozen.Child.Trace != nil {
		r.Trace, err = verifyJavaTrace(ctx, &r.Plan, o.handoff, o.traceFile, frozen.Child.Trace)
		if err != nil {
			return fmt.Errorf("child trace: %w", err)
		}
	}
	r.Probe, err = node.ProbeCheckpointPair(sources[0], sources[1], signer)
	if err != nil {
		return err
	}
	if r.Probe.Parent.ParentID != frozen.Parent.Tip.ParentID || r.Probe.Child.ParentID != frozen.Child.Tip.ParentID {
		return errors.New("observed native parent link differs from frozen manifest")
	}
	if pre := frozen.Scan; pre != nil {
		raw, err := sources[1].TipBlockBytes()
		if err != nil {
			return err
		}
		if pre.Transactions != r.Probe.TAPOS || pre.BlockSHA != digest(raw) {
			return errors.New("native child differs from frozen scan precheck")
		}
	}
	for i, want := range []databaseDigest{r.ParentDB, r.ChildDB} {
		got, e := trees[i].checksum(ctx)
		if e != nil {
			return e
		}
		if got != want {
			return fmt.Errorf("frozen database checksum mismatch: %s", trees[i].dir)
		}
		if blocks != nil {
			if blocks[i], err = sources[i].TipBlockBytes(); err != nil {
				return err
			}
		}
	}
	if o.out != "" {
		if err := os.Mkdir(o.out, 0700); err != nil {
			return err
		}
		for _, s := range sources {
			if _, err := s.Export(o.out); err != nil {
				return err
			}
		}
	}
	for _, tree := range trees {
		if err := tree.walk(ctx, nil); err != nil {
			return err
		}
	}
	return ctx.Err()
}
