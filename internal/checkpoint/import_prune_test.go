package checkpoint

import (
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/syndtr/goleveldb/leveldb"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestExcludableTablesDisjointFromImported(t *testing.T) {
	imported := make(map[string]struct{}, len(ImportedLevelDBTables())+2)
	for _, name := range ImportedLevelDBTables() {
		imported[name] = struct{}{}
	}
	imported["tmp"] = struct{}{}
	imported["checkpoint"] = struct{}{}

	for _, name := range ExcludableLevelDBTables() {
		if _, conflict := imported[name]; conflict {
			t.Fatalf("table %q is listed in both imported/required and excludable sets", name)
		}
	}
}

func makeSyntheticLevelDBSnapshot(t *testing.T, dir string) (genesisHex string, tipBlock *core.Block) {
	t.Helper()

	emptyRoot, err := block.CalcTxTrieRoot(nil)
	if err != nil {
		t.Fatal(err)
	}
	gen := &core.Block{
		BlockHeader: &core.BlockHeader{
			RawData: &core.BlockHeaderRaw{
				Number:     0,
				Timestamp:  1529891469000,
				TxTrieRoot: emptyRoot,
			},
		},
	}
	genID, err := block.ID(gen)
	if err != nil {
		t.Fatal(err)
	}
	tip := &core.Block{
		BlockHeader: &core.BlockHeader{
			RawData: &core.BlockHeaderRaw{
				Number:     1,
				ParentHash: genID,
				Timestamp:  1529891472000,
				TxTrieRoot: emptyRoot,
			},
		},
	}
	tipID, err := block.ID(tip)
	if err != nil {
		t.Fatal(err)
	}

	writeStore := func(name string, kv map[string][]byte) {
		h, err := leveldb.OpenFile(filepath.Join(dir, name), nil)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		for k, v := range kv {
			if err := h.Put([]byte(k), v, nil); err != nil {
				t.Fatalf("put %s: %v", name, err)
			}
		}
		if err := h.Close(); err != nil {
			t.Fatalf("close %s: %v", name, err)
		}
	}

	genRaw, _ := (proto.MarshalOptions{Deterministic: true}).Marshal(gen)
	tipRaw, _ := (proto.MarshalOptions{Deterministic: true}).Marshal(tip)
	num0 := make([]byte, 8)
	num1 := make([]byte, 8)
	binary.BigEndian.PutUint64(num1, 1)
	ts1 := make([]byte, 8)
	binary.BigEndian.PutUint64(ts1, uint64(tip.BlockHeader.RawData.Timestamp))

	writeStore("properties", map[string][]byte{
		"latest_block_header_number":    num1,
		"latest_block_header_hash":      tipID,
		"latest_block_header_timestamp": ts1,
	})
	writeStore("block", map[string][]byte{
		string(genID): genRaw,
		string(tipID): tipRaw,
	})
	writeStore("block-index", map[string][]byte{
		string(num0): genID,
		string(num1): tipID,
	})
	accRaw, _ := proto.Marshal(&core.Account{Address: append([]byte{0x41}, make([]byte, 20)...), Balance: 12345})
	writeStore("account", map[string][]byte{
		string(append([]byte{0x41}, make([]byte, 20)...)): accRaw,
	})
	writeStore("storage-row", map[string][]byte{
		"slot1": {1, 2, 3, 4},
	})
	// Leave an unrelated marker file to confirm pruning never removes outside files.
	if err := os.WriteFile(filepath.Join(dir, "info.properties"), []byte("split_block_num=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	return hex.EncodeToString(genID), tip
}

func TestImportLevelDBToPebblePruneSourceTables(t *testing.T) {
	srcKeep := filepath.Join(t.TempDir(), "src-keep")
	srcPrune := filepath.Join(t.TempDir(), "src-prune")
	if err := os.MkdirAll(srcKeep, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(srcPrune, 0o755); err != nil {
		t.Fatal(err)
	}

	genHex, _ := makeSyntheticLevelDBSnapshot(t, srcKeep)
	genHex2, _ := makeSyntheticLevelDBSnapshot(t, srcPrune)
	if genHex != genHex2 {
		t.Fatalf("genesis mismatch: %s vs %s", genHex, genHex2)
	}

	outKeep := filepath.Join(t.TempDir(), "out-keep")
	outPrune := filepath.Join(t.TempDir(), "out-prune")

	repKeep, err := ImportLevelDBToPebble(ImportOptions{
		SourceDir:         srcKeep,
		TargetDir:         outKeep,
		Network:           "mainnet",
		ExpectedGenesis:   genHex,
		PruneSourceTables: false,
	})
	if err != nil {
		t.Fatalf("import keep failed: %v", err)
	}

	repPrune, err := ImportLevelDBToPebble(ImportOptions{
		SourceDir:         srcPrune,
		TargetDir:         outPrune,
		Network:           "mainnet",
		ExpectedGenesis:   genHex,
		PruneSourceTables: true,
	})
	if err != nil {
		t.Fatalf("import prune failed: %v", err)
	}

	// Verify imported table counts and tip match identically.
	if repKeep.Tip != repPrune.Tip || repKeep.RetainedBlocks != repPrune.RetainedBlocks {
		t.Fatalf("import reports differ: keep=%+v prune=%+v", repKeep, repPrune)
	}
	for k, v := range repKeep.ImportedTables {
		if repPrune.ImportedTables[k] != v {
			t.Fatalf("table %s count differs: keep=%d prune=%d", k, v, repPrune.ImportedTables[k])
		}
	}

	// Pruned source tables must be gone, while info.properties remains untouched.
	for _, store := range []string{"properties", "account", "storage-row", "block", "block-index"} {
		if _, err := os.Stat(filepath.Join(srcPrune, store)); !os.IsNotExist(err) {
			t.Fatalf("expected source table %q to be pruned, stat err=%v", store, err)
		}
		if _, err := os.Stat(filepath.Join(srcKeep, store)); err != nil {
			t.Fatalf("expected source table %q to remain in non-pruning mode, err=%v", store, err)
		}
	}
	if _, err := os.Stat(filepath.Join(srcPrune, "info.properties")); err != nil {
		t.Fatalf("expected info.properties to remain untouched: %v", err)
	}

	// Verify target Pebble database opens cleanly and contains the imported storage row.
	kv, err := db.OpenPebble(outPrune)
	if err != nil {
		t.Fatalf("open pruned pebble: %v", err)
	}
	defer kv.Close()
	got, err := kv.Get([]byte("sr/slot1"))
	if err != nil || string(got) != "\x01\x02\x03\x04" {
		t.Fatalf("unexpected imported storage-row: got=%x err=%v", got, err)
	}
}

func TestImportDbLiteVerbatimAccountAndExcludedTmpStores(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lite-src")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	const tipNum int64 = 89189968
	const splitNum int64 = tipNum - 65536 + 1 // DbLite.getSecondBlock == 89124433

	emptyRoot, err := block.CalcTxTrieRoot(nil)
	if err != nil {
		t.Fatal(err)
	}
	gen := &core.Block{
		BlockHeader: &core.BlockHeader{
			RawData: &core.BlockHeaderRaw{Number: 0, Timestamp: 1529891469000, TxTrieRoot: emptyRoot},
		},
	}
	genID, err := block.ID(gen)
	if err != nil {
		t.Fatal(err)
	}
	parentID := make([]byte, 32)
	binary.BigEndian.PutUint64(parentID[:8], uint64(tipNum-1))
	parentID[31] = 0xaa
	tip := &core.Block{
		BlockHeader: &core.BlockHeader{
			RawData: &core.BlockHeaderRaw{
				Number:     tipNum,
				ParentHash: parentID,
				Timestamp:  1798244940000,
				TxTrieRoot: emptyRoot,
			},
		},
	}
	tipID, err := block.ID(tip)
	if err != nil {
		t.Fatal(err)
	}

	writeStore := func(name string, kv map[string][]byte) {
		h, err := leveldb.OpenFile(filepath.Join(dir, name), nil)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		for k, v := range kv {
			if err := h.Put([]byte(k), v, nil); err != nil {
				t.Fatalf("put %s: %v", name, err)
			}
		}
		if err := h.Close(); err != nil {
			t.Fatalf("close %s: %v", name, err)
		}
	}

	encodeTmpKey := func(store string, key []byte) []byte {
		out := make([]byte, 4+len(store)+len(key))
		binary.BigEndian.PutUint32(out[:4], uint32(len(store)))
		copy(out[4:], store)
		copy(out[4+len(store):], key)
		return out
	}

	genRaw, _ := (proto.MarshalOptions{Deterministic: true}).Marshal(gen)
	tipRaw, _ := (proto.MarshalOptions{Deterministic: true}).Marshal(tip)
	addr := append([]byte{0x41}, make([]byte, 20)...)
	addr[20] = 0x77
	// Verbatim account row as written by DbLite.recover(): AssetOptimized=true
	// with inline AssetV2 delta (1005224 updated, 1000001 zeroed out).
	accProto := &core.Account{
		Address:        addr,
		AssetOptimized: true,
		AssetV2: map[string]int64{
			"1005224": 87808367960,
			"1000001": 0,
		},
	}
	accRaw, _ := (proto.MarshalOptions{Deterministic: true}).Marshal(accProto)

	writeStore("properties", map[string][]byte{
		"latest_block_header_number":    be(tipNum),
		"latest_block_header_hash":      tipID,
		"latest_block_header_timestamp": be(tip.BlockHeader.RawData.Timestamp),
		"ALLOW_ASSET_OPTIMIZATION":      be(1),
	})
	writeStore("block", map[string][]byte{
		string(genID): genRaw,
		string(tipID): tipRaw,
	})
	writeStore("block-index", map[string][]byte{
		string(be(0)):      genID,
		string(be(tipNum)): tipID,
	})
	writeStore("account", map[string][]byte{
		string(addr): accRaw,
	})
	writeStore("account-asset", map[string][]byte{
		string(append(append([]byte(nil), addr...), "1005224"...)): be(100), // stale, overridden by inline 87808367960
		string(append(append([]byte(nil), addr...), "1000001"...)): be(500), // stale, deleted by inline 0
		string(append(append([]byte(nil), addr...), "1000002"...)): be(999), // preserved from account-asset
	})
	// tmp contains the verbatim account plus excluded non-imported stores
	// (section-bloom, tree-block-index, IncrementalMerkleTree, transactionRetStore).
	writeStore("tmp", map[string][]byte{
		string(encodeTmpKey("account", addr)):                       append([]byte{3}, accRaw...),
		string(encodeTmpKey("section-bloom", []byte("b1"))):         append([]byte{3}, []byte("bloom")...),
		string(encodeTmpKey("tree-block-index", []byte("t1"))):      append([]byte{3}, []byte("tree")...),
		string(encodeTmpKey("IncrementalMerkleTree", []byte("m1"))): append([]byte{3}, []byte("zk")...),
		string(encodeTmpKey("transactionRetStore", []byte("r1"))):   append([]byte{3}, []byte("ret")...),
	})
	if err := os.WriteFile(filepath.Join(dir, "info.properties"), []byte("split_block_num=89124433\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if splitNum != 89124433 {
		t.Fatalf("unexpected splitNum %d", splitNum)
	}

	// Strict InspectLevelDBForGenesis must still reject missing section-bloom.
	if _, err := InspectLevelDBForGenesis(dir, hex.EncodeToString(genID)); err == nil {
		t.Fatal("expected strict InspectLevelDBForGenesis to reject missing section-bloom")
	}

	// ImportLevelDBToPebble must succeed and reconcile inline + split TRC10 balances.
	outDir := filepath.Join(t.TempDir(), "lite-pebble")
	rep, err := ImportLevelDBToPebble(ImportOptions{
		SourceDir:       dir,
		TargetDir:       outDir,
		Network:         "mainnet",
		ExpectedGenesis: hex.EncodeToString(genID),
	})
	if err != nil {
		t.Fatalf("ImportLevelDBToPebble failed: %v", err)
	}
	if rep.Tip.Number != tipNum || rep.Tip.FlushedRows != 1 {
		t.Fatalf("unexpected tip report: %+v", rep.Tip)
	}

	kv, err := db.OpenPebble(outDir)
	if err != nil {
		t.Fatal(err)
	}
	defer kv.Close()
	gotRaw, err := kv.Get(append([]byte("a/"), addr...))
	if err != nil {
		t.Fatalf("read imported account: %v", err)
	}
	var got core.Account
	if err := proto.Unmarshal(gotRaw, &got); err != nil {
		t.Fatal(err)
	}
	if got.AssetOptimized {
		t.Fatal("expected imported Pebble account to clear AssetOptimized")
	}
	if got.AssetV2["1005224"] != 87808367960 {
		t.Fatalf("asset 1005224 = %d, want 87808367960", got.AssetV2["1005224"])
	}
	if got.AssetV2["1000002"] != 999 {
		t.Fatalf("asset 1000002 = %d, want 999", got.AssetV2["1000002"])
	}
	if _, exists := got.AssetV2["1000001"]; exists {
		t.Fatalf("expected zeroed asset 1000001 to be deleted, got %v", got.AssetV2)
	}
}
