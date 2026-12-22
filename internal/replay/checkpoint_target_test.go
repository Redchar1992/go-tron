package replay

import (
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
)

const targetBase = "../../test/differential/testdata/contract_block"

func targetOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestMainnetContractBlockTargetArchive(t *testing.T) {
	raw, err := DescribeCheckpointTarget(targetBase + ".json")
	targetOK(t, err)
	want, err := os.ReadFile(targetBase + ".target.json")
	targetOK(t, err)
	if !bytes.Equal(raw, want) {
		t.Fatal("historical manifest changed; do not regenerate it from a new sample")
	}
	f, b, err := LoadPinnedCheckpoint(targetBase+".json", targetDigest(want))
	targetOK(t, err)
	if len(b.Transactions) != 556 || len(b.Transactions[162].Signature[0]) != 68 {
		t.Fatal("lost a transaction or the nonstandard signature suffix")
	}
	if _, err := f.describeTarget(b, strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("relabelled historical fixture: %v", err)
	}
	var m checkpointTarget
	targetOK(t, json.Unmarshal(raw, &m))
	if m.Profile != "archive-86495208" || m.Oracle.VMResults != 208 ||
		m.Oracle.Outcomes["OUT_OF_ENERGY"] != 7 || m.Oracle.Storage.Unknown != 74 ||
		m.Permissions != (targetPermissions{556, 563, 113, 7}) || m.DistinctReferences != 27 {
		t.Fatal("changed historical obligations")
	}
	for i, tx := range f.Block.Transactions {
		if m.TxIDs[i] != tx.TxID {
			t.Fatalf("wrong position %d", i)
		}
	}
}

// A different height, root, slot, type mix and VM denominator. This is a
// manifest-only control, not a valid chain: signatures/permissions must still
// be checked against the native parent by the separate admission path.
func newTargetControl(t *testing.T) (string, *ContractBlockFixture) {
	t.Helper()
	old, err := LoadContractBlock(targetBase + ".json")
	targetOK(t, err)
	parent := old.Block
	parent.Transactions = nil
	h := old.Block
	h.Number++
	h.ParentHash = parent.BlockID
	h.Timestamp += 3000
	// Add one distinct trigger and a corresponding row, without giving
	// this synthetic sample any of the original historical companions.
	var rows []blockInfo
	rows = append(rows, old.blockInfos...)
	for i, tx := range h.Transactions {
		if rows[i].Resource.Result != "SUCCESS" {
			continue
		}
		tr, err := tx.BuildTx()
		targetOK(t, err)
		tr.RawData.Timestamp++
		raw, err := proto.Marshal(tr.RawData)
		targetOK(t, err)
		tx.RawDataHex, tx.TxID = hex.EncodeToString(raw), targetDigest(raw)
		h.Transactions = append(h.Transactions, tx)
		row := rows[i]
		row.ID = tx.TxID
		rows = append(rows, row)
		break
	}
	var writes []map[string]any
	for i := range rows {
		rows[i].BlockNumber, rows[i].BlockTimeStamp = h.Number, h.Timestamp
		if rows[i].Resource.Result != "" {
			writes = append(writes, map[string]any{"txID": rows[i].ID, "writes": nil})
		}
	}
	payload, err := json.Marshal(rows)
	targetOK(t, err)
	delta, err := json.Marshal(writes)
	targetOK(t, err)
	dir := t.TempDir()
	file, err := os.Create(filepath.Join(dir, "sample.receipts.json.gz"))
	targetOK(t, err)
	z := gzip.NewWriter(file)
	_, err = z.Write(payload)
	targetOK(t, err)
	targetOK(t, z.Close())
	targetOK(t, file.Close())
	body, err := h.Build()
	targetOK(t, err)
	id, err := block.ID(body)
	targetOK(t, err)
	h.TxTrieRoot, h.BlockID = hex.EncodeToString(body.BlockHeader.RawData.TxTrieRoot), hex.EncodeToString(id)
	return filepath.Join(dir, "sample.json"), &ContractBlockFixture{
		SchemaVersion: 1, Network: "mainnet", Block: h, ParentHeader: &parent,
		WitnessSignature: strings.Repeat("01", 65), ReceiptArchiveSHA256: targetDigest(payload),
		CheckpointStorageSHA256: targetDigest(delta), Receipts: map[string]Receipt{},
		Selection: &CheckpointSelection{SourceHeight: h.Number - 3, FromHeight: h.Number - 2,
			ThroughHeight: h.Number + 8, SolidThrough: h.Number + 9, FirstEligibleID: h.BlockID, ScanSHA256: strings.Repeat("a", 64)},
		Scope: ContractBlockScope{ContractTxIDs: []string{h.Transactions[0].TxID}},
	}
}

func TestMainnetContractBlockTargetSelection(t *testing.T) {
	path, f := newTargetControl(t)
	save := func(f *ContractBlockFixture) {
		t.Helper()
		b, err := json.Marshal(f)
		targetOK(t, err)
		targetOK(t, os.WriteFile(path, b, 0600))
	}
	save(f)
	raw, err := DescribeCheckpointTarget(path)
	targetOK(t, err)
	pin := targetDigest(raw)
	_, _, err = LoadPinnedCheckpoint(path, pin)
	targetOK(t, err)
	var m checkpointTarget
	targetOK(t, json.Unmarshal(raw, &m))
	if m.Profile != "mainnet-v1" || len(m.TxIDs) != 557 || m.Oracle.VMResults != 209 ||
		m.Types["TriggerSmartContract"] != 209 || m.Oracle.Storage.Unknown != 209 ||
		m.Oracle.Transactions != 557 || m.Child.Number != 86495209 || m.Parent.ID != f.Block.ParentHash {
		t.Fatal("copied old denominator or used diagnostic scope")
	}
	for _, tc := range []struct {
		name string
		edit func(*ContractBlockFixture)
	}{
		{"network", func(x *ContractBlockFixture) { x.Network = "nile" }},
		{"wrong parent header", func(x *ContractBlockFixture) { x.ParentHeader.Timestamp-- }},
		{"missing signature", func(x *ContractBlockFixture) { x.WitnessSignature = "" }},
		{"missing receipts", func(x *ContractBlockFixture) { x.ReceiptArchiveSHA256 = "" }},
		{"missing storage", func(x *ContractBlockFixture) { x.CheckpointStorageSHA256 = "" }},
		{"missing selection", func(x *ContractBlockFixture) { x.Selection = nil }},
		{"missing scan pin", func(x *ContractBlockFixture) { x.Selection.ScanSHA256 = "" }},
		{"non-final interval", func(x *ContractBlockFixture) { x.Selection.SolidThrough = x.Block.Number - 1 }},
		{"reselected block", func(x *ContractBlockFixture) { x.Selection.FirstEligibleID = x.ParentHeader.BlockID }},
		{"not above source", func(x *ContractBlockFixture) { x.Selection.SourceHeight = x.Block.Number }},
		{"swapped tx", func(x *ContractBlockFixture) { a := x.Block.Transactions; a[0], a[1] = a[1], a[0] }},
		{"truncated tx", func(x *ContractBlockFixture) { x.Block.Transactions = x.Block.Transactions[:556] }},
		{"changed raw id", func(x *ContractBlockFixture) { x.Block.Transactions[0].TxID = x.Block.Transactions[1].TxID }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edit := *f
			s, p := *f.Selection, *f.ParentHeader
			edit.Selection, edit.ParentHeader = &s, &p
			edit.Block.Transactions = append([]TxFixture{}, f.Block.Transactions...)
			tc.edit(&edit)
			if tc.name == "swapped tx" || tc.name == "truncated tx" {
				// Even a self-consistent replacement header cannot change
				// the order or size of the independent receipt archive.
				b, err := edit.Block.Build()
				targetOK(t, err)
				id, err := block.ID(b)
				targetOK(t, err)
				edit.Block.TxTrieRoot = hex.EncodeToString(b.BlockHeader.RawData.TxTrieRoot)
				edit.Block.BlockID = hex.EncodeToString(id)
				edit.Selection.FirstEligibleID = edit.Block.BlockID
			}
			save(&edit)
			if _, err := DescribeCheckpointTarget(path); err == nil {
				t.Fatal("invalid target was registrable")
			}
		})
	}
	// Changing a valid selection record after registration must fail even
	// when the signed body, state anchors and all counters are unchanged.
	f.Selection.ScanSHA256 = strings.Repeat("b", 64)
	save(f)
	if _, _, err := LoadPinnedCheckpoint(path, pin); err == nil || !strings.Contains(err.Error(), "target SHA-256 mismatch") {
		t.Fatalf("accepted different selection evidence: %v", err)
	}
}

func TestMainnetContractBlockTargetFloor(t *testing.T) {
	raw, err := os.ReadFile(targetBase + ".target.json")
	targetOK(t, err)
	for _, change := range []func(*checkpointTarget){
		func(m *checkpointTarget) { m.Oracle.Transactions-- },
		func(m *checkpointTarget) { m.Oracle.VMResults-- },
		func(m *checkpointTarget) { m.Permissions.Multisigned = 0 },
		func(m *checkpointTarget) { m.Oracle.Outcomes["SUCCESS"] = 208 },
		func(m *checkpointTarget) { m.Oracle.Outcomes["SUCCESS"] = 0 },
		func(m *checkpointTarget) { delete(m.Types, "UnDelegateResourceContract") },
	} {
		var m checkpointTarget
		targetOK(t, json.Unmarshal(raw, &m))
		change(&m)
		if mainnetRule().check(&m) == nil {
			t.Fatal("weaker target accepted")
		}
	}
}
