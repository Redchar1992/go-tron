// Package differential is the M2/M2.5 replay oracle: it reconstructs real TRON mainnet
// blocks from committed fixtures (captured via capture_fixtures.py) and asserts that
// go-tron's recomputed block id and txTrieRoot equal the on-chain values, byte-for-byte,
// for every block — that contiguous runs replay through the node Manager with correct
// parent linkage and an advancing head — and that the bandwidth (net) fee model matches
// on-chain transaction receipts.
//
// Block/transaction reconstruction and the root check live in internal/replay, the same
// code path the live `gotron --replay` diagnostic uses. The blocks captured here carry no
// smart-contract executions (TVM is M3); they exercise empty blocks (ZERO txTrieRoot),
// genesis allocations, and Transfer/TransferAsset/Vote/Freeze transactions.
package differential

import (
	"bytes"
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/node"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

func load(t *testing.T, name string) *replay.File {
	t.Helper()
	f, err := replay.Load("testdata/" + name)
	if err != nil {
		t.Fatalf("load %s (run capture_fixtures.py): %v", name, err)
	}
	return f
}

// Check the full visible in-memory state, including any open parent session.
func requireRejectedReplayBlock(t *testing.T, store *db.Database, m *node.Manager, b *core.Block, reason string) error {
	t.Helper()
	head, depth := m.Head(), store.Depth()
	before, err := store.Scan(nil)
	if err != nil {
		t.Fatal(err)
	}
	rejected := m.PushBlock(b)
	if rejected == nil || !strings.Contains(rejected.Error(), reason) {
		t.Fatalf("block %d: want rejection %q, got %v", block.Number(b), reason, rejected)
	}
	after, err := store.Scan(nil)
	got := m.Head()
	if err != nil || !reflect.DeepEqual(before, after) || store.Depth() != depth || got.Num != head.Num || !bytes.Equal(got.ID, head.ID) {
		t.Fatalf("rejected block %d changed state or head %x: %v", block.Number(b), got.ID, err)
	}
	t.Logf("rejected block=%d head=%x rowsUnchanged=true: %v", block.Number(b), got.ID, rejected)
	return rejected
}

// TestContiguousReplay replays a contiguous run from genesis through the node Manager,
// asserting matching roots, parent linkage, and an advancing head at every height.
func TestContiguousReplay(t *testing.T) {
	f := load(t, "chain.json")
	if f.Blocks[0].Number != 0 {
		t.Fatalf("chain.json must start at block 0, starts at %d", f.Blocks[0].Number)
	}

	root, err := f.Blocks[0].Build()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Blocks[0].Check(root); err != nil {
		t.Fatal(err)
	}

	m := node.NewManager(db.NewDatabase(db.NewMemKV()), 0)
	if err := m.Start(root); err != nil {
		t.Fatal(err)
	}

	prevID, _ := block.ID(root)
	for _, bf := range f.Blocks[1:] {
		b, err := bf.Build()
		if err != nil {
			t.Fatal(err)
		}
		if err := bf.Check(b); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(block.ParentHash(b), prevID) {
			t.Fatalf("block %d parentHash %x != prev id %x", bf.Number, block.ParentHash(b), prevID)
		}
		if err := m.PushBlock(b); err != nil {
			t.Fatalf("block %d PushBlock: %v", bf.Number, err)
		}
		if m.Head().Num != bf.Number {
			t.Fatalf("after block %d head num = %d", bf.Number, m.Head().Num)
		}
		if got := hex.EncodeToString(m.Head().ID); got != bf.BlockID {
			t.Fatalf("after block %d head id = %s, want %s", bf.Number, got, bf.BlockID)
		}
		prevID = m.Head().ID
	}
	t.Logf("replayed blocks 0..%d through the Manager with matching roots", f.Blocks[len(f.Blocks)-1].Number)
}

// TestDenseContiguousReplay replays a dense, contiguous pre-TVM span (many Transfer /
// TransferAsset / Freeze / Vote transactions per block) through the node Manager,
// asserting matching block id + txTrieRoot and parent linkage at every height.
// #3000000 is a validated anchor, not re-executed. The suffix uses diagnostic
// provisioning plus a test-only TRC10 prestate (see seedDenseAssetBooks); neither
// supplies historical balances. TestBandwidthReceiptOracle is independent of it.
func TestDenseContiguousReplay(t *testing.T) {
	f := load(t, "dense.json")
	if len(f.Blocks) != 12 || f.Blocks[0].BlockID != densePrestateAnchorID {
		t.Fatal("dense prestate is only for the captured #3000000..#3000011 span")
	}

	root, err := f.Blocks[0].Build()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Blocks[0].Check(root); err != nil {
		t.Fatal(err)
	}

	store := db.NewDatabase(db.NewMemKV())
	m := node.NewManager(store, 0)
	m.EnableReplayProvisioning()
	if err := m.Start(root); err != nil {
		t.Fatal(err)
	}

	prevID, _ := block.ID(root)
	totalTx := checkDenseReplayHead(t, m, f.Blocks[0])
	appliedTx, appliedAsset := 0, 0
	var books denseAssetBooks
	for i, bf := range f.Blocks[1:] {
		b, err := bf.Build()
		if err != nil {
			t.Fatal(err)
		}
		if err := bf.Check(b); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(block.ParentHash(b), prevID) {
			t.Fatalf("block %d parentHash %x != prev id %x", bf.Number, block.ParentHash(b), prevID)
		}
		if bf.Number != f.Blocks[0].Number+int64(i)+1 {
			t.Fatalf("non-contiguous dense height %d after %x", bf.Number, prevID)
		}
		if i == 0 {
			// The diagnostic Manager itself must not conjure a TRC10 owner
			// or balance. Then retry the same original block with explicit input.
			rejected := requireRejectedReplayBlock(t, store, m, b, "block 3000001 tx 0: contract 0 (TransferAssetContract) validate: actuator: asset owner account missing")
			if !errors.Is(rejected, db.ErrNotFound) {
				t.Fatalf("missing TRC10 owner should report key not found: %v", rejected)
			}
			books = seedDenseAssetBooks(t, m.State())
		}
		if err := m.PushBlock(b); err != nil {
			t.Fatalf("block %d PushBlock: %v", bf.Number, err)
		}
		appliedTx += checkDenseReplayHead(t, m, bf)
		appliedAsset += books.checkTransfers(t, m.State(), b)
		prevID, err = hex.DecodeString(bf.BlockID)
		if err != nil {
			t.Fatal(err)
		}
	}
	totalTx += appliedTx
	if totalTx != 78 || appliedTx != 67 || appliedAsset != 44 {
		t.Fatalf("dense coverage: verified=%d applied=%d TRC10=%d; want 78/67/44", totalTx, appliedTx, appliedAsset)
	}
	t.Logf("dense verified=%d (anchor %d), applied=%d (TRC10=%d) head=%x; diagnostic, not historical balances",
		totalTx, totalTx-appliedTx, appliedTx, appliedAsset, prevID)
}

func checkDenseReplayHead(t *testing.T, m *node.Manager, bf replay.BlockFixture) int {
	t.Helper()
	head := m.Head()
	if head.Num != bf.Number || hex.EncodeToString(head.ID) != bf.BlockID || hex.EncodeToString(head.ParentID) != bf.ParentHash {
		t.Fatalf("after block %d: head=%d/%x parent=%x; want %s/%s", bf.Number, head.Num, head.ID, head.ParentID, bf.BlockID, bf.ParentHash)
	}
	txs := head.Block.GetTransactions()
	if len(txs) != len(bf.Transactions) {
		t.Fatalf("block %d retained %d transactions, want %d", bf.Number, len(txs), len(bf.Transactions))
	}
	if err := bf.Check(head.Block); err != nil {
		t.Fatal(err)
	}
	root, err := block.CalcTxTrieRoot(txs)
	if err != nil || hex.EncodeToString(root) != bf.TxTrieRoot {
		t.Fatalf("block %d retained body root=%x, want %s: %v", bf.Number, root, bf.TxTrieRoot, err)
	}
	t.Logf("dense height=%d head=%x parent=%x root=%x txs=%d", bf.Number, head.ID, head.ParentID, root, len(txs))
	return len(txs)
}

// TestBandwidthReceiptOracle checks go-tron's bandwidth model against on-chain receipts.
// For every transaction in the dense span it computes our charged size and asserts the
// state-independent invariant: a bandwidth-COVERED tx has net_usage == Size; a
// bandwidth-BURNED tx has net_fee == Size*Rate. Transactions whose fee includes a
// non-bandwidth component (account creation, freeze, multi-sig) are counted as not yet
// modeled rather than silently passed.
func TestBandwidthReceiptOracle(t *testing.T) {
	f := load(t, "dense.json")

	receipts, err := replay.LoadReceipts("testdata/receipts.json")
	if err != nil {
		t.Fatalf("load receipts.json (run capture_fixtures.py): %v", err)
	}

	var covered, burned, unmodeled int
	for _, b := range f.Blocks {
		for _, tf := range b.Transactions {
			r, ok := receipts[tf.TxID]
			if !ok {
				t.Fatalf("no receipt for tx %s", tf.TxID)
			}
			tx, err := tf.BuildTx()
			if err != nil {
				t.Fatal(err)
			}
			size, err := bandwidth.Size(tx)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case r.NetUsage > 0 && r.NetFee == 0 && r.Fee == 0:
				// Bandwidth covered by free/staked points.
				if int64(size) != r.NetUsage {
					t.Fatalf("tx %s covered: Size=%d != net_usage=%d", tf.TxID, size, r.NetUsage)
				}
				covered++
			case r.NetFee == bandwidth.BurnFee(size) && r.Fee == r.NetFee:
				// Bandwidth burned as TRX; no extra (account-creation/etc.) fee.
				burned++
			default:
				// Fee carries a non-bandwidth component we do not model yet.
				unmodeled++
			}
		}
	}
	total := covered + burned + unmodeled
	t.Logf("bandwidth oracle over %d txs: covered=%d burned=%d unmodeled=%d",
		total, covered, burned, unmodeled)
	if covered+burned == 0 {
		t.Fatal("expected at least one tx with a verifiable pure-bandwidth charge")
	}
}

// TestSpotBlockRoots verifies root equivalence for individual transaction-bearing blocks
// (multi-tx Merkle over real Transfer/VoteWitness bytes). These are not contiguous with
// genesis, so they are checked for roots only, not replayed through state.
func TestSpotBlockRoots(t *testing.T) {
	f := load(t, "spot.json")
	for _, bf := range f.Blocks {
		if len(bf.Transactions) == 0 {
			t.Fatalf("spot block %d has no transactions", bf.Number)
		}
		b, err := bf.Build()
		if err != nil {
			t.Fatal(err)
		}
		if err := bf.Check(b); err != nil {
			t.Fatal(err)
		}
		t.Logf("block %d: %d txs, txTrieRoot + id match chain", bf.Number, len(bf.Transactions))
	}
}
