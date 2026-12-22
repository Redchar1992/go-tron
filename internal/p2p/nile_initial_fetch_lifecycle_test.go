package p2p_test

import (
	"maps"
	"slices"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func TestNileFetchRetiresPartialBatchAndRecovers(t *testing.T) {
	for _, how := range []string{"disconnect", "deadline_with_missing_block", "revision_changes"} {
		t.Run(how, func(t *testing.T) {
			f := newNileInitialFixture(t)
			bs := nileFetchFixtureBlocks(t)
			previous, history := f.view.local, maps.Clone(f.view.history)
			wire2, wire3 := nileFetchWireBlock(t, bs[2]), nileFetchWireBlock(t, bs[3])
			acceptNileFetchInventory(t, f, f.reply(1, 3))
			req := beginNileFetch(t, f, p2p.NileFetchLimits{})
			if err := f.sync.ReceiveBlock(f.source, wire3); err != nil {
				t.Fatal(err)
			}
			wantNileFetchProgress(t, f, 2, 1, len(wire3))
			switch how {
			case "disconnect":
				f.sync.Abandon(f.source)
			case "deadline_with_missing_block":
				f.now = req.Deadline
				p, err := f.sync.FetchProgress(f.source) // timer poll, no inbound message
				wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
				if p != (p2p.NileFetchProgress{}) {
					t.Fatalf("expired buffer retained: %+v", p)
				}
			case "revision_changes":
				f.view.current++
				wantNileViewError(t, f.sync.ReceiveBlock(f.source, wire2), p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
			}
			wantNileFetchReleased(t, f)
			if previous != f.view.local || !maps.Equal(history, f.view.history) {
				t.Fatal("discard changed chain data")
			}
			old := f.source
			r, err := f.sync.Begin(old, f.hello, f.view, f.policy)
			wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
			if r != nil {
				t.Fatal("rearmed old connection")
			}

			f.source.Connection++
			f.view.local.Revision = f.view.current // reacquired by the fixture, not the fetcher
			acceptNileFetchInventory(t, f, f.reply(1, 3))
			beginNileFetch(t, f, p2p.NileFetchLimits{})
			wantNileSyncError(t, f.sync.ReceiveBlock(old, wire3), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			f.sync.Abandon(old) // must not retire the new source
			wantNileFetchProgress(t, f, 2, 0, 0)
			if err := f.sync.ReceiveBlock(f.source, wire2); err != nil {
				t.Fatal(err)
			}
			wantNileFetchProgress(t, f, 2, 1, len(wire2))
			if p, err := f.sync.TakeFetchedBlocks(f.source); p != nil {
				t.Fatal("old #3 completed the new request")
			} else {
				wantNileSyncError(t, err, p2p.NileFetchIncomplete, p2p.NileWaitForBlocks)
			}
			if err := f.sync.ReceiveBlock(f.source, wire3); err != nil {
				t.Fatal(err)
			}
			p, err := f.sync.TakeFetchedBlocks(f.source)
			if err != nil || p == nil || p.Source != f.source || p.ViewRevision != f.view.current ||
				len(p.Blocks) != 2 || p.Blocks[0].ID != f.ids[2] || p.Blocks[1].ID != f.ids[3] {
				t.Fatalf("replacement has incorrect handoff: %+v, %v", p, err)
			}
			t.Logf("old=%+v new=%+v reads=%v before=%s after=%s",
				old, f.source, f.view.reads, nileViewSummary(previous), nileViewSummary(f.view.local))
		})
	}
}

func TestNileFetchHandoffRequiresBinding(t *testing.T) {
	t.Run("diagnostic_plan_cannot_be_reused", func(t *testing.T) {
		f := newNileInitialFixture(t)
		acceptNileFetchInventory(t, f, f.reply(2, 3))
		plan, err := f.sync.TakePlan(f.source)
		if err != nil || plan == nil {
			t.Fatalf("P03 diagnostic: %+v %v", plan, err)
		}
		plan.Source.Connection++
		plan.IDs[0].ID = "edited"
		r, err := f.sync.BeginFetch(f.source, p2p.NileFetchLimits{})
		wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
		if r != nil {
			t.Fatal("reused the already-consumed handoff")
		}
	})

	t.Run("view_changed_before_begin_fetch", func(t *testing.T) {
		f := newNileInitialFixture(t)
		acceptNileFetchInventory(t, f, f.reply(2, 3))
		f.view.current++
		r, err := f.sync.BeginFetch(f.source, p2p.NileFetchLimits{})
		wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
		if r != nil {
			t.Fatal("prepared a fetch for a stale P03 view")
		}
		wantNileFetchReleased(t, f)
	})

	for _, how := range []string{"deadline_during_handoff", "view_changes_during_handoff"} {
		t.Run(how, func(t *testing.T) {
			f := newNileInitialFixture(t)
			acceptNileFetchInventory(t, f, f.reply(2, 3))
			req := beginNileFetch(t, f, p2p.NileFetchLimits{})
			if err := f.sync.ReceiveBlock(f.source, nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])); err != nil {
				t.Fatal(err)
			}
			f.view.beforeCheck = func() {
				if how == "deadline_during_handoff" {
					f.now = req.Deadline
				} else {
					f.view.current++
				}
			}
			got, err := f.sync.TakeFetchedBlocks(f.source)
			if how == "deadline_during_handoff" {
				wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
			} else {
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
			}
			if got != nil {
				t.Fatal("released a batch with an expired binding")
			}
			wantNileFetchReleased(t, f)
		})
	}
}

func TestNileFetchSourceChangesDuringBlockCheck(t *testing.T) {
	f := newNileInitialFixture(t)
	old := f.source
	next := p2p.NileSyncSource{Peer: "fixture-B", Connection: old.Connection + 1}
	freshView := &nileInitialTestView{nileAdmissionView: nileFixtureView(f.ids, 0, 1, 2)}
	acceptNileFetchInventory(t, f, f.reply(2, 3))
	beginNileFetch(t, f, p2p.NileFetchLimits{})
	wire := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
	f.view.beforeCheck = func() {
		// No view calls while holding the exchange lock; this models a
		// source-selection event during validation of the old reply.
		if _, err := f.sync.Begin(next, f.hello, freshView, f.policy); err != nil {
			t.Fatal(err)
		}
	}
	wantNileSyncError(t, f.sync.ReceiveBlock(old, wire), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	f.view, f.source = freshView, next
	if err := f.sync.ReceiveInventory(next, f.reply(2, 3)); err != nil {
		t.Fatal(err)
	}
	beginNileFetch(t, f, p2p.NileFetchLimits{})
	wantNileFetchProgress(t, f, 1, 0, 0)
	if err := f.sync.ReceiveBlock(next, wire); err != nil {
		t.Fatal(err)
	}
	p, err := f.sync.TakeFetchedBlocks(next)
	if err != nil || p == nil || p.Source != next || len(p.Blocks) != 1 || p.Blocks[0].ID != f.ids[3] {
		t.Fatalf("replacement disturbed by old response: %+v %v", p, err)
	}
}

func TestNileFetchByteLimitsAndDuplicateBytes(t *testing.T) {
	t.Run("one_byte_over_block_limit", func(t *testing.T) {
		f := newNileInitialFixture(t)
		wire := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
		acceptNileFetchInventory(t, f, f.reply(2, 3))
		beginNileFetch(t, f, p2p.NileFetchLimits{MaxBlockBytes: len(wire) - 1})
		wantNileSyncError(t, f.sync.ReceiveBlock(f.source, wire), p2p.NileFetchSizeLimit, p2p.NileSelectAnotherPeer)
		wantNileFetchReleased(t, f)
	})
	t.Run("same_ID_with_other_bytes", func(t *testing.T) {
		f := newNileInitialFixture(t)
		wire := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[2])
		acceptNileFetchInventory(t, f, f.reply(1, 3))
		beginNileFetch(t, f, p2p.NileFetchLimits{})
		if err := f.sync.ReceiveBlock(f.source, wire); err != nil {
			t.Fatal(err)
		}
		wantNileFetchProgress(t, f, 2, 1, len(wire))
		other := protowire.AppendVarint(protowire.AppendTag(slices.Clone(wire), 99, protowire.VarintType), 1)
		wantNileSyncError(t, f.sync.ReceiveBlock(f.source, other), p2p.NileFetchConflicting, p2p.NileSelectAnotherPeer)
		wantNileFetchReleased(t, f)
	})
}

func TestNileFetchReportsBoundedPrefixAndRemaining(t *testing.T) {
	// A complete P03 inventory of 2,000 new IDs, with 7 beyond it.
	for _, tc := range []struct {
		name   string
		limits p2p.NileFetchLimits
		count  int
	}{
		{"count_cap", p2p.NileFetchLimits{MaxBlockBytes: 256, MaxBatchBytes: 25600}, 100},
		{"byte_budget_defers_tail", p2p.NileFetchLimits{MaxBlocks: 2, MaxBlockBytes: 256, MaxBatchBytes: 511}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNileInitialFixture(t)
			f.policy.MaxHeight = 2009
			const remain = 7
			ids := make([]nileWirePoint, 2001)
			ids[0], ids[1] = nileWirePoint{2, f.ids[2][:]}, nileWirePoint{3, f.ids[3][:]}
			for i := 2; i < len(ids); i++ {
				n := int64(i) + 2
				id := syntheticNileID(n)
				ids[i] = nileWirePoint{n, id[:]}
			}
			acceptNileFetchInventory(t, f, nileInventoryBytes(ids, remain))
			req := beginNileFetch(t, f, tc.limits)
			gotIDs := decodeNileFetchRequest(t, req.Message)
			if len(gotIDs) != tc.count || req.Requested != tc.count ||
				req.DeferredIDs != len(ids)-1-tc.count || req.InventoryRemaining != remain {
				t.Fatalf("incorrect prefix/remaining: encoded=%d count=%d deferred=%d remaining=%d",
					len(gotIDs), req.Requested, req.DeferredIDs, req.InventoryRemaining)
			}
			for i, id := range gotIDs {
				if id != [32]byte(ids[i+1].hash) {
					t.Fatalf("prefix ID %d not in request order", i)
				}
			}
			t.Logf("request=%d deferred=%d remaining-after-inventory=%d", req.Requested, req.DeferredIDs, req.InventoryRemaining)
			if tc.count == 1 {
				if err := f.sync.ReceiveBlock(f.source, nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])); err != nil {
					t.Fatal(err)
				}
				out, err := f.sync.TakeFetchedBlocks(f.source)
				if err != nil || out == nil || len(out.Blocks) != 1 || out.Blocks[0].ID != f.ids[3] ||
					out.DeferredIDs != req.DeferredIDs || out.InventoryRemaining != req.InventoryRemaining {
					t.Fatalf("handoff lost deferred count or ID: %+v %v", out, err)
				}
			} else {
				f.sync.Abandon(f.source)
			}
			wantNileFetchReleased(t, f)
		})
	}
}

func TestNileFetchDoesNotAcceptDeferredIDOnCurrentConnection(t *testing.T) {
	f := newNileInitialFixture(t)
	blocks := nileFetchFixtureBlocks(t)
	acceptNileFetchInventory(t, f, f.reply(1, 3))
	req := beginNileFetch(t, f, p2p.NileFetchLimits{MaxBlocks: 1})
	if req.DeferredIDs != 1 || !slices.Equal(decodeNileFetchRequest(t, req.Message), [][32]byte{f.ids[2]}) {
		t.Fatalf("expected only #2 requested: %+v", req)
	}
	// #3 was in the inventory, but was not requested in this prefix.
	wire := nileFetchWireBlock(t, blocks[3])
	wantNileSyncError(t, f.sync.ReceiveBlock(f.source, wire), p2p.NileFetchUnrequested, p2p.NileSelectAnotherPeer)
	wantNileFetchReleased(t, f)

	f.source.Connection++ // fresh exchange can request #3 explicitly
	acceptNileFetchInventory(t, f, f.reply(2, 3))
	r := beginNileFetch(t, f, p2p.NileFetchLimits{MaxBlocks: 1})
	if r.DeferredIDs != 0 || !slices.Equal(decodeNileFetchRequest(t, r.Message), [][32]byte{f.ids[3]}) {
		t.Fatalf("fresh exchange did not request #3: %+v", r)
	}
	if err := f.sync.ReceiveBlock(f.source, wire); err != nil {
		t.Fatal(err)
	}
	got, err := f.sync.TakeFetchedBlocks(f.source)
	if err != nil || got == nil || len(got.Blocks) != 1 || got.Blocks[0].ID != f.ids[3] {
		t.Fatalf("explicitly requested #3 did not recover: %+v %v", got, err)
	}
	t.Logf("deferred #3 rejected on connection %d; accepted only on connection %d after explicit request",
		req.Source.Connection, r.Source.Connection)
}
