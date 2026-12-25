package checkpoint

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/journal"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/storage"
	"github.com/syndtr/goleveldb/leveldb/util"
)

func buildCppStyleLevelDBStore(t *testing.T, dir string, manifestLastSeqOverride uint64) {
	t.Helper()
	storeDir := filepath.Join(dir, "properties")
	db, err := leveldb.OpenFile(storeDir, nil)
	if err != nil {
		t.Fatalf("open seed leveldb: %v", err)
	}
	if err := db.Put([]byte("sst_only"), []byte("from_sst"), nil); err != nil {
		t.Fatalf("put sst_only: %v", err)
	}
	if err := db.Put([]byte("overwritten"), []byte("old_sst_val"), nil); err != nil {
		t.Fatalf("put overwritten: %v", err)
	}
	if err := db.Put([]byte("deleted_in_wal"), []byte("stale_val"), nil); err != nil {
		t.Fatalf("put deleted_in_wal: %v", err)
	}
	// Force flush to SST and rotate to a fresh empty WAL before closing.
	if err := db.CompactRange(util.Range{}); err != nil {
		t.Fatalf("compact seed leveldb: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close seed leveldb: %v", err)
	}

	// Read CURRENT and find the active journal file number from MANIFEST.
	curRaw, err := os.ReadFile(filepath.Join(storeDir, "CURRENT"))
	if err != nil {
		t.Fatalf("read CURRENT: %v", err)
	}
	manifestName := strings.TrimSpace(string(curRaw))
	manifestPath := filepath.Join(storeDir, manifestName)
	mf, err := os.Open(manifestPath)
	if err != nil {
		t.Fatalf("open manifest: %v", err)
	}
	rawRecords, logNum, _, lastSeq, ok := scanManifest(mf)
	_ = mf.Close()
	if !ok {
		t.Fatalf("scanManifest failed on seed store")
	}

	// Write a C++ LevelDB active WAL starting right after lastSeq, including an
	// empty WriteBatch (count=0) as java-tron emits on no-op block commits,
	// plus puts and a delete spanning [lastSeq+1 .. lastSeq+4].
	walPath := filepath.Join(storeDir, storage.FileDesc{Type: storage.TypeJournal, Num: logNum}.String())
	wf, err := os.Create(walPath)
	if err != nil {
		t.Fatalf("create wal: %v", err)
	}
	jw := journal.NewWriter(wf)
	writeRawBatch := func(seq uint64, count uint32, body []byte) {
		w, err := jw.Next()
		if err != nil {
			t.Fatalf("wal next: %v", err)
		}
		var hdr [12]byte
		binary.LittleEndian.PutUint64(hdr[0:8], seq)
		binary.LittleEndian.PutUint32(hdr[8:12], count)
		if _, err := w.Write(hdr[:]); err != nil {
			t.Fatalf("wal write hdr: %v", err)
		}
		if len(body) > 0 {
			if _, err := w.Write(body); err != nil {
				t.Fatalf("wal write body: %v", err)
			}
		}
	}
	encodePut := func(k, v string) []byte {
		var b bytes.Buffer
		b.WriteByte(1) // keyTypeVal
		var tmp [binary.MaxVarintLen64]byte
		b.Write(tmp[:binary.PutUvarint(tmp[:], uint64(len(k)))])
		b.WriteString(k)
		b.Write(tmp[:binary.PutUvarint(tmp[:], uint64(len(v)))])
		b.WriteString(v)
		return b.Bytes()
	}
	encodeDel := func(k string) []byte {
		var b bytes.Buffer
		b.WriteByte(0) // keyTypeDel
		var tmp [binary.MaxVarintLen64]byte
		b.Write(tmp[:binary.PutUvarint(tmp[:], uint64(len(k)))])
		b.WriteString(k)
		return b.Bytes()
	}

	baseSeq := lastSeq + 1
	writeRawBatch(baseSeq, 0, nil) // empty batch (java-tron style)
	writeRawBatch(baseSeq, 1, encodePut("overwritten", "new_wal_val"))
	writeRawBatch(baseSeq+1, 0, nil) // another empty batch
	writeRawBatch(baseSeq+1, 2, append(encodePut("wal_only", "from_wal"), encodeDel("deleted_in_wal")...))
	writeRawBatch(baseSeq+3, 1, encodePut("latest_block_header_number", "73860193"))
	if err := jw.Close(); err != nil {
		t.Fatalf("close wal writer: %v", err)
	}
	if err := wf.Close(); err != nil {
		t.Fatalf("close wal file: %v", err)
	}

	// Simulate C++ LevelDB background compaction writing a VersionEdit into
	// MANIFEST whose last_sequence_ already reflects writes in the active WAL.
	var mbuf bytes.Buffer
	mjw := journal.NewWriter(&mbuf)
	for _, rec := range rawRecords {
		w, err := mjw.Next()
		if err != nil {
			t.Fatalf("manifest rewrite next: %v", err)
		}
		if _, err := w.Write(rec); err != nil {
			t.Fatalf("manifest rewrite write: %v", err)
		}
	}
	w, err := mjw.Next()
	if err != nil {
		t.Fatalf("manifest patch next: %v", err)
	}
	var edit [1 + binary.MaxVarintLen64]byte
	edit[0] = 4 // recSeqNum
	n := binary.PutUvarint(edit[1:], baseSeq+manifestLastSeqOverride)
	if _, err := w.Write(edit[:1+n]); err != nil {
		t.Fatalf("manifest patch write: %v", err)
	}
	if err := mjw.Close(); err != nil {
		t.Fatalf("manifest close: %v", err)
	}
	if err := os.WriteFile(manifestPath, mbuf.Bytes(), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

func TestReadOnlyLevelDBOpensCppCompactionAheadManifest(t *testing.T) {
	dir := t.TempDir()
	// Active WAL covers baseSeq .. baseSeq+3 (endSeq = baseSeq+4).
	// Set MANIFEST lastSeq = baseSeq+3 (exact C++ LevelDB concurrent compaction case).
	buildCppStyleLevelDBStore(t, dir, 3)

	// Confirm raw goleveldb rejects this valid C++ LevelDB store under StrictAll.
	rawStor, err := storage.OpenFile(filepath.Join(dir, "properties"), true)
	if err != nil {
		t.Fatalf("open raw storage: %v", err)
	}
	if db, err := leveldb.Open(rawStor, &opt.Options{ReadOnly: true, ErrorIfMissing: true, Strict: opt.StrictAll}); err == nil {
		_ = db.Close()
		_ = rawStor.Close()
		t.Fatalf("expected stock goleveldb to fail with invalid sequence number")
	} else if !strings.Contains(err.Error(), "invalid sequence number") {
		_ = rawStor.Close()
		t.Fatalf("unexpected stock goleveldb error: %v", err)
	}
	_ = rawStor.Close()

	// Our read-only checkpoint tables wrapper must open it cleanly without
	// modifying disk and expose both SST and WAL state accurately.
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	ts := &tables{root: root, db: make(map[string]table)}
	defer ts.close()

	db, err := ts.open("properties")
	if err != nil {
		t.Fatalf("tables.open failed on C++ LevelDB WAL: %v", err)
	}

	check := func(k, want string) {
		t.Helper()
		got, err := db.Get([]byte(k), nil)
		if err != nil {
			t.Fatalf("Get(%q): %v", k, err)
		}
		if string(got) != want {
			t.Fatalf("Get(%q) = %q, want %q", k, got, want)
		}
	}
	check("sst_only", "from_sst")
	check("overwritten", "new_wal_val")
	check("wal_only", "from_wal")
	check("latest_block_header_number", "73860193")

	if _, err := db.Get([]byte("deleted_in_wal"), nil); err != leveldb.ErrNotFound {
		t.Fatalf("expected deleted_in_wal to be deleted by WAL, got err=%v", err)
	}

	// Ensure iterator also sees the merged SST+WAL view consistently.
	seen := map[string]string{}
	it := db.NewIterator(nil, nil)
	for it.Next() {
		seen[string(it.Key())] = string(it.Value())
	}
	it.Release()
	if err := it.Error(); err != nil {
		t.Fatalf("iterator error: %v", err)
	}
	if len(seen) != 4 || seen["overwritten"] != "new_wal_val" || seen["wal_only"] != "from_wal" {
		t.Fatalf("unexpected iterator contents: %v", seen)
	}

	// Verify file generation tracking remains happy (no files mutated).
	propRoot, err := root.OpenRoot("properties")
	if err != nil {
		t.Fatalf("reopen properties root: %v", err)
	}
	defer propRoot.Close()
	if err := ts.db["properties"].fs.unchanged(propRoot); err != nil {
		t.Fatalf("unchanged check failed: %v", err)
	}
}

func TestReadOnlyLevelDBRejectsTruncatedWALBelowManifestSeq(t *testing.T) {
	dir := t.TempDir()
	// WAL only reaches baseSeq+4, while MANIFEST claims baseSeq+50 -> genuinely truncated WAL!
	buildCppStyleLevelDBStore(t, dir, 50)

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	ts := &tables{root: root, db: make(map[string]table)}
	defer ts.close()

	if _, err := ts.open("properties"); err == nil {
		t.Fatalf("expected truncated WAL below manifest lastSeq to fail")
	} else if !strings.Contains(err.Error(), "invalid sequence number") {
		t.Fatalf("unexpected error for truncated WAL: %v", err)
	}
}

func padFileTo64KiB(t *testing.T, path string, corruptTrailingByte bool) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	target := ((len(raw) / 65536) + 1) * 65536
	padded := make([]byte, target)
	copy(padded, raw)
	if corruptTrailingByte {
		padded[len(padded)-1] = 0x55
	}
	if err := os.WriteFile(path, padded, 0o644); err != nil {
		t.Fatalf("write padded %s: %v", path, err)
	}
}

func TestReadOnlyLevelDBOpensMmapZeroPaddedManifestAndWAL(t *testing.T) {
	dir := t.TempDir()
	buildCppStyleLevelDBStore(t, dir, 3)

	storeDir := filepath.Join(dir, "properties")
	curRaw, err := os.ReadFile(filepath.Join(storeDir, "CURRENT"))
	if err != nil {
		t.Fatalf("read CURRENT: %v", err)
	}
	manifestPath := filepath.Join(storeDir, strings.TrimSpace(string(curRaw)))
	padFileTo64KiB(t, manifestPath, false)

	// Also zero-pad the active .log file to 64 KiB (C++ PosixMmapFile behavior).
	entries, err := os.ReadDir(storeDir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".log") {
			padFileTo64KiB(t, filepath.Join(storeDir, e.Name()), false)
		}
	}

	// Stock goleveldb fails with "zero header" under StrictAll.
	rawStor, err := storage.OpenFile(storeDir, true)
	if err != nil {
		t.Fatalf("open raw storage: %v", err)
	}
	if db, err := leveldb.Open(rawStor, &opt.Options{ReadOnly: true, ErrorIfMissing: true, Strict: opt.StrictAll}); err == nil {
		_ = db.Close()
		_ = rawStor.Close()
		t.Fatalf("expected stock goleveldb to reject 64KiB zero-padded MANIFEST")
	} else if !strings.Contains(err.Error(), "zero header") {
		_ = rawStor.Close()
		t.Fatalf("unexpected stock goleveldb error: %v", err)
	}
	_ = rawStor.Close()

	// Our read-only checkpoint tables wrapper opens BOTH zero-padded MANIFEST
	// and zero-padded compaction-ahead WAL cleanly!
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	ts := &tables{root: root, db: make(map[string]table)}
	defer ts.close()

	db, err := ts.open("properties")
	if err != nil {
		t.Fatalf("tables.open failed on zero-padded C++ LevelDB store: %v", err)
	}
	got, err := db.Get([]byte("latest_block_header_number"), nil)
	if err != nil || string(got) != "73860193" {
		t.Fatalf("Get(latest_block_header_number) = %q, err=%v", got, err)
	}
	got, err = db.Get([]byte("sst_only"), nil)
	if err != nil || string(got) != "from_sst" {
		t.Fatalf("Get(sst_only) = %q, err=%v", got, err)
	}
}

func TestReadOnlyLevelDBRejectsNonZeroDataAfterZeroHeader(t *testing.T) {
	dir := t.TempDir()
	buildCppStyleLevelDBStore(t, dir, 3)

	storeDir := filepath.Join(dir, "properties")
	curRaw, err := os.ReadFile(filepath.Join(storeDir, "CURRENT"))
	if err != nil {
		t.Fatalf("read CURRENT: %v", err)
	}
	manifestPath := filepath.Join(storeDir, strings.TrimSpace(string(curRaw)))
	padFileTo64KiB(t, manifestPath, true)

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	ts := &tables{root: root, db: make(map[string]table)}
	defer ts.close()

	if _, err := ts.open("properties"); err == nil {
		t.Fatalf("expected non-zero byte in zero-padded tail to be rejected")
	} else if !strings.Contains(err.Error(), "zero header") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestVerifyFlushSkipsLitePrunedHistoryStoreOnlyWhenSplitMatches(t *testing.T) {
	dir := t.TempDir()

	// Seed properties and tmp with one matching properties row and one
	// transactionRetStore row (which LiteFullNodeTool removes).
	propDB, err := leveldb.OpenFile(filepath.Join(dir, "properties"), nil)
	if err != nil {
		t.Fatalf("open properties: %v", err)
	}
	if err := propDB.Put([]byte("k1"), []byte("v1"), nil); err != nil {
		t.Fatalf("put k1: %v", err)
	}
	_ = propDB.Close()

	tmpDB, err := leveldb.OpenFile(filepath.Join(dir, "tmp"), nil)
	if err != nil {
		t.Fatalf("open tmp: %v", err)
	}
	encodeTmpKey := func(store, k string) []byte {
		out := make([]byte, 4+len(store)+len(k))
		binary.BigEndian.PutUint32(out[:4], uint32(len(store)))
		copy(out[4:], store)
		copy(out[4+len(store):], k)
		return out
	}
	if err := tmpDB.Put(encodeTmpKey("properties", "k1"), append([]byte{3}, []byte("v1")...), nil); err != nil {
		t.Fatalf("put tmp properties: %v", err)
	}
	if err := tmpDB.Put(encodeTmpKey("transactionRetStore", "ret1"), append([]byte{3}, []byte("receipt")...), nil); err != nil {
		t.Fatalf("put tmp transactionRetStore: %v", err)
	}
	_ = tmpDB.Close()

	runVerify := func(tip int64) (int, error) {
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatalf("open root: %v", err)
		}
		ts := &tables{root: root, db: make(map[string]table)}
		defer ts.close()
		props, err := ts.open("properties")
		if err != nil {
			t.Fatalf("open props: %v", err)
		}
		return ts.verifyFlush(props, tip)
	}

	// Without info.properties, missing transactionRetStore must fail.
	if _, err := runVerify(73860193); err == nil || !strings.Contains(err.Error(), "transactionRetStore") {
		t.Fatalf("expected missing transactionRetStore to fail without info.properties, got: %v", err)
	}

	// With mismatched split_block_num, missing transactionRetStore must still fail.
	if err := os.WriteFile(filepath.Join(dir, "info.properties"), []byte("#comment\nsplit_block_num=73860192\n"), 0o644); err != nil {
		t.Fatalf("write mismatched info.properties: %v", err)
	}
	if _, err := runVerify(73860193); err == nil || !strings.Contains(err.Error(), "transactionRetStore") {
		t.Fatalf("expected mismatched split_block_num to fail, got: %v", err)
	}

	// With matching split_block_num=73860193, pruned transactionRetStore is skipped
	// while non-pruned properties row is still strictly verified.
	if err := os.WriteFile(filepath.Join(dir, "info.properties"), []byte("#Generated\nsplit_block_num=73860193\n"), 0o644); err != nil {
		t.Fatalf("write matching info.properties: %v", err)
	}
	n, err := runVerify(73860193)
	if err != nil {
		t.Fatalf("expected matching Lite split verifyFlush to succeed, got: %v", err)
	}
	if n != 1 {
		t.Fatalf("verified row count = %d, want 1", n)
	}
}

var _ io.Reader = (*bytesStorageReader)(nil)
