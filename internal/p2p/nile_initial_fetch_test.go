package p2p_test

import (
	"bytes"
	"encoding/hex"
	"maps"
	"slices"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// P03 checks the offered anchor, not the body of any later block. Preserve
// this distinction: an otherwise well-formed claim for #3 may name another ID.
func TestNileFetchInventoryClaimIsNotBlockEvidence(t *testing.T) {
	f := newNileInitialFixture(t)
	f.begin(t)
	claimed := f.ids[3]
	claimed[31] ^= 1
	if err := f.sync.ReceiveInventory(f.source, nileInventoryBytes([]nileWirePoint{{2, f.ids[2][:]}, {3, claimed[:]}}, 0)); err != nil {
		t.Fatal(err)
	}
	plan, err := f.sync.TakePlan(f.source)
	if err != nil || plan == nil || len(plan.IDs) != 1 ||
		plan.IDs[0] != (p2p.PeerBlock{Number: 3, ID: hex.EncodeToString(claimed[:])}) {
		t.Fatalf("inventory should preserve the unverified claim: %+v, %v", plan, err)
	}
	t.Logf("P03 claim at #3=%x; saved block ID #%d=%x; inventory does not attest block", claimed, 3, f.ids[3])
}

func nileFetchFixtureBlocks(t *testing.T) [4]*core.Block {
	t.Helper()
	f, err := replay.Load("testdata/nile-first-three.json")
	if err != nil || len(f.Blocks) != 3 {
		t.Fatalf("saved Nile blocks: %v", err)
	}
	var blocks [4]*core.Block
	for i, row := range f.Blocks {
		b, err := row.Build()
		if err != nil {
			t.Fatal(err)
		}
		if err := row.Check(b); err != nil {
			t.Fatal(err)
		}
		blocks[i+1] = b
	}
	return blocks
}

func nileFetchWireBlock(t *testing.T, b *core.Block) []byte {
	t.Helper()
	p, err := proto.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return append([]byte{0x02}, p...)
}

func nileFetchComputedID(t *testing.T, b *core.Block) [32]byte {
	t.Helper()
	id, err := block.ID(b)
	if err != nil || len(id) != 32 {
		t.Fatalf("fixture ID: %x, %v", id, err)
	}
	return [32]byte(id)
}

// Decode the request's wire fields independently of core.Inventory. The
// BLOCK enum must be explicit and no local binding metadata may appear.
func decodeNileFetchRequest(t *testing.T, msg []byte) [][32]byte {
	t.Helper()
	if len(msg) < 2 || msg[0] != 0x07 {
		t.Fatalf("expected FETCH_INV_DATA, got %x", msg)
	}
	var ids [][32]byte
	blockType := false
	for b := msg[1:]; len(b) > 0; {
		field, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			t.Fatal("bad request tag")
		}
		b = b[n:]
		switch {
		case field == 1 && typ == protowire.VarintType:
			enum, used := protowire.ConsumeVarint(b)
			if blockType || used < 0 || enum != 1 {
				t.Fatal("request must have type BLOCK once")
			}
			blockType = true
			b = b[used:]
		case field == 2 && typ == protowire.BytesType:
			id, used := protowire.ConsumeBytes(b)
			if used < 0 || len(id) != 32 {
				t.Fatal("request has malformed ID")
			}
			ids = append(ids, [32]byte(id))
			b = b[used:]
		default:
			t.Fatalf("unexpected request field %d/%d", field, typ)
		}
	}
	if !blockType || len(ids) == 0 {
		t.Fatal("missing BLOCK type or request IDs")
	}
	return ids
}

func acceptNileFetchInventory(t *testing.T, f *nileInitialFixture, inventory []byte) {
	t.Helper()
	f.begin(t)
	if err := f.sync.ReceiveInventory(f.source, inventory); err != nil {
		t.Fatalf("P03 inventory: %v", err)
	}
}

func beginNileFetch(t *testing.T, f *nileInitialFixture, limits p2p.NileFetchLimits) *p2p.NileFetchRequest {
	t.Helper()
	req, err := f.sync.BeginFetch(f.source, limits)
	if err != nil || req == nil || req.Source != f.source || req.ViewRevision != f.view.local.Revision ||
		!req.Deadline.Equal(f.now.Add(f.policy.Timeout)) {
		t.Fatalf("P04 request: %+v, %v", req, err)
	}
	return req
}

func wantNileFetchProgress(t *testing.T, f *nileInitialFixture, requested, received, size int) {
	t.Helper()
	got, err := f.sync.FetchProgress(f.source)
	want := p2p.NileFetchProgress{Requested: requested, Received: received, BufferedBytes: size}
	if err != nil || got != want {
		t.Fatalf("buffer progress %+v, want %+v, err=%v", got, want, err)
	}
	t.Logf("source=%+v buffer=%+v", f.source, got)
}

func wantNileFetchReleased(t *testing.T, f *nileInitialFixture) {
	t.Helper()
	p, err := f.sync.FetchProgress(f.source)
	wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	if p != (p2p.NileFetchProgress{}) {
		t.Fatalf("old buffer still visible: %+v", p)
	}
	if b, err := f.sync.TakeFetchedBlocks(f.source); b != nil || err == nil {
		t.Fatalf("retired batch released blocks: %+v, %v", b, err)
	}
	t.Log("buffer retired: no active fetch or buffered bytes")
}

func TestNileFetchExactIDsAndOrderedHandoff(t *testing.T) {
	for _, tc := range []struct {
		name   string
		anchor int64
		arrive []int64
	}{
		{"from_head", 2, []int64{3}},
		{"from_solid_later_block_first", 1, []int64{3, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNileInitialFixture(t)
			blocks := nileFetchFixtureBlocks(t)
			before, history := f.view.local, maps.Clone(f.view.history)
			acceptNileFetchInventory(t, f, f.reply(tc.anchor, 3))
			req := beginNileFetch(t, f, p2p.NileFetchLimits{})
			requested := f.ids[tc.anchor+1:]
			if ids := decodeNileFetchRequest(t, req.Message); !slices.Equal(ids, requested) ||
				req.Requested != len(requested) || req.DeferredIDs != 0 || req.InventoryRemaining != 0 {
				t.Fatalf("wrong request: %+v IDs=%x want=%x", req, ids, requested)
			}
			wantNileFetchProgress(t, f, req.Requested, 0, 0)
			buffer := make([]byte, 1024) // same receive storage for both responses
			byteCount := 0
			wantReads := []string{"snapshot", "revision:41", "canonical:1@41", "canonical:2@41",
				"revision:41", "revision:41", "revision:41"} // summary, inventory, fetch
			for i, n := range tc.arrive {
				frame := nileFetchWireBlock(t, blocks[n])
				p := buffer[:copy(buffer, frame)]
				if err := f.sync.ReceiveBlock(f.source, p); err != nil {
					t.Fatal(err)
				}
				clear(buffer)
				byteCount += len(frame)
				wantReads = append(wantReads, "revision:41")
				wantNileFetchProgress(t, f, req.Requested, i+1, byteCount)
				if i+1 < len(tc.arrive) {
					if batch, err := f.sync.TakeFetchedBlocks(f.source); batch != nil {
						t.Fatalf("partial batch escaped: %+v", batch)
					} else {
						wantNileSyncError(t, err, p2p.NileFetchIncomplete, p2p.NileWaitForBlocks)
					}
					wantNileSyncError(t, f.sync.ReceiveBlock(f.source, frame), p2p.NileFetchDuplicate, p2p.NileIgnoreSyncMessage)
					wantReads = append(wantReads, "revision:41")
					wantNileFetchProgress(t, f, req.Requested, i+1, byteCount)
				}
			}
			batch, err := f.sync.TakeFetchedBlocks(f.source)
			wantReads = append(wantReads, "revision:41")
			if err != nil || batch == nil || batch.Source != req.Source || batch.ViewRevision != req.ViewRevision ||
				batch.Anchor.Number != tc.anchor || batch.Anchor.ID != f.ids[tc.anchor] ||
				len(batch.Blocks) != len(requested) || batch.DeferredIDs != 0 || batch.InventoryRemaining != 0 {
				t.Fatalf("handoff: %+v, err=%v", batch, err)
			}
			for i, row := range batch.Blocks {
				n := tc.anchor + int64(i) + 1
				if row.Number != n || row.ID != requested[i] || !bytes.Equal(row.Payload, nileFetchWireBlock(t, blocks[n])[1:]) {
					t.Fatalf("handoff corrupted or reordered at %d: %+v", i, row)
				}
			}
			wantNileFetchReleased(t, f)
			if before != f.view.local || !maps.Equal(history, f.view.history) || !slices.Equal(f.view.reads, wantReads) {
				t.Fatalf("local state or reads changed unexpectedly: reads=%v want=%v", f.view.reads, wantReads)
			}
			t.Logf("request=%x source=%+v anchor=%d/%x received=%v delivered=%x reads=%v before=%s after=%s index_unchanged=true",
				req.Message, req.Source, batch.Anchor.Number, batch.Anchor.ID, tc.arrive, requested,
				f.view.reads, nileViewSummary(before), nileViewSummary(f.view.local))
		})
	}
}

func TestNileFetchRejectsWrongBlockAndDropsBatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   func(t *testing.T, f *nileInitialFixture, blocks [4]*core.Block) (claim [32]byte, wire []byte)
		reason p2p.NileSyncReason
	}{
		{"next_claim_differs_by_one_byte", func(t *testing.T, f *nileInitialFixture, bs [4]*core.Block) ([32]byte, []byte) {
			claim := f.ids[3]
			claim[31] ^= 1
			return claim, nileFetchWireBlock(t, bs[3])
		}, p2p.NileFetchUnrequested},
		{"self_consistent_ID_but_wrong_parent", func(t *testing.T, f *nileInitialFixture, bs [4]*core.Block) ([32]byte, []byte) {
			bs[3].BlockHeader.RawData.ParentHash[31] ^= 1 // still at parent's height
			return nileFetchComputedID(t, bs[3]), nileFetchWireBlock(t, bs[3])
		}, p2p.NileFetchWrongParent},
		{"same_header_other_transaction_body", func(t *testing.T, f *nileInitialFixture, bs [4]*core.Block) ([32]byte, []byte) {
			bs[3].Transactions = []*core.Transaction{{RawData: &core.TransactionRaw{Timestamp: 1}}}
			if nileFetchComputedID(t, bs[3]) != f.ids[3] {
				t.Fatal("body-only fixture changed header ID")
			}
			return f.ids[3], nileFetchWireBlock(t, bs[3])
		}, p2p.NileFetchWrongRoot},
		{"unrequested_height", func(t *testing.T, f *nileInitialFixture, bs [4]*core.Block) ([32]byte, []byte) {
			return f.ids[3], nileFetchWireBlock(t, bs[1])
		}, p2p.NileFetchUnrequested},
		{"wrong_type", func(t *testing.T, f *nileInitialFixture, bs [4]*core.Block) ([32]byte, []byte) {
			b := nileFetchWireBlock(t, bs[3])
			b[0] = 0x07
			return f.ids[3], b
		}, p2p.NileFetchInvalidBlock},
		{"truncated", func(t *testing.T, f *nileInitialFixture, bs [4]*core.Block) ([32]byte, []byte) {
			b := nileFetchWireBlock(t, bs[3])
			return f.ids[3], b[:len(b)-1]
		}, p2p.NileFetchInvalidBlock},
		{"missing_raw_header", func(t *testing.T, f *nileInitialFixture, bs [4]*core.Block) ([32]byte, []byte) {
			bs[3].BlockHeader.RawData = nil
			return f.ids[3], nileFetchWireBlock(t, bs[3])
		}, p2p.NileFetchInvalidBlock},
		{"short_parent", func(t *testing.T, f *nileInitialFixture, bs [4]*core.Block) ([32]byte, []byte) {
			bs[3].BlockHeader.RawData.ParentHash = f.ids[2][:31]
			return nileFetchComputedID(t, bs[3]), nileFetchWireBlock(t, bs[3])
		}, p2p.NileFetchInvalidBlock},
		{"missing_transaction_root", func(t *testing.T, f *nileInitialFixture, bs [4]*core.Block) ([32]byte, []byte) {
			bs[3].BlockHeader.RawData.TxTrieRoot = nil
			return nileFetchComputedID(t, bs[3]), nileFetchWireBlock(t, bs[3])
		}, p2p.NileFetchInvalidBlock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNileInitialFixture(t)
			before, history := f.view.local, maps.Clone(f.view.history)
			blocks := nileFetchFixtureBlocks(t)
			claim, wire := tc.body(t, f, blocks)
			inv := nileInventoryBytes([]nileWirePoint{{1, f.ids[1][:]}, {2, f.ids[2][:]}, {3, claim[:]}}, 0)
			acceptNileFetchInventory(t, f, inv)
			req := beginNileFetch(t, f, p2p.NileFetchLimits{})
			if got := decodeNileFetchRequest(t, req.Message); !slices.Equal(got, [][32]byte{f.ids[2], claim}) {
				t.Fatalf("wrong requested ID(s): %x", got)
			}
			headWire := nileFetchWireBlock(t, blocks[2])
			if err := f.sync.ReceiveBlock(f.source, headWire); err != nil {
				t.Fatal(err)
			}
			wantNileFetchProgress(t, f, 2, 1, len(headWire))
			wantNileSyncError(t, f.sync.ReceiveBlock(f.source, wire), tc.reason, p2p.NileSelectAnotherPeer)
			wantNileFetchReleased(t, f)
			if before != f.view.local || !maps.Equal(history, f.view.history) {
				t.Fatal("failure changed local chain")
			}
			t.Logf("source=%+v claim=%x before=%s after=%s reads=%v index_unchanged=true",
				req.Source, claim, nileViewSummary(before), nileViewSummary(f.view.local), f.view.reads)
		})
	}
}

func TestNileFetchMatchingNonemptyBody(t *testing.T) {
	f := newNileInitialFixture(t)
	b := nileFetchFixtureBlocks(t)[3]
	// Synthetic body for structural verification only. No execution or signature.
	b.Transactions = []*core.Transaction{{RawData: &core.TransactionRaw{Timestamp: 1}}}
	root, err := block.CalcTxTrieRoot(b.Transactions)
	if err != nil {
		t.Fatal(err)
	}
	b.BlockHeader.RawData.TxTrieRoot = root
	id := nileFetchComputedID(t, b)
	acceptNileFetchInventory(t, f, nileInventoryBytes([]nileWirePoint{{2, f.ids[2][:]}, {3, id[:]}}, 0))
	wire := nileFetchWireBlock(t, b)
	req := beginNileFetch(t, f, p2p.NileFetchLimits{MaxBlockBytes: len(wire), MaxBatchBytes: len(wire)})
	if ids := decodeNileFetchRequest(t, req.Message); !slices.Equal(ids, [][32]byte{id}) {
		t.Fatalf("nonempty body request %x", ids)
	}
	if err := f.sync.ReceiveBlock(f.source, wire); err != nil {
		t.Fatal(err)
	}
	wantNileFetchProgress(t, f, 1, 1, len(wire))
	got, err := f.sync.TakeFetchedBlocks(f.source)
	if err != nil || got == nil || len(got.Blocks) != 1 || got.Blocks[0].ID != id || !bytes.Equal(got.Blocks[0].Payload, wire[1:]) {
		t.Fatalf("matching body failed handoff: %+v, %v", got, err)
	}
	t.Logf("synthetic body root=%x exact byte limits=%d ID=%x", root, len(wire), id)
}
