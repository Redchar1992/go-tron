//go:build linux || darwin

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// The second pin comes from a separate review of finalized-chain evidence.
// A height supplied in the registration or inferred from file names is not
// enough. The signed terminal capsule and the registration must both match.
type solidRecord struct {
	Version         int               `json:"schemaVersion"`
	RegistrationSHA string            `json:"registrationSHA256"`
	Solid           checkpoint.Anchor `json:"solid"`
	BlockSHA        string            `json:"blockSHA256"`
}

type scanReport struct {
	Version         int                       `json:"schemaVersion"`
	RegistrationSHA string                    `json:"registrationSHA256"`
	SolidSHA        string                    `json:"solidSHA256"`
	Registration    replay.CheckpointScanPlan `json:"registration"`
	Solid           checkpoint.Anchor         `json:"solid"`
	*replay.CheckpointScanResult
	reportSHA string // set only by an independent rescan; not part of report.json
}

type scanReceipt struct {
	Status       string `json:"status"`
	Reason       string `json:"reason,omitempty"`
	ChildID      string `json:"childID,omitempty"`
	ChildVersion *int32 `json:"childVersion,omitempty"`
	ScanSHA      string `json:"scanSHA256,omitempty"`
	ReportSHA    string `json:"reportSHA256,omitempty"`
}

var missingScanInput = errors.New("missing scan input")

func scanInputError(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %w", missingScanInput, err)
	}
	return err
}

func printScan(w io.Writer, result any, err error) int {
	code := 0
	if err != nil {
		status := "FAIL"
		code = 1
		if errors.Is(err, missingScanInput) {
			status, code = "BLOCKED", 2
		}
		result = &scanReceipt{Status: status, Reason: err.Error()}
	} else if r, ok := result.(*scanReceipt); ok && r.Status != "CANDIDATE" {
		code = 2
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if enc.Encode(result) != nil {
		return 1
	}
	return code
}

func runScan(ctx context.Context, o options) (*scanReceipt, error) {
	if o.scan == "" || o.out == "" || o.inspect || o.execute || o.file != "" || o.source != "" || o.java != "" || o.jar != "" ||
		o.config != "" || o.handoff != "" || o.traceFile != "" || o.probes != "" || o.bundle != "" || o.verifyBundle != "" {
		return nil, errors.New("use only -scan DIR -expect-sha256 PIN -solid-sha256 PIN -out NEW")
	}
	if o.expect == "" || o.solidSHA == "" {
		return nil, fmt.Errorf("%w: both registration and independent solid pins are required", missingScanInput)
	}
	if err := checkScanDir(o.scan); err != nil {
		return nil, err
	}
	if err := o.newOutput(o.scan); err != nil {
		return nil, err
	}
	result, err := rebuildScan(ctx, o.scan, o.expect, o.solidSHA)
	if err != nil {
		return nil, err
	}
	report, err := canonicalJSON(result)
	if err != nil {
		return nil, err
	}
	if err := publishScan(ctx, o.out, result.Scan, report); err != nil {
		return nil, err
	}
	r := &scanReceipt{Status: result.Status, Reason: result.Reason, ReportSHA: digest(report), ScanSHA: result.ScanSHA256}
	if c := result.Candidate; c != nil {
		r.ChildID, r.ChildVersion = c.Child.ID, c.BlockVersion
	}
	return r, nil
}

func checkScanDir(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return scanInputError(err)
	}
	if !st.IsDir() {
		return errors.New("expected a real scan directory")
	}
	return nil
}

// Publication, capture and receiver verification must read the same inputs.
// No output path, saved counters or preferred candidate enters this function.
func rebuildScan(ctx context.Context, dir, registrationSHA, solidSHA string) (*scanReport, error) {
	var plan replay.CheckpointScanPlan
	if _, err := pinnedBytes(ctx, filepath.Join(dir, "registration.json"), registrationSHA, &plan); err != nil {
		return nil, scanInputError(err)
	}
	var record solidRecord
	if _, err := pinnedBytes(ctx, filepath.Join(dir, "solid.json"), solidSHA, &record); err != nil {
		return nil, scanInputError(err)
	}
	if record.Version != 1 || record.RegistrationSHA != registrationSHA || !validDigest(record.BlockSHA) {
		return nil, errors.New("solid record does not bind registration and signed terminal block")
	}
	load := func(n int64, needReceipts bool) ([]byte, []byte, error) {
		base := filepath.Join(dir, strconv.FormatInt(n, 10))
		b, err := readSealed(ctx, base+".pb", "protocol.Block", 4<<20)
		if err != nil {
			return nil, nil, err
		}
		if n == record.Solid.Number && digest(b) != record.BlockSHA {
			return nil, nil, errors.New("solid block SHA-256 mismatch")
		}
		if !needReceipts {
			return b, nil, nil
		}
		http, err := readSealed(ctx, base+".receipts.json", "receipt archive", 32<<20)
		return b, http, err
	}
	result, err := replay.ScanCheckpoint(ctx, plan, record.Solid, load)
	if err != nil {
		return nil, scanInputError(err)
	}
	return &scanReport{Version: 1, RegistrationSHA: registrationSHA, SolidSHA: solidSHA,
		Registration: plan, Solid: record.Solid, CheckpointScanResult: result}, nil
}

// Do not publish a usable selection for a partial scan. The report is the
// completion marker, including when the entire interval had no candidate.
func publishScan(ctx context.Context, dir string, scan, report []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	if err := writeNew(filepath.Join(dir, "scan.json"), scan); err != nil {
		return err
	}
	pending := filepath.Join(dir, ".report.pending")
	if err := writeNew(pending, report); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(pending, filepath.Join(dir, "report.json")); err != nil {
		return err
	}
	return os.Chmod(dir, 0500)
}
