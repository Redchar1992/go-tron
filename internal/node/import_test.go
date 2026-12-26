package node

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"io"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syndtr/goleveldb/leveldb"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func writeNativeStore(t *testing.T, dir, name string, kvs ...[]byte) {
	t.Helper()
	h, err := leveldb.OpenFile(filepath.Join(dir, name), nil)
	if err != nil {
		t.Fatalf("open native store %s: %v", name, err)
	}
	for i := 0; i+1 < len(kvs); i += 2 {
		if err := h.Put(kvs[i], kvs[i+1], nil); err != nil {
			_ = h.Close()
			t.Fatalf("put %s: %v", name, err)
		}
	}
	if err := h.Close(); err != nil {
		t.Fatalf("close %s: %v", name, err)
	}
}

func TestImportNileNativeSnapshotBootStorageAndAdvance(t *testing.T) {
	cfg, err := config.Load("../../configs/nile-sync.example.json")
	if err != nil {
		t.Fatal(err)
	}
	genesisBlock, err := cfg.Genesis.Block()
	if err != nil {
		t.Fatal(err)
	}
	chain, ids := loadNileSyncFixture(t) // real Nile blocks #1, #2, #3

	// Construct a cold, consolidated native Nile java-tron LevelDB snapshot at height S = 2,
	// intentionally omitting block 0 from the block store (Lite snapshot behavior).
	srcDir := filepath.Join(t.TempDir(), "nile-native-db")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	genesisRaw, _ := hex.DecodeString(checkpoint.NileGenesis)
	tip := chain[1] // Nile block #2
	tipID := ids[1][:]
	tipBytes, err := (proto.MarshalOptions{Deterministic: true}).Marshal(tip)
	if err != nil {
		t.Fatal(err)
	}
	blk1Bytes, err := (proto.MarshalOptions{Deterministic: true}).Marshal(chain[0])
	if err != nil {
		t.Fatal(err)
	}
	be64 := func(n int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(n)) }

	writeNativeStore(t, srcDir, "block-index",
		be64(0), genesisRaw,
		be64(1), ids[0][:],
		be64(2), tipID,
	)
	writeNativeStore(t, srcDir, "block",
		ids[0][:], blk1Bytes,
		tipID, tipBytes,
	)
	writeNativeStore(t, srcDir, "properties",
		[]byte("latest_block_header_number"), be64(2),
		[]byte("latest_block_header_hash"), tipID,
		[]byte("latest_block_header_timestamp"), be64(tip.GetBlockHeader().GetRawData().GetTimestamp()),
		[]byte("LATEST_SOLIDIFIED_BLOCK_NUM"), be64(2),
		[]byte("CONSENSUS_LOGIC_OPTIMIZATION"), be64(1),
		[]byte("ALLOW_MULTI_SIGN"), be64(0),
		[]byte("state_flag"), be64(0),
		[]byte("BLOCK_FILLED_SLOTS"), bytes.Repeat([]byte("1"), 128),
		[]byte("BLOCK_FILLED_SLOTS_INDEX"), be64(0),
		[]byte("NEXT_MAINTENANCE_TIME"), be64(chain[2].BlockHeader.RawData.Timestamp+60000),
		[]byte("ALLOW_ASSET_OPTIMIZATION"), be64(1),
		[]byte("ALLOW_TVM_SHANGHAI"), be64(1),
		[]byte("ENERGY_FEE"), be64(420),
		[]byte("TOTAL_SIGN_NUM"), []byte{0, 0, 0, 5},
	)

	// Account with optimized TRC10 balance stored in account-asset.
	acctAddr := append([]byte{0x41}, bytes.Repeat([]byte{0x12}, 20)...)
	acctBytes, _ := (proto.MarshalOptions{Deterministic: true}).Marshal(&core.Account{
		Address:        acctAddr,
		Balance:        9_876_543,
		AssetOptimized: true,
	})
	writeNativeStore(t, srcDir, "account", acctAddr, acctBytes)
	writeNativeStore(t, srcDir, "account-asset", append(bytes.Clone(acctAddr), []byte("1000016")...), be64(555_000))

	// Controlled full committee from the next 27 signed headers. A partial
	// native table must not change the denominator used by DPoS.
	signed := signedNileBlocks(t)
	order := make([]byte, 27*21)
	var rows [][]byte
	for _, b := range signed[3:30] {
		h := b.BlockHeader.RawData
		copy(order[21*(h.Timestamp/3000%27):], h.WitnessAddress)
		w, err := proto.Marshal(&core.Witness{Address: h.WitnessAddress, VoteCount: 1000, IsJobs: true})
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, h.WitnessAddress, w)
	}
	writeNativeStore(t, srcDir, "witness", rows...)
	writeNativeStore(t, srcDir, "witness_schedule", []byte("active_witnesses"), order)
	writeNativeStore(t, srcDir, "recent-block", tipID[6:8], tipID[8:16])

	// Contract metadata + runtime code + native physical storage-row!
	contractAddr := append([]byte{0x41}, bytes.Repeat([]byte{0x34}, 20)...)
	meta := &core.SmartContract{
		ContractAddress:            contractAddr,
		OriginAddress:              acctAddr,
		ConsumeUserResourcePercent: 100,
		Version:                    1,
	}
	metaBytes, _ := (proto.MarshalOptions{Deterministic: true}).Marshal(meta)
	var slot, word [32]byte
	slot[31] = 7
	word[31] = 0x99
	physKey, err := checkpoint.PhysicalRowKey(contractAddr, slot, meta)
	if err != nil {
		t.Fatal(err)
	}
	writeNativeStore(t, srcDir, "contract", contractAddr, metaBytes)
	writeNativeStore(t, srcDir, "code", contractAddr, []byte{0x60, 0x07, 0x54, 0x00})
	writeNativeStore(t, srcDir, "storage-row", physKey[:], word[:])

	// Delegation & reward-vi: negative-cycle current brokerage (-1), protobuf
	// account-vote snapshot, and migrated historical Vi row in reward-vi.
	witnessAddr := make([]byte, 21)
	witnessAddr[0] = 0x41
	witnessAddr[20] = 0x77
	voteSnapAcc, err := proto.Marshal(&core.Account{
		Address: acctAddr,
		Votes: []*core.Vote{
			{VoteAddress: witnessAddr, VoteCount: 12345},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantVi := big.NewInt(9_876_543_210_987)
	writeNativeStore(t, srcDir, "reward-vi",
		[]byte("100-"+hex.EncodeToString(witnessAddr)+"-vi"), wantVi.Bytes(),
	)
	writeNativeStore(t, srcDir, "delegation",
		[]byte("-1-"+hex.EncodeToString(witnessAddr)+"-brokerage"), binary.BigEndian.AppendUint32(nil, 15),
		[]byte("100-"+hex.EncodeToString(acctAddr)+"-account-vote"), voteSnapAcc,
	)

	// Empty trans table (so HasTxIndex is true at tip #2).
	writeNativeStore(t, srcDir, "trans")

	// Negative control: importing a Nile snapshot under MainnetGenesis must fail
	// and leave neither target nor staging directory behind.
	wrongTarget := filepath.Join(t.TempDir(), "wrong-network-pebble")
	_, err = checkpoint.ImportLevelDBToPebble(checkpoint.ImportOptions{
		SourceDir:       srcDir,
		TargetDir:       wrongTarget,
		Network:         "mainnet",
		ExpectedGenesis: checkpoint.MainnetGenesis,
		GenesisBlock:    genesisBlock,
	})
	if err == nil || !strings.Contains(err.Error(), "block-index") {
		t.Fatalf("expected wrong-network rejection, got: %v", err)
	}
	if _, statErr := os.Stat(wrongTarget); !os.IsNotExist(statErr) {
		t.Fatalf("failed import left target dir behind: %v", statErr)
	}
	if _, statErr := os.Stat(wrongTarget + ".importing"); !os.IsNotExist(statErr) {
		t.Fatalf("failed import left staging dir behind: %v", statErr)
	}

	// Valid Nile snapshot import into Pebble.
	targetDir := filepath.Join(t.TempDir(), "nile-imported-pebble")
	report, err := checkpoint.ImportLevelDBToPebble(checkpoint.ImportOptions{
		SourceDir:       srcDir,
		TargetDir:       targetDir,
		Network:         "nile",
		ExpectedGenesis: checkpoint.NileGenesis,
		GenesisBlock:    genesisBlock,
	})
	if err != nil {
		t.Fatalf("ImportLevelDBToPebble: %v", err)
	}
	if report.Network != "nile" || report.Tip.Number != 2 || report.Tip.ID != hex.EncodeToString(tipID) ||
		report.RetainedBlocks != 2 || !report.HasTxIndex || len(report.ManifestSHA256) != 64 {
		t.Fatalf("unexpected import report: %+v", report)
	}

	// Boot Node directly from the imported Pebble directory (no P2P).
	cfg.Storage.Dir = targetDir
	cfg.HTTP.Enable, cfg.GRPC.Enable, cfg.JSONRPC.Enable = false, false, false
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	n1 := New(cfg, Options{Mode: ModeFullNode, AllowNileSync: true, P2PDisabled: true}, log)
	if err := n1.Start(context.Background()); err != nil {
		t.Fatalf("n1.Start from imported snapshot: %v", err)
	}
	if head := n1.Manager().Head(); head == nil || head.Num != 2 || !bytes.Equal(head.ID, tipID) {
		t.Fatalf("imported boot head mismatch: %+v", head)
	}

	// Verify imported account (including merged TRC10 asset), property, witness, and sr/ storage fallback!
	gotAcc, err := n1.Manager().State().Accounts.Get(acctAddr)
	if err != nil || gotAcc.Balance != 9_876_543 || gotAcc.AssetV2["1000016"] != 555_000 || gotAcc.AssetOptimized {
		t.Fatalf("imported account/TRC10 mismatch: %+v err=%v", gotAcc, err)
	}
	if err := n1.Manager().State().RequireAssetCoverage(acctAddr); err != nil {
		t.Fatalf("imported Pebble must satisfy RequireAssetCoverage: %v", err)
	}
	gotGenesis, err := n1.Manager().BlockByNumber(0)
	if err != nil {
		t.Fatalf("BlockByNumber(0) on imported snapshot: %v", err)
	}
	gotGenID, _ := block.ID(gotGenesis)
	if hex.EncodeToString(gotGenID) != checkpoint.NileGenesis {
		t.Fatalf("BlockByNumber(0) ID = %x, want %s", gotGenID, checkpoint.NileGenesis)
	}
	gotEnergyFee, ok, err := n1.Manager().State().Properties.GetInt64([]byte("ENERGY_FEE"))
	if err != nil || !ok || gotEnergyFee != 420 {
		t.Fatalf("imported property ENERGY_FEE=%d ok=%t err=%v", gotEnergyFee, ok, err)
	}
	gotTotalSign, ok, err := n1.Manager().State().Properties.GetInt64([]byte("TOTAL_SIGN_NUM"))
	if err != nil || !ok || gotTotalSign != 5 {
		t.Fatalf("imported 4-byte int TOTAL_SIGN_NUM=%d ok=%t err=%v", gotTotalSign, ok, err)
	}
	gotWord, present, err := n1.Manager().State().Storage.Get(contractAddr, slot)
	if err != nil || !present || gotWord != word {
		t.Fatalf("imported storage-row fallback mismatch: word=%x present=%t err=%v", gotWord, present, err)
	}
	gotBrokerage, err := n1.Manager().State().Delegation.GetBrokerage(witnessAddr)
	if err != nil || gotBrokerage != 15 {
		t.Fatalf("imported -1 brokerage = %d, err=%v, want 15", gotBrokerage, err)
	}
	gotAV, err := n1.Manager().State().Delegation.GetAccountVote(100, acctAddr)
	if err != nil || gotAV == nil || len(gotAV.Addresses) != 1 || !bytes.Equal(gotAV.Addresses[0], witnessAddr) || gotAV.Counts[0] != 12345 {
		t.Fatalf("imported account-vote mismatch: %+v err=%v", gotAV, err)
	}
	gotVi, err := n1.Manager().State().Delegation.GetWitnessVi(100, witnessAddr)
	if err != nil || gotVi.Cmp(wantVi) != 0 {
		t.Fatalf("imported reward-vi = %v, err=%v, want %v", gotVi, err, wantVi)
	}
	snap, err := n1.Manager().NileSyncView().Snapshot()
	if err != nil || snap.Lowest != 2 || snap.Head.Number != 2 || hex.EncodeToString(snap.GenesisID[:]) != checkpoint.NileGenesis {
		t.Fatalf("imported NileSyncView snapshot mismatch: %+v err=%v", snap, err)
	}

	if err := n1.Manager().PushBlock(chain[2]); err == nil {
		t.Fatal("unsigned child accepted on imported Nile state")
	}
	chain[2].BlockHeader.WitnessSignature = signed[3].BlockHeader.WitnessSignature
	// Advance chain by pushing real Nile block #3 on top of imported #2, then stop & restart!
	if err := n1.Manager().PushBlock(chain[2]); err != nil {
		t.Fatalf("PushBlock(#3) on imported snapshot: %v", err)
	}
	before, err := n1.Manager().NileSyncView().Snapshot()
	if err != nil || before.Head.ID != ids[2] || before.Solid.ID != ids[1] {
		t.Fatalf("before Stop want head #3 solid #2: %+v, %v", before, err)
	}
	if err := n1.Stop(); err != nil {
		t.Fatalf("n1.Stop: %v", err)
	}

	n2 := New(cfg, Options{Mode: ModeFullNode, AllowNileSync: true, P2PDisabled: true}, log)
	if err := n2.Start(context.Background()); err != nil {
		t.Fatalf("n2.Start after imported advance: %v", err)
	}
	defer n2.Stop()
	after, err := n2.Manager().NileSyncView().Snapshot()
	if err != nil || after.Head != before.Head || after.Solid != before.Solid || after.Lowest != before.Lowest {
		t.Fatalf("restart changed head/solid/lowest: head #%d solid #%d lowest #%d: %v", after.Head.Number, after.Solid.Number, after.Lowest, err)
	}
	head2 := n2.Manager().Head()
	if head2 == nil || head2.Num != 3 || !bytes.Equal(head2.ID, ids[2][:]) {
		t.Fatalf("restarted imported node head mismatch: %+v", head2)
	}
	b3, err := n2.Manager().BlockByNumber(3)
	if err != nil {
		t.Fatalf("BlockByNumber(3): %v", err)
	}
	b3ID, _ := block.ID(b3)
	if !bytes.Equal(b3ID, ids[2][:]) {
		t.Fatalf("restored block #3 ID=%x want=%x", b3ID, ids[2])
	}
}
