package p2p_test

import (
	"encoding/hex"
	"errors"
	"maps"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func TestNileInitialSyncTimeoutAndReselect(t *testing.T) {
	f := newNileInitialFixture(t)
	wantNileSyncError(t, f.sync.ReceiveInventory(f.source, f.reply(2, 3)), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	first := f.begin(t)
	// The same peer can reconnect only with a distinct, local generation.
	req, err := f.sync.Begin(f.source, f.hello, f.view, f.policy)
	wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
	if req != nil {
		t.Fatal("rearmed a pending connection")
	}
	f.now = f.now.Add(f.policy.Timeout)
	// Equal to the deadline is already expired, without a timer callback.
	wantNileSyncError(t, f.sync.ReceiveInventory(f.source, f.reply(2, 3)), p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
	req, err = f.sync.Begin(f.source, f.hello, f.view, f.policy)
	wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
	if req != nil {
		t.Fatal("rearmed the expired connection")
	}

	old := f.source
	f.source.Connection++
	second := f.begin(t)
	if !slices.Equal(first.Message, second.Message) {
		t.Fatal("connection generation leaked to the wire")
	}
	f.sync.Abandon(old) // a late disconnect belongs to the old connection
	wire := f.reply(2, 3)
	wantNileSyncError(t, f.sync.ReceiveInventory(old, wire), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	wrongPeer := p2p.NileSyncSource{Peer: "fixture-B", Connection: f.source.Connection}
	wantNileSyncError(t, f.sync.ReceiveInventory(wrongPeer, wire), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	if err := f.sync.ReceiveInventory(f.source, wire); err != nil {
		t.Fatal(err)
	}
	if plan, err := f.sync.TakePlan(old); plan != nil {
		t.Fatalf("old connection received new plan: %+v", plan)
	} else {
		wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	}
	plan, err := f.sync.TakePlan(f.source)
	if err != nil || plan == nil || plan.Source != f.source || len(plan.IDs) != 1 ||
		plan.IDs[0].ID != hex.EncodeToString(f.ids[3][:]) {
		t.Fatalf("new source did not recover: %+v, %v", plan, err)
	}
	wantNileSyncError(t, f.sync.ReceiveInventory(f.source, wire), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	t.Logf("identical wire request/reply on old=%+v vs new=%+v; only new can yield plan; reads=%v",
		old, f.source, f.view.reads)
}

func TestNileInitialSyncRequiresLocalPolicy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy p2p.NileSyncPolicy
		want   p2p.NileSyncReason
		next   p2p.NileAdmissionAction
		reads  []string
	}{
		{"no_timeout", p2p.NileSyncPolicy{MaxHeight: 3}, p2p.NileSyncInvalidPolicy, p2p.NileInspectLocalView, nil},
		{"no_room_above_head", p2p.NileSyncPolicy{MaxHeight: 2, Timeout: time.Second},
			p2p.NileSyncInvalidPolicy, p2p.NileInspectLocalView, []string{"snapshot", "revision:41"}},
		{"peer_tip_over_limit", p2p.NileSyncPolicy{MaxHeight: 3, Timeout: time.Second},
			p2p.NileSyncHeightLimit, p2p.NileSelectAnotherPeer, []string{"snapshot", "revision:41"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNileInitialFixture(t)
			h := firstNileHello(t)
			h.HeadBlockId = syntheticNileHelloID(4)
			r, err := f.sync.Begin(f.source, helloBytes(t, h), f.view, tc.policy)
			wantNileSyncError(t, err, tc.want, tc.next)
			if r != nil || !slices.Equal(f.view.reads, tc.reads) {
				t.Fatalf("issued request or unexpected reads: request=%+v reads=%v", r, f.view.reads)
			}
		})
	}
}

func TestNileInitialSyncInvalidatesAtHandoff(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stage      string
		invalidate func(*nileInitialFixture)
		want       p2p.NileAdmissionReason
		action     p2p.NileAdmissionAction
	}{
		{"changed_before_inventory", "receive", func(f *nileInitialFixture) { f.view.current++ },
			p2p.NileStaleLocalView, p2p.NileRefreshLocalView},
		{"changed_after_inventory", "take", func(f *nileInitialFixture) { f.view.current++ },
			p2p.NileStaleLocalView, p2p.NileRefreshLocalView},
		{"changed_during_handoff", "take", func(f *nileInitialFixture) {
			f.view.beforeCheck = func() { f.view.current++ }
		}, p2p.NileStaleLocalView, p2p.NileRefreshLocalView},
		{"revision_io_error_at_handoff", "take", func(f *nileInitialFixture) { f.view.revisionErr = errors.New("fixture revision unavailable") },
			p2p.NileLocalReadFailed, p2p.NileInspectLocalView},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNileInitialFixture(t)
			before, index := f.view.local, maps.Clone(f.view.history)
			f.begin(t)
			wire := f.reply(2, 3)
			if tc.stage == "take" {
				if err := f.sync.ReceiveInventory(f.source, wire); err != nil {
					t.Fatal(err)
				}
				tc.invalidate(f)
				plan, err := f.sync.TakePlan(f.source)
				wantNileViewError(t, err, tc.want, tc.action)
				if plan != nil {
					t.Fatalf("published a stale plan: %+v", plan)
				}
			} else {
				tc.invalidate(f)
				wantNileViewError(t, f.sync.ReceiveInventory(f.source, wire), tc.want, tc.action)
			}
			if plan, err := f.sync.TakePlan(f.source); plan != nil || err == nil {
				t.Fatal("invalidated exchange remained available")
			}
			if before != f.view.local || !maps.Equal(index, f.view.history) {
				t.Fatal("exchange changed local chain data")
			}
			t.Logf("before=%s after=%s current=%d reads=%v index_unchanged=true",
				nileViewSummary(before), nileViewSummary(f.view.local), f.view.current, f.view.reads)
		})
	}

	t.Run("deadline_passes_during_handoff", func(t *testing.T) {
		f := newNileInitialFixture(t)
		f.begin(t)
		if err := f.sync.ReceiveInventory(f.source, f.reply(2, 3)); err != nil {
			t.Fatal(err)
		}
		f.view.beforeCheck = func() { f.now = f.now.Add(f.policy.Timeout) }
		got, err := f.sync.TakePlan(f.source)
		wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
		if got != nil {
			t.Fatalf("released a plan after the deadline: %+v", got)
		}
	})
}

func TestNileInitialSyncSourceChangesDuringRead(t *testing.T) {
	for _, phase := range []string{"summary", "handoff"} {
		t.Run(phase, func(t *testing.T) {
			f := newNileInitialFixture(t)
			newView := &nileInitialTestView{nileAdmissionView: nileFixtureView(f.ids, 0, 2, 2)}
			next := p2p.NileSyncSource{Peer: "fixture-B", Connection: f.source.Connection + 1}
			var nextRequest *p2p.NileSummaryRequest
			var switchErr error
			switchSource := func() {
				nextRequest, switchErr = f.sync.Begin(next, f.hello, newView, f.policy)
			}
			var err error
			if phase == "summary" {
				f.view.afterRead = func(n int64) {
					if n == 2 {
						switchSource()
					}
				}
				var r *p2p.NileSummaryRequest
				r, err = f.sync.Begin(f.source, f.hello, f.view, f.policy)
				if r != nil {
					t.Fatal("published a request on the retired connection")
				}
			} else {
				f.begin(t)
				if err := f.sync.ReceiveInventory(f.source, f.reply(2, 3)); err != nil {
					t.Fatal(err)
				}
				f.view.beforeCheck = switchSource
				var plan *p2p.NileInitialFetchPlan
				plan, err = f.sync.TakePlan(f.source)
				if plan != nil {
					t.Fatal("published a plan on the retired connection")
				}
			}
			wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if switchErr != nil || nextRequest == nil || nextRequest.Source != next {
				t.Fatalf("could not select replacement: %+v %v", nextRequest, switchErr)
			}
			if err := f.sync.ReceiveInventory(next, f.reply(2, 3)); err != nil {
				t.Fatal(err)
			}
			got, err := f.sync.TakePlan(next)
			if err != nil || got == nil || got.Source != next {
				t.Fatalf("old operation disturbed new source: %+v, %v", got, err)
			}
			t.Logf("old reads=%v; new source=%+v reads=%v", f.view.reads, got.Source, newView.reads)
		})
	}
}

func TestNileInitialSyncLimits(t *testing.T) {
	for _, tc := range []struct {
		name        string
		anchor, cap int64
		total       int
		remain      int64
		want        p2p.NileSyncReason
	}{
		{"exact_batch_and_ceiling", 2, 2006, 2001, 4, ""},
		{"java_receiver_would_allow_short_positive_remain", 2, 2006, 2000, 4, p2p.NileSyncBadInventory},
		{"too_many_ids", 2, 2006, 2002, 0, p2p.NileSyncBadInventory},
		{"implied_tip_exceeds_ceiling", 2, 2006, 2001, 5, p2p.NileSyncHeightLimit},
		{"max_int64_last", math.MaxInt64 - 1, math.MaxInt64, 2, 0, ""},
		{"remaining_would_overflow", math.MaxInt64 - 2000, math.MaxInt64, 2001, 1, p2p.NileSyncHeightLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNileInitialFixture(t)
			h := firstNileHello(t)
			h.HeadBlockId, h.SolidBlockId = syntheticNileHelloID(tc.cap), syntheticNileHelloID(tc.anchor+1)
			f.hello = helloBytes(t, h)
			f.policy.MaxHeight = tc.cap
			f.view = newNileSyntheticView(f.ids[0], tc.anchor, tc.anchor)
			r := f.begin(t)
			want := p2p.NileChainPoint{Number: tc.anchor, ID: syntheticNileID(tc.anchor)}
			if got := decodeNileSummary(t, r.Message); !slices.Equal(got, []p2p.NileChainPoint{want}) {
				t.Fatalf("wrong singleton summary: %+v", got)
			}
			ids := make([]nileWirePoint, tc.total)
			for i := range ids {
				num := tc.anchor + int64(i)
				id := syntheticNileID(num)
				ids[i] = nileWirePoint{number: num, hash: id[:]}
			}
			msg := nileInventoryBytes(ids, tc.remain)
			err := f.sync.ReceiveInventory(f.source, msg)
			if tc.want != "" {
				wantNileSyncError(t, err, tc.want, p2p.NileSelectAnotherPeer)
				if plan, err := f.sync.TakePlan(f.source); plan != nil || err == nil {
					t.Fatal("released an out-of-bound reply")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			plan, err := f.sync.TakePlan(f.source)
			if err != nil || plan == nil || plan.Anchor != want || plan.Remaining != tc.remain ||
				len(plan.IDs) != tc.total-1 || len(plan.IDs) == 0 ||
				plan.IDs[len(plan.IDs)-1].ID != hex.EncodeToString(ids[len(ids)-1].hash) {
				t.Fatalf("limit case not retained correctly, plan exists=%v err=%v", plan != nil, err)
			}
			t.Logf("anchor=%d/%x ids=%d bytes=%d remain=%d ceiling=%d reads=%v",
				want.Number, want.ID, tc.total-1, len(msg), tc.remain, tc.cap, f.view.reads)
		})
	}
}

func newNileSyntheticView(genesis [32]byte, solid, head int64) *nileInitialTestView {
	return &nileInitialTestView{
		nileAdmissionView: &nileAdmissionView{
			local: p2p.NileChainSnapshot{Revision: nileTestRevision, GenesisID: genesis, Lowest: solid,
				Solid: p2p.NileChainPoint{Number: solid, ID: syntheticNileID(solid)},
				Head:  p2p.NileChainPoint{Number: head, ID: syntheticNileID(head)}},
			current: nileTestRevision,
		},
		makeID: syntheticNileID,
	}
}

func TestNileInitialSyncCapsSummaryButKeepsBounds(t *testing.T) {
	f := newNileInitialFixture(t)
	const head = math.MaxInt64 - 1
	f.view = newNileSyntheticView(f.ids[0], 1, head)
	h := firstNileHello(t)
	h.HeadBlockId, h.SolidBlockId = syntheticNileHelloID(math.MaxInt64), syntheticNileHelloID(head)
	f.hello, f.policy.MaxHeight = helloBytes(t, h), math.MaxInt64
	r := f.begin(t)
	got := decodeNileSummary(t, r.Message)
	if len(got) != 30 || got[0].Number != 1 || got[29].Number != head || got[1].Number != 1+(head-1)/2+1 {
		t.Fatalf("summary did not preserve endpoints and spacing: %+v", got)
	}
	for i, p := range got {
		if p.ID != syntheticNileID(p.Number) || (i > 0 && p.Number <= got[i-1].Number) {
			t.Fatalf("wrong summary ID or order at %d: %+v", i, p)
		}
	}
	// A real local ID within the allowed height interval is still not an
	// anchor when it was not one of the sampled IDs.
	id := syntheticNileID(2)
	wantNileSyncError(t, f.sync.ReceiveInventory(f.source, nileInventoryBytes([]nileWirePoint{{2, id[:]}}, 0)),
		p2p.NileSyncBadAnchor, p2p.NileSelectAnotherPeer)
	if len(f.view.reads) != 34 {
		t.Fatalf("expected 30 canonical reads and four metadata/revision calls: %v", f.view.reads)
	}
	t.Logf("IDs=%d first=%d/%x last=%d/%x reads=%v", len(got), got[0].Number, got[0].ID, got[29].Number, got[29].ID, f.view.reads)
}
