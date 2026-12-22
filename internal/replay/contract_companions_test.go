package replay

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func companionTestFixture() ContractBlockFixture {
	return ContractBlockFixture{
		SchemaVersion: 1,
		Network:       "mainnet",
		Block:         BlockFixture{Transactions: []TxFixture{{}}},
	}
}

func companionTestPin(raw string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))
}

func companionTestWriteFixture(t *testing.T, path string, f ContractBlockFixture) {
	t.Helper()
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func companionTestWriteGzip(t *testing.T, path, raw string) {
	t.Helper()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if _, err := z.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
}

func companionTestMissing(t *testing.T, err error, want []string) {
	t.Helper()
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "Presence check only:") {
		t.Fatalf("want an inventory preserving the missing-file error, got %v", err)
	}
	var got []string
	for _, line := range strings.Split(err.Error(), "\n") {
		if name, ok := strings.CutPrefix(line, "  - "); ok {
			var s string
			if err := json.Unmarshal([]byte(name), &s); err != nil {
				t.Fatalf("invalid inventory line %q: %v", line, err)
			}
			got = append(got, s)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("missing = %v; want %v. Full error: %v", got, want, err)
	}
}

func TestScopedReplayCompanionMissingListAndRecovery(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "slice.copy.json")
	f := companionTestFixture()
	empty := companionTestPin("{}")
	f.HashHistorySHA256 = empty
	f.HeaderEvidenceSHA256 = empty
	f.ReceiptArchiveSHA256 = companionTestPin("[{}]")
	f.BandwidthEvidenceSHA256 = empty
	f.AssetBandwidthSHA256 = empty
	f.DelegationEvidenceSHA256 = empty
	f.FaultPrincipalSHA256 = empty
	f.EnergyActivitySHA256 = empty
	f.CheckpointStorageSHA256 = empty // inline pin, not a companion
	companionTestWriteFixture(t, path, f)
	names := []string{
		"slice.copy.hash-history.json.gz", "slice.copy.headers.json.gz", "slice.copy.receipts.json.gz",
		"slice.copy.bandwidth.json.gz", "slice.copy.assets.json.gz", "slice.copy.delegation.json.gz",
		"slice.copy.principal.json.gz",
	}

	_, plainErr := LoadContractBlock(path)
	if !errors.Is(plainErr, fs.ErrNotExist) || !strings.Contains(plainErr.Error(), names[0]) ||
		strings.Contains(plainErr.Error(), names[1]) {
		t.Fatalf("common loader should report only the original failure: %v", plainErr)
	}
	_, err := LoadScopedContractBlock(path)
	companionTestMissing(t, err, names)
	if !strings.HasPrefix(err.Error(), plainErr.Error()+"\n") {
		t.Fatalf("lost the original first error: %v", err)
	}

	for _, name := range names[:2] {
		companionTestWriteGzip(t, filepath.Join(dir, name), "{}")
	}
	_, err = LoadScopedContractBlock(path)
	companionTestMissing(t, err, names[2:])
	if !strings.Contains(strings.SplitN(err.Error(), "\n", 2)[0], names[2]) {
		t.Fatalf("partial handoff should now first fail at the receipt archive: %v", err)
	}

	for i, name := range names[2:] {
		raw := "{}"
		if i == 0 {
			raw = "[{}]"
		}
		companionTestWriteGzip(t, filepath.Join(dir, name), raw)
	}
	loaded, err := LoadScopedContractBlock(path)
	if err != nil {
		t.Fatalf("all scoped companions restored: %v", err)
	}
	if _, err := loaded.AuditEnergyActivity(path); !errors.Is(err, fs.ErrNotExist) ||
		!strings.Contains(err.Error(), "slice.copy.energy-activity.json.gz") {
		t.Fatalf("the strict-only audit must still require its missing pin: %v", err)
	}
}

func TestScopedReplayCompanionPresentDoesNotMeanValid(t *testing.T) {
	for _, tt := range []struct {
		name, raw, pin, reason string
		gzip                   bool
	}{
		{"damaged gzip", "not a gzip stream", "{}", "invalid gzip header", false},
		{"wrong pin", "[]", "{}", "SHA-256 mismatch", true},
		{"invalid pinned JSON", "{", "{", "JSON: unexpected end", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "slice.json")
			f := companionTestFixture()
			f.HeaderEvidenceSHA256 = companionTestPin(tt.pin)
			f.DelegationEvidenceSHA256 = companionTestPin("{}") // deliberately missing after the first failure
			companionTestWriteFixture(t, path, f)
			name := "slice.headers.json.gz"
			if tt.gzip {
				companionTestWriteGzip(t, filepath.Join(dir, name), tt.raw)
			} else if err := os.WriteFile(filepath.Join(dir, name), []byte(tt.raw), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadScopedContractBlock(path)
			if err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), tt.reason) ||
				!strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "Missing bound") {
				t.Fatalf("want only the first failure on %s (%s), got %v", name, tt.reason, err)
			}
		})
	}
}

func TestScopedReplayCompanionPresenceCheckDoesNotEscapeDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "safe.json")
	f := companionTestFixture()
	f.HeaderEvidenceSHA256 = companionTestPin("{}")
	f.DelegationEvidenceSHA256 = companionTestPin("{}")
	companionTestWriteFixture(t, path, f)
	outside := filepath.Join(t.TempDir(), "outside.json.gz")
	companionTestWriteGzip(t, outside, "{}")
	if err := os.Symlink(outside, filepath.Join(dir, "safe.delegation.json.gz")); err != nil {
		t.Fatal(err)
	}

	_, err := LoadScopedContractBlock(path)
	companionTestMissing(t, err, []string{"safe.headers.json.gz"})
	if !strings.Contains(err.Error(), `presence could not be checked: ["safe.delegation.json.gz"]`) {
		t.Fatalf("escaping companion should be unchecked, not included in the missing list: %v", err)
	}

	companionTestWriteGzip(t, filepath.Join(dir, "safe.headers.json.gz"), "{}")
	_, err = LoadScopedContractBlock(path)
	if err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "safe.delegation.json.gz") ||
		strings.Contains(err.Error(), "Missing bound") {
		t.Fatalf("rooted load must refuse the escaping path: %v", err)
	}
}

func TestScopedReplayCompanionDoesNotReadUnboundFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "slice.json")
	f := companionTestFixture()
	f.EnergyActivitySHA256 = companionTestPin("{}")
	companionTestWriteFixture(t, path, f)
	if err := os.WriteFile(filepath.Join(dir, "slice.headers.json.gz"), []byte("not a gzip stream"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadScopedContractBlock(path); err != nil {
		t.Fatalf("unbound or strict-only sidecars must not block scoped loading: %v", err)
	}
	companionTestWriteGzip(t, filepath.Join(dir, "slice.data.json.gz"), "1234")
	var decoded any
	if err := readBoundCompanion(path, ".data.json.gz", companionTestPin("1234"), 3, &decoded); err == nil ||
		!strings.Contains(err.Error(), "exceeds 3 bytes") {
		t.Fatalf("expected uncompressed size bound to apply before decoding: %v", err)
	}
}
