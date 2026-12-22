package p2p_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func handNileMultiFirst(t *testing.T, f *nileInitialFixture) (*p2p.NileFetchRequest, *p2p.NileFetchedBatch) {
	t.Helper()
	acceptNileFetchInventory(t, f, f.reply(1, 3))
	req := beginNileMultiFetch(t, f, p2p.NileFetchLimits{MaxBlocks: 1})
	blocks := nileFetchFixtureBlocks(t)
	if err := f.sync.ReceiveBlock(f.source, nileFetchWireBlock(t, blocks[2])); err != nil {
		t.Fatal(err)
	}
	out, err := f.sync.TakeFetchedBlocks(f.source)
	if err != nil || out == nil || len(out.Blocks) != 1 || out.Blocks[0].ID != f.ids[2] || out.DeferredIDs != 1 {
		t.Fatalf("first handoff: %+v, %v", out, err)
	}
	wantNileFetchAwaitingConsumer(t, f)
	return req, out
}

func TestNileMultiFetchRetiresOnConsumerStopOrStaleBinding(t *testing.T) {
	for _, how := range []string{"consumer_rejects", "user_cancel", "deadline_without_ack", "deadline_during_confirmation", "view_changes"} {
		t.Run(how, func(t *testing.T) {
			f := newNileInitialFixture(t)
			before, index := f.view.local, maps.Clone(f.view.history)
			req, out := handNileMultiFirst(t, f)
			switch how {
			case "consumer_rejects":
				if err := f.sync.RejectFetchedBatch(f.source, out.Receipt); err != nil {
					t.Fatal(err)
				}
			case "user_cancel":
				f.sync.Abandon(f.source)
			case "deadline_without_ack":
				f.now = req.Deadline
				p, err := f.sync.FetchProgress(f.source)
				wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
				if p != (p2p.NileFetchProgress{}) {
					t.Fatalf("expired handoff still active: %+v", p)
				}
			case "deadline_during_confirmation":
				f.view.beforeCheck = func() { f.now = req.Deadline }
				r, err := f.sync.ContinueFetch(f.source, out.Receipt)
				wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
				if r != nil {
					t.Fatal("late acknowledgement started a batch")
				}
			case "view_changes":
				f.view.current++
				r, err := f.sync.ContinueFetch(f.source, out.Receipt)
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
				if r != nil {
					t.Fatal("stale acknowledgement started a batch")
				}
			}
			r, err := f.sync.ContinueFetch(f.source, out.Receipt)
			wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			if r != nil {
				t.Fatal("stopped exchange issued another request")
			}
			wantNileFetchReleased(t, f)
			if before != f.view.local || !maps.Equal(index, f.view.history) {
				t.Fatal("stopped exchange changed local chain")
			}
			t.Logf("%s requests=1 handoffs=1 source=%+v before=%s after=%s reads=%v",
				how, req.Source, nileViewSummary(before), nileViewSummary(f.view.local), f.view.reads)
		})
	}
}

func TestNileMultiFetchRequiresNewConnectionAndNewCheckAfterSourceChange(t *testing.T) {
	for _, mode := range []string{"disconnect", "reselect_during_confirmation"} {
		t.Run(mode, func(t *testing.T) {
			f := newNileInitialFixture(t)
			_, oldBatch := handNileMultiFirst(t, f)
			old := f.source
			next := p2p.NileSyncSource{Peer: "fixture-B", Connection: old.Connection + 1}
			newView := &nileInitialTestView{nileAdmissionView: nileFixtureView(f.ids, 0, 1, 2)}
			if mode == "disconnect" {
				f.sync.Abandon(old)
				wantNileFetchReleased(t, f)
				// The retired connection generation cannot be re-armed.
				_, err := f.sync.Begin(old, f.hello, f.view, f.policy)
				wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
				if _, err := f.sync.Begin(next, f.hello, newView, f.policy); err != nil {
					t.Fatal(err)
				}
			} else {
				f.view.beforeCheck = func() {
					if _, err := f.sync.Begin(next, f.hello, newView, f.policy); err != nil {
						t.Fatal(err)
					}
				}
				r, err := f.sync.ContinueFetch(old, oldBatch.Receipt)
				wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
				if r != nil {
					t.Fatal("source switch published an old suffix request")
				}
			}

			f.view, f.source = newView, next
			if err := f.sync.ReceiveInventory(next, f.reply(1, 3)); err != nil {
				t.Fatal(err)
			}
			newReq := beginNileMultiFetch(t, f, p2p.NileFetchLimits{MaxBlocks: 1})
			if !slices.Equal(decodeNileFetchRequest(t, newReq.Message), f.ids[2:3]) {
				t.Fatal("fresh inventory inherited advancement from the old exchange")
			}
			bs := nileFetchFixtureBlocks(t)
			w2, w3 := nileFetchWireBlock(t, bs[2]), nileFetchWireBlock(t, bs[3])
			wantNileSyncError(t, f.sync.ReceiveBlock(old, w2), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			f.sync.Abandon(old)
			wantNileFetchProgress(t, f, 1, 0, 0)
			if err := f.sync.ReceiveBlock(next, w2); err != nil {
				t.Fatal(err)
			}
			handoff, err := f.sync.TakeFetchedBlocks(next)
			if err != nil || handoff == nil {
				t.Fatalf("new batch: %+v, %v", handoff, err)
			}
			r, err := f.sync.ContinueFetch(next, oldBatch.Receipt)
			wantNileSyncError(t, err, p2p.NileFetchBadReceipt, p2p.NileIgnoreSyncMessage)
			if r != nil {
				t.Fatal("old connection's receipt re-used in new exchange")
			}
			r, err = f.sync.ContinueFetch(next, handoff.Receipt)
			if err != nil || r == nil || !slices.Equal(decodeNileFetchRequest(t, r.Message), f.ids[3:]) {
				t.Fatalf("new exchange couldn't request checked suffix: %+v, %v", r, err)
			}
			if err := f.sync.ReceiveBlock(next, w3); err != nil {
				t.Fatal(err)
			}
			got, err := f.sync.TakeFetchedBlocks(next)
			if err != nil || got == nil || got.Source != next || got.Anchor.ID != f.ids[2] ||
				len(got.Blocks) != 1 || got.Blocks[0].ID != f.ids[3] {
				t.Fatalf("new exchange didn't recover: %+v, %v", got, err)
			}
			if err := f.sync.RejectFetchedBatch(next, got.Receipt); err != nil {
				t.Fatal(err)
			}
			wantNileFetchReleased(t, f)
			t.Logf("mode=%s rechecked source=%+v new requests=2 handoffs=2 reads=%v", mode, next, newView.reads)
		})
	}
}

func TestNileMultiFetchBoundsAllBatchesAndNeverFollowsRemainingCount(t *testing.T) {
	f := newNileInitialFixture(t)
	before, index := f.view.local, maps.Clone(f.view.history)
	const (
		count     = 2000
		remain    = 7
		perBatch  = 97 // enforced by the byte budget, tighter than count cap 100
		itemBytes = 256
	)
	f.policy.MaxHeight = 2 + count + remain
	ids := make([]nileWirePoint, count+1)
	ids[0] = nileWirePoint{2, f.ids[2][:]}
	wires := make([][]byte, count)
	parent := f.ids[2]
	first := nileFetchFixtureBlocks(t)[3]
	for i := range wires {
		n := int64(i) + 3
		b := first
		if i > 0 {
			b = &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
				Number: n, ParentHash: slices.Clone(parent[:]), TxTrieRoot: block.ZeroHash(),
				Timestamp: n * 3000,
			}}}
		}
		id := nileFetchComputedID(t, b)
		wires[i], ids[i+1] = nileFetchWireBlock(t, b), nileWirePoint{n, id[:]}
		parent = id
	}
	acceptNileFetchInventory(t, f, nileInventoryBytes(ids, remain))
	req := beginNileMultiFetch(t, f, p2p.NileFetchLimits{MaxBlockBytes: itemBytes, MaxBatchBytes: perBatch * itemBytes})
	deadline := req.Deadline
	handoffs, requests := 0, 0
	for at := 0; at < count; {
		requests++
		n := min(perBatch, count-at)
		gotIDs := decodeNileFetchRequest(t, req.Message)
		if req.BatchNumber != requests || len(gotIDs) != n || req.Requested != n ||
			req.DeferredIDs != count-at-n || req.InventoryRemaining != remain || !req.Deadline.Equal(deadline) {
			t.Fatalf("incorrect request %d: got=%d deferred=%d peer_remaining=%d deadline=%v",
				requests, len(gotIDs), req.DeferredIDs, req.InventoryRemaining, req.Deadline)
		}
		wantNileFetchProgress(t, f, n, 0, 0)
		bytes := 0
		for i, id := range gotIDs {
			if id != [32]byte(ids[at+i+1].hash) {
				t.Fatalf("request %d ID %d jumped out of original inventory", requests, i)
			}
			wire := wires[at+i]
			if err := f.sync.ReceiveBlock(f.source, wire); err != nil {
				t.Fatalf("receive synthetic block %d: %v", at+i+3, err)
			}
			bytes += len(wire)
		}
		wantNileFetchProgress(t, f, n, n, bytes)
		out, err := f.sync.TakeFetchedBlocks(f.source)
		if err != nil || out == nil || out.BatchNumber != requests ||
			out.Anchor.ID != [32]byte(ids[at].hash) || out.Anchor.Number != int64(at+2) ||
			len(out.Blocks) != n || out.DeferredIDs != count-at-n || out.InventoryRemaining != remain {
			t.Fatalf("incorrect handoff of batch %d: present=%v err=%v", requests, out != nil, err)
		}
		for i, candidate := range out.Blocks {
			if candidate.ID != [32]byte(ids[at+i+1].hash) || candidate.Number != int64(at+i+3) {
				t.Fatalf("batch %d candidate %d out of order", requests, i)
			}
		}
		handoffs++
		at += n
		wantNileFetchAwaitingConsumer(t, f)
		t.Logf("request=%d anchor=%d/%x returned=%d last=%d/%x deferred=%d peer_remaining=%d",
			requests, out.Anchor.Number, out.Anchor.ID, n, out.Blocks[n-1].Number, out.Blocks[n-1].ID,
			out.DeferredIDs, out.InventoryRemaining)
		req, err = f.sync.ContinueFetch(f.source, out.Receipt)
		if at == count {
			wantNileSyncError(t, err, p2p.NileFetchInventoryExhausted, p2p.NileNeedCheckedInventory)
			if req != nil {
				t.Fatal("invented IDs from the peer's remaining count")
			}
		} else if err != nil || req == nil {
			t.Fatalf("checked suffix unavailable after %d: %+v %v", at, req, err)
		}
	}
	wantNileFetchReleased(t, f)
	wantBatches := (count + perBatch - 1) / perBatch
	if requests != wantBatches || handoffs != wantBatches || before != f.view.local || !maps.Equal(index, f.view.history) {
		t.Fatalf("requests=%d handoffs=%d, want %d of each and unchanged local chain", requests, handoffs, wantBatches)
	}
	t.Logf("total-request/handovers=%d/%d candidates=%d peer_remaining=%d before=%s after=%s index_unchanged=true",
		requests, handoffs, count, remain, nileViewSummary(before), nileViewSummary(f.view.local))
}
