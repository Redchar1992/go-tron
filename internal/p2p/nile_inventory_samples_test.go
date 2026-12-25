package p2p_test

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func wantNileInventorySamplesInconsistent(t *testing.T, err error, solid, last, remaining int64) {
	t.Helper()
	wantNileSyncError(t, err, p2p.NileSyncInventorySamplesInconsistent, p2p.NileSelectAnotherPeer)
	for _, detail := range []string{fmt.Sprintf("HELLO solid height %d", solid),
		fmt.Sprintf("inventory last height %d", last), fmt.Sprintf("remaining %d", remaining)} {
		if !strings.Contains(err.Error(), detail) {
			t.Fatalf("missing sampling diagnostic %q in %v", detail, err)
		}
	}
}

func beginNileInventorySampleHistory(t *testing.T, x *sourceFixture, source p2p.NileSyncSource,
	solid int64, transition bool) {
	t.Helper()
	c, local := x.coord, x.current.local
	hello := helloBytes(t, nileTransitionPeer(t, x, solid, 3))
	var summary *p2p.NileSummaryRequest
	if transition {
		r, err := c.ReceiveHistoryHelloForTransition(source, hello)
		if err != nil || r.HeadMatch != nil || r.Summary == nil {
			t.Fatalf("ahead HELLO did not enter history via P21: %+v, %v", r, err)
		}
		summary = r.Summary
	} else {
		r, err := c.ReceiveWithKeepalive(source, hello)
		if err != nil || r.Summary == nil || r.Fetch != nil || r.Pong != nil || r.History != nil || r.Departure != nil {
			t.Fatalf("fresh HELLO did not enter history: %+v, %v", r, err)
		}
		summary = r.Summary
	}
	if summary.Source != source || summary.ViewRevision != local.Revision ||
		!slices.Equal(decodeNileSummary(t, summary.Message), []p2p.NileChainPoint{local.Head}) {
		t.Fatalf("unexpected fresh view or ancestor summary: %+v", summary)
	}
}

func TestNileInventorySamplesRequireFreshSource(t *testing.T) {
	for _, mode := range []string{"ordinary", "guarded", "transition_ahead"} {
		t.Run(mode, func(t *testing.T) {
			guarded := mode != "ordinary"
			var x *sourceFixture
			if guarded {
				x = newNileGuardedHistoryFixture(t, 1)
			} else {
				x = newSourceFixture(t, 1)
			}
			c, f, local := x.coord, x.f, x.current.local
			assertNileTransitionViewUnchanged(t, x.current)
			a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
			beginNileInventorySampleHistory(t, x, a, 3, mode == "transition_ahead")
			reply := f.reply(1, 2)
			out, err := c.ReceiveWithKeepalive(a, reply)
			wantNileInventorySamplesInconsistent(t, err, 3, 2, 0)
			p := c.Poll()
			if out != (p2p.NileSessionMessages{}) || p.Stage != p2p.NileSourceConnecting || p.Choice == nil ||
				p.Choice.Peer != "fixture-B" || p.Last.Kind != p2p.NileStopSourceUnsuitable ||
				p.Last.Source != a || p.Last.Stage != p2p.NileSourceInventory || p.Last.Err != err ||
				p.Progress != (p2p.NileFetchProgress{}) || x.acquired != 1 {
				t.Fatalf("incompatible samples should end only this exchange, with no fetch or peer-fault status: %+v, %+v", out, p)
			}
			if second := c.Poll(); second.Choice != nil || second.Until != p.Until {
				t.Fatalf("pending B choice was duplicated or extended: %+v", second)
			}
			if guarded {
				batch, err := c.TakeGuardedHistoryBatch(a)
				wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
				if batch != nil {
					t.Fatal("unsuitable exchange leaked a guarded handoff")
				}
			} else {
				batch, err := c.TakeBatch(a)
				wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
				if batch != nil {
					t.Fatal("unsuitable exchange leaked a batch")
				}
			}
			b := x.attach(t, *p.Choice, 19).Source
			beginNileInventorySampleHistory(t, x, b, 2, false)
			wantNileKeepaliveRejected(t, c, a, reply, p2p.NileSyncWrongSource)
			// Identical inventory bytes are now sufficient. The old
			// connection's #3 solid must not affect B's #2 claim.
			out, err = c.ReceiveWithKeepalive(b, reply)
			if err != nil || out.Fetch == nil || out.Fetch.Source != b || out.Fetch.ViewRevision != local.Revision ||
				out.Fetch.Requested != 1 || !slices.Equal(decodeNileFetchRequest(t, out.Fetch.Message), f.ids[2:3]) {
				t.Fatalf("B inherited an old sample or requested unlisted IDs: %+v, %v", out, err)
			}
			raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[2])
			wantNileKeepaliveRejected(t, c, a, raw, p2p.NileSyncWrongSource)
			if r, err := c.ReceiveWithKeepalive(b, raw); err != nil || r != (p2p.NileSessionMessages{}) {
				t.Fatalf("B's requested block did not enter the buffer: %+v, %v", r, err)
			}
			acquisitions := 2 // one independent view per connection
			if guarded {
				h := takeNileGuardedHistoryFixture(t, x, b, 2, 2)
				result, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
				if err != nil || result.Status != p2p.NileHistoryNeedsRecheck {
					t.Fatalf("candidate report became canonical proof: %+v, %v", result, err)
				}
				wantNileGuardPending(t, c, b)
				acquisitions++ // the explicit report also checks a fresh canonical view
			} else {
				h, err := c.TakeBatch(b)
				if err != nil || h == nil || h.Anchor != local.Head || h.Source != b ||
					len(h.Blocks) != 1 || h.Blocks[0].ID != f.ids[2] {
					t.Fatalf("B did not deliver the one actual successor: %+v, %v", h, err)
				}
				if again, err := c.TakeBatch(b); again != nil || err == nil {
					t.Fatalf("B delivered the same candidate twice: %+v, %v", again, err)
				}
			}
			if x.acquired != acquisitions || x.current.local != local || c.Poll().Progress.BufferedBytes != 0 {
				t.Fatal("exchange reuse, retained payload, or progress without canonical proof")
			}
			t.Logf("%s A=%+v prior_solid=3/%x inventory_end=2/%x A_fetches=0 stop=%s; B=%+v solid=2 summaries=2 B_fetches=1 only=2/%x handoffs=1 released=%d unchanged=%s",
				mode, a, f.ids[3], f.ids[2], p.Last.Kind, b, f.ids[2], len(raw), nileViewSummary(local))
		})
	}
}

func TestNileInventorySamplesDirectPlanBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		anchor, localHead          int64
		helloSolid, helloHead      int64
		last, remaining, maxHeight int64
		reason                     p2p.NileSyncReason
	}{
		{"one_successor_short", 1, 1, 3, 3, 2, 0, 3, p2p.NileSyncInventorySamplesInconsistent},
		{"tail_at_solid", 1, 1, 2, 3, 2, 0, 3, ""},
		{"full_solid_claim", 1, 1, 3, 3, 3, 0, 3, ""},
		{"unfinalized_tip_retreated", 1, 1, 1, 3, 2, 0, 3, ""},
		{"single_anchor", 1, 1, 3, 3, 1, 0, 3, p2p.NileSyncNoProgress},
		{"successor_without_local_progress", 1, 2, 3, 3, 2, 0, 3, p2p.NileSyncNoProgress},
		{"solid_before_anchor", 2, 2, 1, 3, 3, 0, 3, ""},
		{"full_page_end_one_below", 2, 2, 2004, 2005, 2002, 1, 2005, p2p.NileSyncInventorySamplesInconsistent},
		{"full_page_end_equal_unlisted", 2, 2, 2004, 2005, 2002, 2, 2005, ""},
		{"full_page_end_above_at_ceiling", 2, 2, 2004, 2005, 2002, 3, 2005, ""},
		{"full_page_end_above_ceiling", 2, 2, 2004, 2005, 2002, 4, 2005, p2p.NileSyncHeightLimit},
		{"covered_solid_id_conflict", 1, 1, 2, 3, 3, 0, 3, p2p.NileSyncBadInventory},
		{"short_positive_remain", 1, 1, 3, 3, 2, 1, 3, p2p.NileSyncBadInventory},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNileInitialFixture(t)
			v := nileFixtureView(f.ids, 0, 1, tc.localHead)
			f.view = &nileInitialTestView{nileAdmissionView: v}
			f.policy.MaxHeight = tc.maxHeight
			assertNileInventoryViewUnchanged(t, v, nil)
			idAt := func(n int64) [32]byte {
				if n < int64(len(f.ids)) {
					return f.ids[n]
				}
				return syntheticNileID(n)
			}
			peer := firstNileHello(t)
			peer.SolidBlockId, peer.HeadBlockId = syntheticNileHelloID(tc.helloSolid), syntheticNileHelloID(tc.helloHead)
			solidID, headID := idAt(tc.helloSolid), idAt(tc.helloHead)
			peer.SolidBlockId.Hash, peer.HeadBlockId.Hash = solidID[:], headID[:]
			f.hello = helloBytes(t, peer)
			summary := f.begin(t)
			anchor := p2p.NileChainPoint{Number: tc.anchor, ID: idAt(tc.anchor)}
			if !slices.Contains(decodeNileSummary(t, summary.Message), anchor) {
				t.Fatalf("expected complete anchor in sent summary: %+v", anchor)
			}
			items := make([]nileWirePoint, tc.last-tc.anchor+1)
			for i := range items {
				n := tc.anchor + int64(i)
				id := idAt(n)
				if tc.name == "covered_solid_id_conflict" && n == tc.helloSolid {
					id[31] ^= 1
				}
				items[i] = nileWirePoint{n, id[:]}
			}
			err := f.sync.ReceiveInventory(f.source, nileInventoryBytes(items, tc.remaining))
			t.Logf("%s source=%+v local=%s HELLO_solid=%d/%x last=%d/%x remaining=%d successors=%d end=%d error=%v",
				tc.name, f.source, nileViewSummary(v.local), tc.helloSolid, solidID, tc.last, items[len(items)-1].hash,
				tc.remaining, len(items)-1, tc.last+tc.remaining, err)
			if tc.reason != "" {
				if tc.reason == p2p.NileSyncInventorySamplesInconsistent {
					wantNileInventorySamplesInconsistent(t, err, tc.helloSolid, tc.last, tc.remaining)
				} else {
					wantNileSyncError(t, err, tc.reason, p2p.NileSelectAnotherPeer)
				}
				if r, err := f.sync.BeginFetch(f.source, p2p.NileFetchLimits{MaxBlocks: 1}); r != nil || err == nil {
					t.Fatalf("unsuitable reply leaked a fetch: %+v, %v", r, err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				p, err := f.sync.TakePlan(f.source)
				if err != nil || p == nil || p.Source != f.source || p.ViewRevision != summary.ViewRevision ||
					p.Anchor != anchor || p.Remaining != tc.remaining || len(p.IDs) != len(items)-1 {
					t.Fatalf("plan did not hand off only the listed IDs: %+v, %v", p, err)
				}
				for i, item := range items[1:] {
					if p.IDs[i].Number != item.number || p.IDs[i].ID != hex.EncodeToString(item.hash) {
						t.Fatalf("plan contents at %d do not match the complete listed ID", i)
					}
				}
			}
			p, err := f.sync.TakePlan(f.source)
			wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			if p != nil {
				t.Fatal("rejected or already consumed plan was published")
			}
		})
	}
}

func TestNileInventorySamplesKeepLocalAndGuardPriorities(t *testing.T) {
	for _, mode := range []string{"stale_view", "revision_read_failed", "guarded_anchor_is_not_head"} {
		t.Run(mode, func(t *testing.T) {
			head := int64(1)
			if mode == "guarded_anchor_is_not_head" {
				head = 2
			}
			x := newNileGuardedHistoryFixture(t, head)
			c, f := x.coord, x.f
			assertNileTransitionViewUnchanged(t, x.current)
			a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
			last := int64(2)
			if mode == "guarded_anchor_is_not_head" {
				peer := firstNileHello(t)
				peer.SolidBlockId, peer.HeadBlockId = syntheticNileHelloID(4), syntheticNileHelloID(4)
				r, err := c.Receive(a, helloBytes(t, peer))
				if err != nil || r.Summary == nil ||
					!slices.Equal(decodeNileSummary(t, r.Summary.Message), []p2p.NileChainPoint{x.current.local.Solid, x.current.local.Head}) {
					t.Fatalf("expected a genuine earlier anchor in the sent summary: %+v, %v", r, err)
				}
				last = 3 // valid for ordinary history: #1→#3, but not its guarded #2 anchor
			} else {
				beginNileInventorySampleHistory(t, x, a, 3, false)
				if mode == "stale_view" {
					x.current.beforeCheck = func() { x.current.current++ }
				} else {
					x.current.beforeCheck = func() { x.current.revisionErr = errors.New("fixture revision reader unavailable") }
				}
			}
			old := x.current
			out, err := c.ReceiveWithKeepalive(a, f.reply(1, last))
			switch mode {
			case "stale_view":
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
			case "revision_read_failed":
				wantNileViewError(t, err, p2p.NileLocalReadFailed, p2p.NileInspectLocalView)
			default:
				wantNileSyncError(t, err, p2p.NileHistoryGuardAnchor, p2p.NileVerifyAncestor)
			}
			p := c.Poll()
			if out != (p2p.NileSessionMessages{}) || p.Choice != nil || p.Stage != p2p.NileSourcePaused ||
				p.Last.Kind != p2p.NileStopLocal || p.Last.Stage != p2p.NileSourceInventory || p.Last.Source != a ||
				p.Last.Err != err || !p.Until.IsZero() || p.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("temporary-source policy overrode original local/guarded outcome: %+v, %+v", out, p)
			}
			if mode != "guarded_anchor_is_not_head" {
				x.current = freshNileHistoryGuardView(x, 42, 0, 1, head)
				assertNileTransitionViewUnchanged(t, x.current)
				c.Resume()
				fresh := x.attach(t, x.choose(t, a.Peer), 19).Source
				beginNileInventorySampleHistory(t, x, fresh, 2, false)
				requireSourceFetch(t, c, fresh, f.reply(1, 2), f.ids[2:3])
			}
			t.Logf("%s local_revision=%d next_view=%d stop=%s old_fetches=0 old_choices=0 error=%v",
				mode, old.local.Revision, x.current.local.Revision, p.Last.Kind, p.Last.Err)
		})
	}
}

func TestNileInventorySamplesResumeAfterCooling(t *testing.T) {
	x := newNileGuardedHistoryFixture(t, 1)
	c, f := x.coord, x.f
	assertNileTransitionViewUnchanged(t, x.current)
	original := x.choose(t, "fixture-A")
	a := x.attach(t, original, 9).Source
	beginNileInventorySampleHistory(t, x, a, 3, false)
	reply := f.reply(1, 2)
	failed := func(src p2p.NileSyncSource) {
		t.Helper()
		r, err := c.ReceiveWithKeepalive(src, reply)
		wantNileInventorySamplesInconsistent(t, err, 3, 2, 0)
		if r != (p2p.NileSessionMessages{}) {
			t.Fatalf("unsuitable samples emitted work: %+v", r)
		}
	}
	failed(a)
	firstRetry := f.now.Add(x.opts.Cooldown)
	bChoice := x.choose(t, "fixture-B")
	f.now = f.now.Add(x.opts.Sync.Timeout / 4)
	b := x.attach(t, bChoice, 19).Source
	beginNileInventorySampleHistory(t, x, b, 3, false)
	wantNileKeepaliveRejected(t, c, a, reply, p2p.NileSyncWrongSource)
	failed(b)
	cooling := c.Poll()
	if cooling.Stage != p2p.NileSourceCooling || !cooling.Until.Equal(firstRetry) ||
		cooling.Last.Kind != p2p.NileStopSourceUnsuitable || cooling.Last.Source != b ||
		cooling.Choice != nil || cooling.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("both unsuitable sources did not expose their earliest bounded retry: %+v", cooling)
	}
	reads := len(x.current.reads)
	f.now = firstRetry.Add(-time.Nanosecond)
	for i := 0; i < 3; i++ {
		if r := c.Poll(); r != cooling || x.acquired != 2 || len(x.current.reads) != reads {
			t.Fatalf("polling during cooldown retried or reacquired a view: %+v", r)
		}
	}

	f.now = firstRetry
	x.current = freshNileHistoryGuardView(x, 42, 0, 1, 1)
	assertNileTransitionViewUnchanged(t, x.current)
	choice := x.choose(t, a.Peer)
	fresh := p2p.NileSyncSource{Peer: a.Peer, Connection: 31}
	old, err := c.Attach(original, fresh, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	reused, err := c.Attach(choice, a, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
	if old != nil || reused != nil || x.acquired != 2 {
		t.Fatal("reused a retired choice, generation or view")
	}
	hello := x.attach(t, choice, fresh.Connection)
	requireLocalHelloWire(t, hello.Message, localHelloFixtureEndpoint(), f.ids, 0, 1, 1)
	wantNileKeepaliveRejected(t, c, a, reply, p2p.NileSyncWrongSource)
	wantNileKeepaliveRejected(t, c, b, reply, p2p.NileSyncWrongSource)
	req := bufferNileHistoryGuardFixture(t, x, fresh, 1, 2)
	h := takeNileGuardedHistoryFixture(t, x, fresh, 2, 2)
	status, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
	if err != nil || status.Status != p2p.NileHistoryNeedsRecheck || x.current.local.Head.Number != 1 ||
		x.current.local.Solid.Number != 1 || x.acquired != 4 {
		t.Fatalf("recovery did not preserve independent inclusion or fresh view acquisition: %+v, %v, acquires=%d",
			status, err, x.acquired)
	}
	wantNileGuardPending(t, c, fresh)
	t.Logf("A=%+v B=%+v unsuitable, first_retry=%s repeated_waits=3; new_A=%+v fresh_summary_revisions=41/41/%d "+
		"old_requests=0 new_requests=%d handoffs=1 id=2/%x result=%s local=%s",
		a, b, firstRetry.UTC(), fresh, req.ViewRevision, req.Requested, h.Batch.Blocks[0].ID, status.Status, nileViewSummary(x.current.local))
}
