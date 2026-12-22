package p2p_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func TestNileMultiFetchSingleBatchStaysOneShot(t *testing.T) {
	f := newNileInitialFixture(t)
	blocks := nileFetchFixtureBlocks(t)
	acceptNileFetchInventory(t, f, f.reply(1, 3))
	r := beginNileFetch(t, f, p2p.NileFetchLimits{MaxBlocks: 1})
	if ids := decodeNileFetchRequest(t, r.Message); r.DeferredIDs != 1 || !slices.Equal(ids, f.ids[2:3]) {
		t.Fatalf("single batch request=%+v IDs=%x", r, ids)
	}
	if err := f.sync.ReceiveBlock(f.source, nileFetchWireBlock(t, blocks[2])); err != nil {
		t.Fatal(err)
	}
	out, err := f.sync.TakeFetchedBlocks(f.source)
	if err != nil || out == nil || len(out.Blocks) != 1 || out.Blocks[0].ID != f.ids[2] || out.DeferredIDs != 1 {
		t.Fatalf("single batch handoff=%+v err=%v", out, err)
	}
	next, err := f.sync.BeginFetch(f.source, p2p.NileFetchLimits{MaxBlocks: 1})
	wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	if next != nil {
		t.Fatalf("single-batch API re-armed a retired plan: %+v", next)
	}
	wantNileFetchReleased(t, f)
	t.Logf("P04 single-batch: anchor=%d/%x handed=%d/%x deferred=%d, no second request",
		out.Anchor.Number, out.Anchor.ID, out.Blocks[0].Number, out.Blocks[0].ID, out.DeferredIDs)
}

func beginNileMultiFetch(t *testing.T, f *nileInitialFixture, limits p2p.NileFetchLimits) *p2p.NileFetchRequest {
	t.Helper()
	req, err := f.sync.BeginBatchedFetch(f.source, limits)
	if err != nil || req == nil || req.Source != f.source || req.ViewRevision != f.view.local.Revision || req.BatchNumber != 1 {
		t.Fatalf("begin batched fetch: %+v, %v", req, err)
	}
	return req
}

func wantNileFetchAwaitingConsumer(t *testing.T, f *nileInitialFixture) {
	t.Helper()
	p, err := f.sync.FetchProgress(f.source)
	if err != nil || p != (p2p.NileFetchProgress{AwaitingConsumer: true}) {
		t.Fatalf("handoff should retain no payload buffer: %+v, %v", p, err)
	}
	t.Logf("source=%+v await-consumer=%+v", f.source, p)
}

func TestNileMultiFetchConfirmsExactHandoffAndKeepsPrivateTail(t *testing.T) {
	f := newNileInitialFixture(t)
	blocks := nileFetchFixtureBlocks(t)
	before, index := f.view.local, maps.Clone(f.view.history)
	acceptNileFetchInventory(t, f, f.reply(1, 3))
	first := beginNileMultiFetch(t, f, p2p.NileFetchLimits{MaxBlocks: 1})
	if got := decodeNileFetchRequest(t, first.Message); !slices.Equal(got, f.ids[2:3]) || first.DeferredIDs != 1 {
		t.Fatalf("first request=%x deferred=%d", got, first.DeferredIDs)
	}
	zero := p2p.NileFetchReceipt{}
	r, err := f.sync.ContinueFetch(f.source, zero)
	wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	if r != nil {
		t.Fatal("second request before first delivery")
	}
	wire2, wire3 := nileFetchWireBlock(t, blocks[2]), nileFetchWireBlock(t, blocks[3])
	if err := f.sync.ReceiveBlock(f.source, wire2); err != nil {
		t.Fatal(err)
	}
	wantNileFetchProgress(t, f, 1, 1, len(wire2))
	out, err := f.sync.TakeFetchedBlocks(f.source)
	if err != nil || out == nil || out.BatchNumber != 1 || out.DeferredIDs != 1 || out.Receipt == zero ||
		out.Anchor.ID != f.ids[1] || len(out.Blocks) != 1 || out.Blocks[0].ID != f.ids[2] {
		t.Fatalf("first handoff: %+v, %v", out, err)
	}
	wantNileFetchAwaitingConsumer(t, f)
	if again, err := f.sync.TakeFetchedBlocks(f.source); again != nil {
		t.Fatalf("handed the same batch twice: %+v", again)
	} else {
		wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	}
	r, err = f.sync.ContinueFetch(f.source, zero)
	wantNileSyncError(t, err, p2p.NileFetchBadReceipt, p2p.NileIgnoreSyncMessage)
	if r != nil {
		t.Fatal("accepted a missing acknowledgement")
	}
	r, err = f.sync.BeginFetch(f.source, p2p.NileFetchLimits{})
	wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	if r != nil {
		t.Fatal("one-shot API bypassed consumer acknowledgement")
	}
	wantNileSyncError(t, f.sync.ReceiveBlock(f.source, wire3), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	wantNileFetchAwaitingConsumer(t, f)

	// The result and its payload now belong to the consumer, not the
	// tracker. Only the opaque receipt is used for the next request.
	ticket := out.Receipt
	out.BatchNumber = 99
	out.Source.Connection++
	out.ViewRevision++
	out.Anchor.ID[31] ^= 1
	out.Blocks[0].Number = 199
	out.Blocks[0].ID[31] ^= 1
	clear(out.Blocks[0].Payload)
	out.DeferredIDs, out.InventoryRemaining = 0, 100
	f.now = f.now.Add(f.policy.Timeout / 2)
	second, err := f.sync.ContinueFetch(f.source, ticket)
	if err != nil || second == nil || second.Source != first.Source || second.ViewRevision != first.ViewRevision ||
		!second.Deadline.Equal(first.Deadline) || second.BatchNumber != 2 ||
		second.DeferredIDs != 0 || second.InventoryRemaining != 0 ||
		!slices.Equal(decodeNileFetchRequest(t, second.Message), f.ids[3:]) {
		t.Fatalf("second request depends on mutable output or lost original binding: %+v, %v", second, err)
	}
	t.Logf("request 1=%x request 2=%x same-source=%+v original-deadline=%s",
		first.Message, second.Message, second.Source, second.Deadline)

	wantNileSyncError(t, f.sync.ReceiveBlock(f.source, wire2), p2p.NileFetchLateBlock, p2p.NileIgnoreSyncMessage)
	wantNileFetchProgress(t, f, 1, 0, 0)
	if err := f.sync.ReceiveBlock(f.source, wire3); err != nil {
		t.Fatal(err)
	}
	last, err := f.sync.TakeFetchedBlocks(f.source)
	if err != nil || last == nil || last.BatchNumber != 2 || last.Receipt == ticket || last.Receipt == zero ||
		last.Anchor != (p2p.NileChainPoint{Number: 2, ID: f.ids[2]}) ||
		len(last.Blocks) != 1 || last.Blocks[0].ID != f.ids[3] || last.DeferredIDs != 0 {
		t.Fatalf("second handoff did not link to original #2: %+v, %v", last, err)
	}
	wantNileFetchAwaitingConsumer(t, f)
	r, err = f.sync.ContinueFetch(f.source, ticket)
	wantNileSyncError(t, err, p2p.NileFetchBadReceipt, p2p.NileIgnoreSyncMessage)
	if r != nil {
		t.Fatal("duplicate acknowledgement advanced a later batch")
	}
	wantNileSyncError(t, f.sync.RejectFetchedBatch(f.source, ticket), p2p.NileFetchBadReceipt, p2p.NileIgnoreSyncMessage)
	r, err = f.sync.ContinueFetch(f.source, last.Receipt)
	wantNileSyncError(t, err, p2p.NileFetchInventoryExhausted, p2p.NileNeedCheckedInventory)
	if r != nil || before != f.view.local || !maps.Equal(index, f.view.history) {
		t.Fatalf("invented another request or mutated the local chain: request=%+v reads=%v", r, f.view.reads)
	}
	wantNileFetchReleased(t, f)
	t.Logf("requests=2 handoffs=2 chain=1/%x -> 2/%x -> 3/%x reads=%v before=%s after=%s index_unchanged=true",
		f.ids[1], f.ids[2], f.ids[3], f.view.reads, nileViewSummary(before), nileViewSummary(f.view.local))
}

func TestNileMultiFetchChecksFullParentAndLateIdentity(t *testing.T) {
	for _, mode := range []string{"next_parent_conflict", "same_height_old_ID_conflict"} {
		t.Run(mode, func(t *testing.T) {
			f := newNileInitialFixture(t)
			bs := nileFetchFixtureBlocks(t)
			before, index := f.view.local, maps.Clone(f.view.history)
			nextID := f.ids[3]
			if mode == "next_parent_conflict" {
				// A self-consistent claimed #3 ID with a different #2 parent.
				bs[3].BlockHeader.RawData.ParentHash[31] ^= 1
				nextID = nileFetchComputedID(t, bs[3])
			}
			wire := nileInventoryBytes([]nileWirePoint{{1, f.ids[1][:]}, {2, f.ids[2][:]}, {3, nextID[:]}}, 0)
			acceptNileFetchInventory(t, f, wire)
			beginNileMultiFetch(t, f, p2p.NileFetchLimits{MaxBlocks: 1})
			if err := f.sync.ReceiveBlock(f.source, nileFetchWireBlock(t, bs[2])); err != nil {
				t.Fatal(err)
			}
			first, err := f.sync.TakeFetchedBlocks(f.source)
			if err != nil || first == nil {
				t.Fatalf("first handoff: %+v, %v", first, err)
			}
			r, err := f.sync.ContinueFetch(f.source, first.Receipt)
			if err != nil || r == nil || !slices.Equal(decodeNileFetchRequest(t, r.Message), [][32]byte{nextID}) {
				t.Fatalf("next request: %+v, %v", r, err)
			}
			if mode == "next_parent_conflict" {
				wantNileSyncError(t, f.sync.ReceiveBlock(f.source, nileFetchWireBlock(t, bs[3])),
					p2p.NileFetchWrongParent, p2p.NileSelectAnotherPeer)
			} else {
				bs[2].BlockHeader.RawData.Timestamp++
				// An older number alone does not make a reply a known duplicate.
				wantNileSyncError(t, f.sync.ReceiveBlock(f.source, nileFetchWireBlock(t, bs[2])),
					p2p.NileFetchUnrequested, p2p.NileSelectAnotherPeer)
			}
			wantNileFetchReleased(t, f)
			if before != f.view.local || !maps.Equal(index, f.view.history) {
				t.Fatal("bad reply changed the chain")
			}
			t.Logf("requests=2 handoffs=1 last-good-ID=%x requested-next=%x before=%s after=%s reads=%v",
				f.ids[2], nextID, nileViewSummary(before), nileViewSummary(f.view.local), f.view.reads)
		})
	}
}
