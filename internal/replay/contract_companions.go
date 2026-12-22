package replay

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	boundEvidenceLimit       = 4 << 20
	receiptArchiveLimit      = 32 << 20
	bandwidthCompanionSuffix = ".bandwidth.json.gz"
)

func companionName(path, suffix string) string {
	base := filepath.Base(path)
	return strings.TrimSuffix(base, filepath.Ext(base)) + suffix
}

// This marker is only produced for an absent companion at open time, not
// for an invalid fixture directory or an error decoding a present file.
type absentCompanion struct{ error }

func (e *absentCompanion) Unwrap() error { return e.error }

func readBoundEvidence(path, suffix, digest string, dst any) error {
	return readBoundCompanion(path, suffix, digest, boundEvidenceLimit, dst)
}

func readBoundCompanion(path, suffix, digest string, limit int64, dst any) error {
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("replay: open fixture directory: %w", err)
	}
	defer dir.Close()
	name := companionName(path, suffix)
	f, err := dir.Open(name)
	if err != nil {
		cause := fmt.Errorf("replay: open companion %q: %w", name, err)
		if errors.Is(err, fs.ErrNotExist) {
			return &absentCompanion{cause}
		}
		return cause
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("replay: invalid gzip header in companion %q: %w", name, err)
	}
	defer z.Close()
	raw, err := io.ReadAll(io.LimitReader(z, limit+1))
	if err != nil {
		return fmt.Errorf("replay: read gzip companion %q: %w", name, err)
	}
	if int64(len(raw)) > limit {
		return fmt.Errorf("replay: decompressed companion %q exceeds %d bytes", name, limit)
	}
	// Pins cover the original uncompressed JSON, not the gzip container.
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != digest {
		return fmt.Errorf("replay: companion %q SHA-256 mismatch", name)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("replay: decode companion %q JSON: %w", name, err)
	}
	return nil
}

type contractCompanion struct {
	suffix, pin string
	limit       int64
	prepare     func() (any, error)
}

// Keep the presence inventory and the real loader on the same ordered
// bindings. The strict-only energy activity audit is not a fixture-load input.
func (f *ContractBlockFixture) loadContractCompanions(path string, raw []byte) error {
	attachments := []contractCompanion{
		{".hash-history.json.gz", f.HashHistorySHA256, boundEvidenceLimit, func() (any, error) {
			if f.HeaderEvidenceSHA256 == "" || f.BandwidthEvidenceSHA256 == "" {
				return nil, fmt.Errorf("history window requires both signed ancestry and policy")
			}
			f.hashHistory = new(hashHistoryEvidence)
			return f.hashHistory, nil
		}},
		{".headers.json.gz", f.HeaderEvidenceSHA256, boundEvidenceLimit, func() (any, error) {
			f.headers = new(headerEvidence)
			return f.headers, nil
		}},
		{".receipts.json.gz", f.ReceiptArchiveSHA256, receiptArchiveLimit, func() (any, error) {
			if err := validateBulkOverlays(raw); err != nil {
				return nil, err
			}
			if len(f.ReceiptArchiveSHA256) != 64 {
				return nil, fmt.Errorf("replay: invalid receipt archive SHA-256")
			}
			return &f.blockInfos, nil
		}},
		{bandwidthCompanionSuffix, f.BandwidthEvidenceSHA256, boundEvidenceLimit, func() (any, error) {
			if len(f.blockInfos) == 0 {
				return nil, fmt.Errorf("replay: bandwidth evidence requires the raw receipt archive")
			}
			f.wire = new(wireEvidence)
			return f.wire, nil
		}},
		{".assets.json.gz", f.AssetBandwidthSHA256, boundEvidenceLimit, func() (any, error) {
			if f.wire == nil {
				return nil, fmt.Errorf("replay: asset evidence requires bound fee policy and receipt archive")
			}
			f.assetEvidence = new(assetHistory)
			return f.assetEvidence, nil
		}},
		{".delegation.json.gz", f.DelegationEvidenceSHA256, boundEvidenceLimit, func() (any, error) {
			f.delegations = new(recallHistory)
			return f.delegations, nil
		}},
		{".principal.json.gz", f.FaultPrincipalSHA256, boundEvidenceLimit, func() (any, error) {
			f.principal = new(principalHistory)
			return f.principal, nil
		}},
	}
	for _, a := range attachments {
		if a.pin == "" {
			continue
		}
		dst, err := a.prepare()
		if err != nil {
			return err
		}
		if err := readBoundCompanion(path, a.suffix, a.pin, a.limit, dst); err != nil {
			var absent *absentCompanion
			if !errors.As(err, &absent) {
				return err
			}
			var names []string
			for _, bound := range attachments {
				if bound.pin != "" {
					names = append(names, companionName(path, bound.suffix))
				}
			}
			return &missingContractCompanions{error: err, dir: filepath.Dir(path), names: names}
		}
	}
	return nil
}

type missingContractCompanions struct {
	error
	dir   string
	names []string
}

func (e *missingContractCompanions) Unwrap() error { return e.error }

// LoadScopedContractBlock retains the first load error. Only a companion
// open failure due to absence triggers the extra, metadata-only inventory.
func LoadScopedContractBlock(path string) (*ContractBlockFixture, error) {
	f, err := LoadContractBlock(path)
	var missing *missingContractCompanions
	if !errors.As(err, &missing) {
		return f, err
	}
	return nil, missing.explain()
}

func (e *missingContractCompanions) explain() error {
	dir, err := os.OpenRoot(e.dir)
	if err != nil {
		return fmt.Errorf("%w\nscoped replay companion presence check unavailable: %v", e, err)
	}
	defer dir.Close()

	var missing, unchecked []string
	for _, name := range e.names {
		_, err := dir.Stat(name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			missing = append(missing, name)
		case err != nil:
			unchecked = append(unchecked, name)
		}
	}

	var detail strings.Builder
	if len(missing) > 0 {
		fmt.Fprintf(&detail, "\nMissing bound scoped replay companions in %q (%d):", e.dir, len(missing))
		for _, name := range missing {
			fmt.Fprintf(&detail, "\n  - %q", name)
		}
	} else {
		fmt.Fprint(&detail, "\nNo missing companion was seen by the follow-up presence check; the original open failed.")
	}
	if len(unchecked) > 0 {
		fmt.Fprintf(&detail, "\nCompanion paths whose presence could not be checked: %q", unchecked)
	}
	fmt.Fprint(&detail, "\nRestore the exact companions from the same trusted fixture handoff alongside the fixture, then rerun the same --contract-replay command.")
	fmt.Fprint(&detail, "\nPresence check only: companion contents, digests and provenance are not verified by this list.")
	return fmt.Errorf("%w%s", e, detail.String())
}
