package replay

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestMainnetContractBlockStorageRoundTrip(t *testing.T) {
	for _, orig := range []Receipt{{}, {StorageWrites: map[string]map[string]string{}}} {
		raw, err := json.Marshal(orig)
		if err != nil {
			t.Fatal(err)
		}
		var copy Receipt
		if err = json.Unmarshal(raw, &copy); err != nil || (copy.StorageWrites == nil) != (orig.StorageWrites == nil) {
			t.Fatalf("lost unknown vs known empty: %s, %v", raw, err)
		}
	}
}

func TestMainnetContractBlockStorageCommitment(t *testing.T) {
	f, err := LoadContractBlock(filepath.Join("..", "..", "test", "differential", "testdata", "contract_block.json"))
	if err != nil {
		t.Fatal(err)
	}
	orig := f.CheckpointStorageSHA256
	if len(orig) != 64 {
		t.Fatal("missing strict commitment")
	}
	for _, bad := range []string{orig[:63], orig + "0", strings.Repeat("f", 64)} {
		f.CheckpointStorageSHA256 = bad
		if _, _, _, e := f.CheckpointOracles(); e == nil || !strings.Contains(e.Error(), "storage commitment") {
			t.Fatalf("accepted %q: %v", bad, e)
		}
	}
	f.CheckpointStorageSHA256 = orig
	// The scope affects diagnostic execution, never the native obligations.
	f.Scope.ContractTxIDs = nil
	_, c, _, err := f.CheckpointOracles()
	if err != nil || c.Storage == nil || *c.Storage != (StorageCoverage{SHA256: orig, WithWrites: 133, Empty: 1, Unknown: 74, Words: 265}) {
		t.Fatalf("wrong pinned coverage %v %v", c, err)
	}
	f.CheckpointStorageSHA256 = ""
	if _, c, _, err = f.CheckpointOracles(); err != nil || c.Storage != nil {
		t.Fatalf("legacy fixture falsely reported a commitment: %+v %v", c, err)
	}
}
