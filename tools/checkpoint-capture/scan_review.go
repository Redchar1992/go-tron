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

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type fixedTarget struct {
	Parent       checkpoint.Anchor `json:"parent"`
	Child        checkpoint.Anchor `json:"child"`
	ChildVersion int32             `json:"-"` // pinned with the exact archived pair, never a plan input
}

// The only target that predates interval registration. Do not exempt a
// height, an operator-selected profile, or an arbitrary pair of old tips.
var originalTarget = fixedTarget{
	Parent:       checkpoint.Anchor{Number: 86495207, ID: "000000000527cfe7844fa0733a0b2b013a53ddce1c7297e5e541feced9960d15", Timestamp: 1790157948000},
	Child:        checkpoint.Anchor{Number: 86495208, ID: "000000000527cfe8b6a608a53f567089b3792c7124280028ca61273a5c7a4eeb", Timestamp: 1790157951000},
	ChildVersion: 37,
}

// A third-party pin for the entire scan report is independent of the bundle
// pin. The bundle's scan.json commits to counters, not the source bytes.
type scanReview struct {
	dir, archive, pin string
}

type scanProof struct {
	Status          string `json:"status"`
	ReportSHA       string `json:"reportSHA256"`
	RegistrationSHA string `json:"registrationSHA256"`
	SolidSHA        string `json:"solidSHA256"`
	ArchiveSHA      string `json:"archiveSHA256"`
	ScanSHA         string `json:"scanSHA256"`
	BlockSHA        string `json:"blockSHA256"`
	ReceiptsSHA     string `json:"receiptArchiveSHA256"`
	Scanned         int    `json:"scanned"`
	Eligible        int    `json:"eligible"`
	Transactions    int    `json:"transactions"`
}

func (r *scanReport) proof(status string) *scanProof {
	c := r.Candidate
	return &scanProof{Status: status, ReportSHA: r.reportSHA,
		RegistrationSHA: r.RegistrationSHA, SolidSHA: r.SolidSHA, ArchiveSHA: r.ArchiveSHA256,
		ScanSHA: r.ScanSHA256, BlockSHA: c.BlockSHA256, ReceiptsSHA: c.ReceiptsSHA256,
		Scanned: r.Scanned, Eligible: r.Eligible, Transactions: len(c.TxIDs)}
}

// The source in p has already been matched to the locked native tip.
func (s scanReview) preflight(ctx context.Context, p *plan, fixed fixedTarget) (*scanReport, error) {
	if s == (scanReview{}) && p.Parent == fixed.Parent && p.Child == fixed.Child {
		return nil, p.checkTraceVersion(fixed.ChildVersion)
	}
	r, err := s.rescan(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.checkPlan(p); err != nil {
		return nil, err
	}
	return r, nil
}

func (s scanReview) readReport(ctx context.Context) ([]byte, error) {
	st, err := os.Lstat(s.dir)
	if err != nil {
		return nil, scanInputError(err)
	}
	if !st.IsDir() || st.Mode().Perm()&0222 != 0 {
		return nil, errors.New("expected a sealed scan result directory")
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Name() != "scan.json" && e.Name() != "report.json" {
			return nil, fmt.Errorf("unexpected scan result file %q", e.Name())
		}
	}
	raw, err := readSealed(ctx, filepath.Join(s.dir, "report.json"), "scan report", 4<<20)
	if err != nil {
		return nil, scanInputError(err)
	}
	if digest(raw) != s.pin {
		return nil, errors.New("scan report SHA-256 mismatch")
	}
	return raw, nil
}

func (s scanReview) rescan(ctx context.Context) (*scanReport, error) {
	if s.dir == "" || s.archive == "" || s.pin == "" {
		return nil, fmt.Errorf("%w: supply -verify-scan, -scan-archive and -scan-report-sha256 together", missingScanInput)
	}
	if !validDigest(s.pin) {
		return nil, errors.New("expected a trusted lowercase -scan-report-sha256")
	}
	raw, err := s.readReport(ctx)
	if err != nil {
		return nil, err
	}
	// Read only the two input pins. Never use a submitted height, candidate
	// or count to determine what to scan, even from a pinned report.
	var pins struct {
		RegistrationSHA string `json:"registrationSHA256"`
		SolidSHA        string `json:"solidSHA256"`
	}
	if err := json.Unmarshal(raw, &pins); err != nil {
		return nil, err
	}
	if err := checkScanDir(s.archive); err != nil {
		return nil, err
	}
	r, err := rebuildScan(ctx, s.archive, pins.RegistrationSHA, pins.SolidSHA)
	if err != nil {
		return nil, err
	}
	rebuilt, err := canonicalJSON(r)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(raw, rebuilt) {
		return nil, errors.New("rescanned interval differs from pinned report")
	}
	if r.Status != "CANDIDATE" || r.Candidate == nil {
		return nil, fmt.Errorf("cannot bind a %s scan to a new target", r.Status)
	}
	if err := s.checkRows(ctx, r.Scan); err != nil {
		return nil, err
	}
	r.reportSHA = s.pin
	return r, nil
}

// Guard the sealed markers across long operations. This is not a fresh
// archive review and is never used instead of rescan at either boundary.
func (s scanReview) recheck(ctx context.Context, r *scanReport) error {
	if _, err := s.readReport(ctx); err != nil {
		return err
	}
	return s.checkRows(ctx, r.Scan)
}

func (s scanReview) checkRows(ctx context.Context, rebuilt []byte) error {
	scan, err := readSealed(ctx, filepath.Join(s.dir, "scan.json"), "scan", 32<<20)
	if err != nil {
		return scanInputError(err)
	}
	if !bytes.Equal(scan, rebuilt) {
		return errors.New("published scan.json differs from rescanned interval")
	}
	return nil
}

func (r *scanReport) checkPlan(p *plan) error {
	c := r.Candidate
	if p.Network != r.Registration.Network || p.Source != r.Registration.Source || p.Parent != c.Parent || p.Child != c.Child {
		return errors.New("capture plan differs from registered source or selected parent/child")
	}
	if c.BlockVersion == nil {
		return errors.New("missing child header version from independent scan")
	}
	return p.checkTraceVersion(*c.BlockVersion)
}

// Check cheap, pinned inputs before the full native checksum pass. A new
// recipe pin cannot authorize a change to the pre-capture selection.
func (r *scanReport) checkCapture(p *plan, recipe bundleRecipe, files map[string][]byte) error {
	if err := r.checkPlan(p); err != nil {
		return err
	}
	c := r.Candidate
	if recipe.Selection != c.Selection || !bytes.Equal(files["scan.json"], r.Scan) {
		return errors.New("bundle selection or scan differs from rescanned interval")
	}
	if digest(files["receipts.json"]) != c.ReceiptsSHA256 {
		return errors.New("bundle HTTP receipt bytes differ from selected archive")
	}
	return nil
}

// signed is the exact child capsule from the locked native database, not
// the bundle's child.pb or a reconstruction from the receipt archive.
func (r *scanReport) checkChild(signed []byte) error {
	var b core.Block
	if err := proto.Unmarshal(signed, &b); err != nil {
		return err
	}
	c := r.Candidate
	if len(b.Transactions) != len(c.TxIDs) {
		return errors.New("native child transaction count differs from scanned candidate")
	}
	for i, tx := range b.Transactions {
		if id := hex.EncodeToString(actuator.TxID(tx)); id != c.TxIDs[i] {
			return fmt.Errorf("native child txID at index %d: got %s, scanned %s", i, id, c.TxIDs[i])
		}
	}
	if hex.EncodeToString(b.GetBlockHeader().GetRawData().GetTxTrieRoot()) != c.TxTrieRoot {
		return errors.New("native transaction root differs from scanned candidate")
	}
	// The ID does not cover the witness signature.
	if digest(signed) != c.BlockSHA256 {
		return errors.New("native signed child bytes differ from scanned candidate")
	}
	return nil
}
