package node

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	gotroncrypto "github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func TestConfigStorageRetentionValidation(t *testing.T) {
	dir := t.TempDir()
	writeCfg := func(name string, storage map[string]any) string {
		raw, err := json.Marshal(map[string]any{"storage": storage})
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	if _, err := config.Load(writeCfg("too-small.json", map[string]any{"retainBlocks": 100})); err == nil {
		t.Fatalf("expected retainBlocks=100 (< %d) to be rejected", config.MinRetainBlocks)
	}
	if _, err := config.Load(writeCfg("neg-cache.json", map[string]any{"cacheMB": -1})); err == nil {
		t.Fatal("expected negative cacheMB to be rejected")
	}
	cfg, err := config.Load(writeCfg("valid.json", map[string]any{
		"dir":          "pebble-data",
		"engine":       "pebble",
		"cacheMB":      1024,
		"maxOpenFiles": 2048,
		"retainBlocks": 2048,
	}))
	if err != nil {
		t.Fatalf("expected valid storage config, got: %v", err)
	}
	if cfg.Storage.CacheMB != 1024 || cfg.Storage.MaxOpenFiles != 2048 || cfg.Storage.RetainBlocks != 2048 {
		t.Fatalf("unexpected parsed storage config: %+v", cfg.Storage)
	}
}

func TestRollingBlockRetentionPrunesAndReopensMainnetPebble(t *testing.T) {
	cfg, err := config.Load("../../configs/mainnet-sync.example.json")
	if err != nil {
		t.Fatal(err)
	}
	pebbleDir := filepath.Join(t.TempDir(), "mainnet-pebble")
	cfg.Storage.Dir = pebbleDir
	cfg.Storage.Engine = "pebble"
	cfg.Storage.CacheMB = 16
	cfg.Storage.MaxOpenFiles = 256
	cfg.Storage.RetainBlocks = config.MinRetainBlocks // 512

	// Create 27 deterministic SR signers for slot scheduling.
	signers := make([]*gotroncrypto.BlockSigner, 27)
	schedule := make([]byte, 27*21)
	for i := 0; i < 27; i++ {
		s, err := gotroncrypto.NewBlockSignerHex(fmt.Sprintf("%064x", i+1))
		if err != nil {
			t.Fatal(err)
		}
		signers[i] = s
		copy(schedule[i*21:], s.Address())
	}

	store, err := db.OpenWithOptions(pebbleDir, "pebble", db.PebbleOptions{
		CacheMB:      cfg.Storage.CacheMB,
		MaxOpenFiles: cfg.Storage.MaxOpenFiles,
	})
	if err != nil {
		t.Fatal(err)
	}

	root, err := cfg.Genesis.Block()
	if err != nil {
		t.Fatal(err)
	}
	rootID := localBlockID(t, root)
	if err := persistChainRoot(store, root); err != nil {
		t.Fatal(err)
	}

	const importHeight int64 = 100
	const totalNewBlocks int64 = 640
	baseTS := int64(1700000001000) // aligned to 3000ms slots below
	baseTS -= baseTS % 3000

	// Build anchor block #100.
	anchorRaw := &core.BlockHeaderRaw{
		Number:         importHeight,
		ParentHash:     rootID,
		Timestamp:      baseTS,
		TxTrieRoot:     make([]byte, 32),
		WitnessAddress: signers[0].Address(),
	}
	anchor := &core.Block{BlockHeader: &core.BlockHeader{RawData: anchorRaw}}
	anchorID := localBlockID(t, anchor)
	anchorBody, err := deterministicProto.Marshal(anchor)
	if err != nil {
		t.Fatal(err)
	}

	if err := persistChainHead(store, anchor); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(storedBlockKey(anchorID), anchorBody); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(chainImportAnchorKey, anchorID); err != nil {
		t.Fatal(err)
	}
	if err := store.Put([]byte(localTxIndexTip), anchorID); err != nil {
		t.Fatal(err)
	}
	st := state.New(db.NewDatabase(store))
	for k, v := range map[string]int64{
		"LATEST_BLOCK_HEADER_TIMESTAMP": baseTS,
		nileSolidProperty:               importHeight,
		"ALLOW_MULTI_SIGN":              0,
		"CONSENSUS_LOGIC_OPTIMIZATION":  1,
		"state_flag":                    0,
		"BLOCK_FILLED_SLOTS_INDEX":      0,
	} {
		if err := st.Properties.PutInt64([]byte(k), v); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SaveRecentBlock(anchorID); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.SaveNextMaintenanceTime(baseTS + (totalNewBlocks+100)*3000); err != nil {
		t.Fatal(err)
	}
	if err := store.Put([]byte("p/BLOCK_FILLED_SLOTS"), bytes.Repeat([]byte("1"), 128)); err != nil {
		t.Fatal(err)
	}
	for _, s := range signers {
		if err := st.Witnesses.Put(&core.Witness{Address: s.Address(), VoteCount: 1, IsJobs: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Put([]byte(activeScheduleKey), schedule); err != nil {
		t.Fatal(err)
	}

	// Open Node over the seeded Pebble database and enable solidification + rolling retention.
	n := New(cfg, Options{Mode: ModeFullNode, P2PDisabled: true}, slog.Default())
	if err := n.openCommittedLedger(store); err != nil {
		t.Fatalf("openCommittedLedger: %v", err)
	}
	n.manager.SetSolidifyRetention(32)
	n.manager.SetBlockRetention(cfg.Storage.RetainBlocks)

	// Push 640 signed Mainnet blocks (height 101..740), enough to solidify past 100+512.
	blockIDs := map[int64][]byte{importHeight: anchorID}
	parentID := anchorID
	for i := int64(1); i <= totalNewBlocks; i++ {
		num := importHeight + i
		ts := baseTS + i*3000
		slot := int((ts / 3000) % 27)
		signer := signers[slot]

		b := mkBlock(t, num, parentID, ts)
		b.BlockHeader.RawData.WitnessAddress = signer.Address()
		rawBytes, err := proto.Marshal(b.BlockHeader.RawData)
		if err != nil {
			t.Fatal(err)
		}
		sig, err := signer.Sign(gotroncrypto.Sha256(rawBytes))
		if err != nil {
			t.Fatal(err)
		}
		b.BlockHeader.WitnessSignature = sig

		if err := n.manager.PushBlock(b); err != nil {
			t.Fatalf("PushBlock #%d failed: %v", num, err)
		}
		id := localBlockID(t, b)
		blockIDs[num] = id
		parentID = id
	}

	// Verify meta/chain/import-anchor advanced cleanly above importHeight (100).
	newAnchorID, err := store.Get(chainImportAnchorKey)
	if err != nil {
		t.Fatalf("read advanced import-anchor: %v", err)
	}
	newAnchorNum := block.NumberFromID(newAnchorID)
	if newAnchorNum <= importHeight {
		t.Fatalf("expected import-anchor to advance past %d, got %d", importHeight, newAnchorNum)
	}
	if !bytes.Equal(newAnchorID, blockIDs[newAnchorNum]) {
		t.Fatalf("import-anchor ID mismatch at height %d", newAnchorNum)
	}

	// Verify pruned heights (< newAnchorNum) were deleted from Pebble and memory,
	// while genesis (0) and retained heights (>= newAnchorNum) remain intact.
	if has, err := store.Has(storedBlockKey(rootID)); err != nil || !has {
		t.Fatalf("genesis block 0 must never be pruned: has=%v err=%v", has, err)
	}
	for h := importHeight; h < newAnchorNum; h++ {
		has, err := store.Has(storedBlockKey(blockIDs[h]))
		if err != nil {
			t.Fatal(err)
		}
		if has {
			t.Fatalf("expected pruned block #%d to be deleted from Pebble", h)
		}
		if _, inMem := n.manager.verifiedCanonicalIDs[h]; inMem {
			t.Fatalf("expected pruned height #%d to be evicted from verifiedCanonicalIDs", h)
		}
	}
	for h := newAnchorNum; h <= importHeight+totalNewBlocks; h++ {
		has, err := store.Has(storedBlockKey(blockIDs[h]))
		if err != nil {
			t.Fatal(err)
		}
		if !has {
			t.Fatalf("expected retained block #%d to remain in Pebble", h)
		}
	}

	// Cleanly stop (which flushes up to solid and may advance import-anchor further)
	// and reopen a brand-new Node against the pruned Pebble DB.
	if err := n.checkpointJournal(); err != nil {
		t.Fatalf("checkpointJournal: %v", err)
	}
	finalAnchorID, err := store.Get(chainImportAnchorKey)
	if err != nil {
		t.Fatalf("read final import-anchor: %v", err)
	}
	finalAnchorNum := block.NumberFromID(finalAnchorID)
	if finalAnchorNum < newAnchorNum {
		t.Fatalf("final import-anchor regressed: got %d < %d", finalAnchorNum, newAnchorNum)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := db.OpenWithOptions(pebbleDir, "pebble", db.PebbleOptions{
		CacheMB:      cfg.Storage.CacheMB,
		MaxOpenFiles: cfg.Storage.MaxOpenFiles,
	})
	if err != nil {
		t.Fatalf("reopen pebble: %v", err)
	}
	defer reopened.Close()

	n2 := New(cfg, Options{Mode: ModeFullNode, P2PDisabled: true}, slog.Default())
	if err := n2.openCommittedLedger(reopened); err != nil {
		t.Fatalf("reopen openCommittedLedger after rolling prune failed: %v", err)
	}
	if gotHead := n2.manager.Head().Num; gotHead != importHeight+totalNewBlocks {
		t.Fatalf("reopened head = %d, want %d", gotHead, importHeight+totalNewBlocks)
	}
	if _, err := n2.manager.BlockByNumber(finalAnchorNum); err != nil {
		t.Fatalf("BlockByNumber(finalAnchorNum=%d) after reopen failed: %v", finalAnchorNum, err)
	}
	if _, err := n2.manager.BlockByNumber(finalAnchorNum - 1); err == nil {
		t.Fatalf("expected pruned BlockByNumber(%d) after reopen to fail", finalAnchorNum-1)
	}
	if _, err := n2.manager.BlockByNumber(importHeight + totalNewBlocks); err != nil {
		t.Fatalf("BlockByNumber(head) after reopen failed: %v", err)
	}
	if _, err := n2.manager.BlockByNumber(0); err != nil {
		t.Fatalf("BlockByNumber(0) genesis after reopen failed: %v", err)
	}
}
