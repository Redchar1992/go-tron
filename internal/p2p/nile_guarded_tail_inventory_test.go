package p2p_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func newNileTailInventoryFixture(t *testing.T, guarded bool, ceiling int64) *sourceFixture {
	t.Helper()
	x := newSourceFixture(t, 3)
	x.opts.Sync.MaxHeight = ceiling
	newCoordinator := p2p.NewNileSourceCoordinator
	if guarded {
		newCoordinator = p2p.NewNileGuardedHistoryCoordinator
	}
	c, err := newCoordinator([]string{"fixture-A", "fixture-B"}, x.opts, func() time.Time { return x.f.now },
		func() (p2p.NileHelloChainView, error) {
			x.acquired++
			return x.current, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	x.coord = c
	return x
}

func nileTailInventoryPeer(t *testing.T, x *sourceFixture, solid int64, next p2p.NileChainPoint) *core.HelloMessage {
	t.Helper()
	peer := nileTransitionPeer(t, x, solid, 3)
	peer.HeadBlockId = &core.HelloMessage_BlockId{Number: next.Number, Hash: next.ID[:]}
	return peer
}

func beginNileTailInventory(t *testing.T, x *sourceFixture, source p2p.NileSyncSource, peer *core.HelloMessage,
	transition bool, points []p2p.NileChainPoint) {
	t.Helper()
	c := x.coord
	message := helloBytes(t, peer)
	var summary *p2p.NileSummaryRequest
	if transition {
		out, err := c.ReceiveHistoryHelloForTransition(source, message)
		if err != nil || out.Summary == nil || out.HeadMatch != nil {
			t.Fatalf("ahead P21 HELLO did not yield the original summary: %+v, %v", out, err)
		}
		summary = out.Summary
	} else {
		out, err := c.ReceiveWithKeepalive(source, message)
		if err != nil || out.Summary == nil || out.Fetch != nil || out.History != nil || out.Pong != nil || out.Departure != nil {
			t.Fatalf("ahead HELLO did not yield the original summary: %+v, %v", out, err)
		}
		summary = out.Summary
	}
	if summary.Source != source || summary.ViewRevision != x.current.local.Revision ||
		!slices.Equal(decodeNileSummary(t, summary.Message), points) {
		t.Fatalf("unexpected full IDs or revision in the summary: %+v", summary)
	}
}

func wantNileTailInventoryReads(t *testing.T, reads []string, height int64, revision uint64, checkTail bool) {
	t.Helper()
	var canonical []string
	for _, call := range reads {
		if strings.HasPrefix(call, "canonical:") {
			canonical = append(canonical, call)
		}
	}
	if !checkTail {
		if len(canonical) != 0 {
			t.Fatalf("read a tail row outside the guarded exact-head comparison: %v", reads)
		}
		return
	}
	key, check := fmt.Sprintf("canonical:%d@%d", height, revision), fmt.Sprintf("revision:%d", revision)
	if len(canonical) != 1 || canonical[0] != key || !slices.Contains(reads[slices.Index(reads, key)+1:], check) {
		t.Fatalf("tail was not read once at the pinned revision and rechecked before publication: %v", reads)
	}
}

func takeNileTailInventoryCandidate(t *testing.T, x *sourceFixture, source p2p.NileSyncSource,
	raw []byte, next p2p.NileChainPoint) {
	t.Helper()
	c, local := x.coord, x.current.local
	if out, err := c.ReceiveWithKeepalive(source, raw); err != nil || out != (p2p.NileSessionMessages{}) {
		t.Fatalf("requested successor did not reach the checked buffer: %+v, %v", out, err)
	}
	before := c.Poll()
	h, err := c.TakeGuardedHistoryBatch(source)
	if err != nil || h == nil || h.Batch == nil || h.Batch.Anchor != local.Head || h.Batch.Source != source ||
		h.Batch.ViewRevision != local.Revision || h.Receipt == (p2p.NileHistoryHandoffReceipt{}) ||
		len(h.Batch.Blocks) != 1 || h.Batch.Blocks[0].Number != next.Number || h.Batch.Blocks[0].ID != next.ID ||
		!bytes.Equal(h.Batch.Blocks[0].Payload, raw[1:]) || before.Progress.BufferedBytes != len(raw) {
		t.Fatalf("a single exact-head successor was not handed off: %+v, %v", h, err)
	}
	got, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
	if err != nil || got.Status != p2p.NileHistoryNeedsRecheck || x.current.local != local || c.Poll().Progress.BufferedBytes != 0 {
		t.Fatalf("candidate report changed the local solid, head or evidence: %+v, %v", got, err)
	}
	wantNileGuardPending(t, c, source)
	t.Logf("source=%+v exact=%d/%x guarded_handoffs=1 released=%d status=%s unchanged=%s",
		source, next.Number, next.ID, before.Progress.BufferedBytes, got.Status, nileViewSummary(local))
}

func TestNileGuardedTailInventoryReadsSkippedHeight(t *testing.T) {
	for _, mode := range []string{"guarded_match", "guarded_mismatch", "p21_ahead_mismatch",
		"ordinary_mismatch", "ordinary_missing_index"} {
		t.Run(mode, func(t *testing.T) {
			guarded := strings.HasPrefix(mode, "guarded") || mode == "p21_ahead_mismatch"
			x := newNileTailInventoryFixture(t, guarded, 4)
			c, f, local := x.coord, x.f, x.current.local
			if mode == "ordinary_missing_index" {
				delete(x.current.history, 2)
			}
			assertNileTransitionViewUnchanged(t, x.current)
			a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
			raw, next := nileConsumerNextBlock(t, f.ids)
			wire := nileInventoryBytes([]nileWirePoint{{3, local.Head.ID[:]}, {4, next.ID[:]}}, 0)
			peer := nileTailInventoryPeer(t, x, 2, next)
			mismatch := mode == "guarded_mismatch" || mode == "p21_ahead_mismatch" || mode == "ordinary_mismatch"
			if mismatch {
				peer.SolidBlockId.Hash[31] ^= 1 // complete ID differs, embedded height stays valid
			}
			points := []p2p.NileChainPoint{local.Solid, local.Head} // P03 summary skips #2
			offset := len(x.current.reads)
			beginNileTailInventory(t, x, a, peer, mode == "p21_ahead_mismatch", points)
			if slices.Contains(x.current.reads[offset:], "canonical:2@41") {
				t.Fatalf("ahead HELLO prematurely corroborated the #2 claim: %v", x.current.reads[offset:])
			}
			offset = len(x.current.reads)
			out, err := c.ReceiveWithKeepalive(a, wire)
			atInventory := slices.Clone(x.current.reads[offset:])
			wantNileTailInventoryReads(t, atInventory, 2, local.Revision, guarded)
			selected := a
			if guarded && mismatch {
				wantNileSyncError(t, err, p2p.NileSyncGuardedTailMismatch, p2p.NileSelectAnotherPeer)
				if !strings.Contains(err.Error(), "height 2/") || !strings.Contains(err.Error(), "unfinalized tail") {
					t.Fatalf("wrong or ambiguous tail diagnostic: %v", err)
				}
				p := c.Poll()
				if p.Last.Kind != p2p.NileStopSourceUnsuitable || p.Last.Source != a || p.Last.Stage != p2p.NileSourceInventory ||
					p.Choice == nil || p.Choice.Peer != "fixture-B" || out != (p2p.NileSessionMessages{}) ||
					p.Progress != (p2p.NileFetchProgress{}) {
					t.Fatalf("tail disagreement was not one local suitability decision with zero requests: %+v, %+v", out, p)
				}
				h, takeErr := c.TakeGuardedHistoryBatch(a)
				wantNileSyncError(t, takeErr, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
				if h != nil {
					t.Fatal("retired source retained a guarded handoff")
				}

				selected = x.attach(t, *p.Choice, 19).Source
				beginNileTailInventory(t, x, selected, nileTailInventoryPeer(t, x, 2, next), false, points)
				wantNileKeepaliveRejected(t, c, a, wire, p2p.NileSyncWrongSource)
				wantNileKeepaliveRejected(t, c, a, raw, p2p.NileSyncWrongSource)
				offset = len(x.current.reads)
				out, err = c.ReceiveWithKeepalive(selected, wire)
				wantNileTailInventoryReads(t, x.current.reads[offset:], 2, local.Revision, true)
			}
			if err != nil || out.Fetch == nil || out.Fetch.Source != selected || out.Fetch.ViewRevision != local.Revision ||
				out.Fetch.Requested != 1 || !slices.Equal(decodeNileFetchRequest(t, out.Fetch.Message), [][32]byte{next.ID}) {
				t.Fatalf("wanted only the actual #4 successor from the admitted source: %+v, %v", out, err)
			}
			if guarded {
				takeNileTailInventoryCandidate(t, x, selected, raw, next)
			}
			t.Logf("%s first=%+v first_claim=2/%x local_2=%x summary_skipped_2=true first_inventory_reads=%v "+
				"active=%+v anchor=3/%x fetched_once=4/%x unchanged=%s",
				mode, a, peer.SolidBlockId.Hash, f.ids[2], atInventory, selected, local.Head.ID, next.ID, nileViewSummary(local))
		})
	}
}

func TestNileGuardedTailInventoryLocalFailuresAndRepair(t *testing.T) {
	for _, mode := range []string{"missing_row", "read_failed", "wrong_height", "malformed_id",
		"already_stale", "stale_during_mismatch"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileTailInventoryFixture(t, true, 4)
			c, f, old := x.coord, x.f, x.current
			local := old.local
			raw, next := nileConsumerNextBlock(t, f.ids)
			wire := nileInventoryBytes([]nileWirePoint{{3, local.Head.ID[:]}, {4, next.ID[:]}}, 0)
			a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
			peer := nileTailInventoryPeer(t, x, 2, next)
			if mode == "stale_during_mismatch" {
				peer.SolidBlockId.Hash[31] ^= 1
			}
			beginNileTailInventory(t, x, a, peer, false, []p2p.NileChainPoint{local.Solid, local.Head})
			reason, action := p2p.NileInvalidLocalView, p2p.NileInspectLocalView
			switch mode {
			case "missing_row":
				delete(old.history, 2)
				reason = p2p.NileMissingHistory
			case "read_failed":
				old.lookupErr = errors.New("fixture canonical index unavailable")
				reason = p2p.NileLocalReadFailed
			case "wrong_height":
				old.history[2] = f.ids[1]
			case "malformed_id":
				old.history[2] = [32]byte{}
			case "already_stale":
				old.current++
				reason, action = p2p.NileStaleLocalView, p2p.NileRefreshLocalView
			case "stale_during_mismatch":
				old.bumpOnRead = true // return old bytes, then change the revision
				reason, action = p2p.NileStaleLocalView, p2p.NileRefreshLocalView
			}
			assertNileTransitionViewUnchanged(t, old)
			offset := len(old.reads)
			out, err := c.ReceiveWithKeepalive(a, wire)
			wantNileViewError(t, err, reason, action)
			p := c.Poll()
			atInventory := slices.Clone(old.reads[offset:])
			wantNileTailInventoryReads(t, atInventory, 2, local.Revision, true)
			if out != (p2p.NileSessionMessages{}) || p.Stage != p2p.NileSourcePaused || !p.Until.IsZero() ||
				p.Last.Kind != p2p.NileStopLocal || p.Last.Source != a || p.Last.Err != err ||
				p.Last.Stage != p2p.NileSourceInventory || p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("bad local evidence should pause without a peer rejection or a fetch: %+v, %+v", out, p)
			}
			t.Logf("%s local_rev=%d actual_rev=%d read=%v stage=%s cause=%s next=%s fetches=0",
				mode, local.Revision, old.current, atInventory, p.Stage, reason, action)
			if mode != "missing_row" {
				return
			}

			x.current = freshNileHistoryGuardView(x, 42, 0, 1, 3)
			assertNileTransitionViewUnchanged(t, x.current)
			if still := c.Poll(); still != p || len(x.current.reads) != 0 {
				t.Fatalf("new local index unexpectedly resumed the old exchange: %+v", still)
			}
			c.Resume()
			b := x.attach(t, x.choose(t, a.Peer), 31).Source
			newLocal := x.current.local
			beginNileTailInventory(t, x, b, nileTailInventoryPeer(t, x, 2, next), false,
				[]p2p.NileChainPoint{newLocal.Solid, newLocal.Head})
			wantNileKeepaliveRejected(t, c, a, wire, p2p.NileSyncWrongSource)
			offset = len(x.current.reads)
			req := requireSourceFetch(t, c, b, wire, [][32]byte{next.ID})
			wantNileTailInventoryReads(t, x.current.reads[offset:], 2, 42, true)
			takeNileTailInventoryCandidate(t, x, b, raw, next)
			t.Logf("repair restored #2/%x; fresh source=%+v rev=%d no peer cooldown survived local failure, fetches=1",
				f.ids[2], b, req.ViewRevision)
		})
	}
}

func TestNileGuardedTailInventoryRechecksPreviouslySampledHeight(t *testing.T) {
	x := newNileTailInventoryFixture(t, true, 5)
	c, f, v := x.coord, x.f, x.current
	_, head4 := nileConsumerNextBlock(t, f.ids)
	v.local.Head, v.history[4], v.bodies[4] = head4, head4.ID, true
	p5 := p2p.NileChainPoint{Number: 5, ID: syntheticNileID(5)}
	a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
	top := p2p.NileChainPoint{Number: 3, ID: f.ids[3]}
	offset := len(v.reads)
	beginNileTailInventory(t, x, a, nileTailInventoryPeer(t, x, 3, p5), false,
		[]p2p.NileChainPoint{v.local.Solid, top, head4})
	if !slices.Contains(v.reads[offset:], "canonical:3@41") {
		t.Fatalf("fixture did not sample #3 in the original summary: %v", v.reads[offset:])
	}
	delete(v.history, 3) // model an index failure, not a new canonical chain
	assertNileTransitionViewUnchanged(t, v)
	offset = len(v.reads)
	out, err := c.ReceiveWithKeepalive(a, nileInventoryBytes([]nileWirePoint{{4, head4.ID[:]}, {5, p5.ID[:]}}, 0))
	wantNileViewError(t, err, p2p.NileMissingHistory, p2p.NileInspectLocalView)
	wantNileTailInventoryReads(t, v.reads[offset:], 3, v.local.Revision, true)
	if p := c.Poll(); out != (p2p.NileSessionMessages{}) || p.Stage != p2p.NileSourcePaused ||
		p.Last.Kind != p2p.NileStopLocal || p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("a cached summary ID substituted for an unreadable tail: %+v, %+v", out, p)
	}
	t.Logf("summary included 3/%x at revision=%d; exact head=4/%x, fresh reads=%v; missing row stopped before FETCH",
		top.ID, v.local.Revision, head4.ID, v.reads[offset:])
}

func TestNileGuardedTailInventoryPreservesOriginalDecisions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason p2p.NileSyncReason
		action p2p.NileAdmissionAction
		kind   p2p.NileSourceStop
	}{
		{"p20_listed_anchor_conflict", p2p.NileSyncBadInventory, p2p.NileSelectAnotherPeer, p2p.NileStopSourceRejected},
		{"p31_inventory_end_below_hello_solid", p2p.NileSyncInventorySamplesInconsistent, p2p.NileSelectAnotherPeer, p2p.NileStopSourceUnsuitable},
		{"earlier_anchor", p2p.NileHistoryGuardAnchor, p2p.NileVerifyAncestor, p2p.NileStopLocal},
		{"bad_remaining_shape", p2p.NileSyncBadInventory, p2p.NileSelectAnotherPeer, p2p.NileStopSourceRejected},
		{"anchor_without_successor", p2p.NileSyncNoProgress, p2p.NileSelectAnotherPeer, p2p.NileStopSourceUnsuitable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newNileTailInventoryFixture(t, true, 5)
			c, f, local := x.coord, x.f, x.current.local
			a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
			_, next := nileConsumerNextBlock(t, f.ids)
			peer := nileTailInventoryPeer(t, x, 2, next)
			ids := []nileWirePoint{{3, f.ids[3][:]}, {4, next.ID[:]}}
			var remaining int64
			switch tc.name {
			case "p20_listed_anchor_conflict":
				peer = nileTailInventoryPeer(t, x, 3, next)
				peer.SolidBlockId.Hash[31] ^= 1
			case "p31_inventory_end_below_hello_solid":
				peer.SolidBlockId, peer.HeadBlockId = syntheticNileHelloID(5), syntheticNileHelloID(5)
			case "earlier_anchor":
				ids = append([]nileWirePoint{{1, f.ids[1][:]}, {2, f.ids[2][:]}}, ids...)
			case "bad_remaining_shape":
				remaining = 1
			case "anchor_without_successor":
				ids = ids[:1]
			}
			beginNileTailInventory(t, x, a, peer, false, []p2p.NileChainPoint{local.Solid, local.Head})
			// A missing tail row cannot mask decisions which should
			// have been made before the optional guarded tail check.
			delete(x.current.history, 2)
			assertNileTransitionViewUnchanged(t, x.current)
			offset := len(x.current.reads)
			out, err := c.ReceiveWithKeepalive(a, nileInventoryBytes(ids, remaining))
			wantNileSyncError(t, err, tc.reason, tc.action)
			p := c.Poll()
			if out != (p2p.NileSessionMessages{}) || p.Last.Kind != tc.kind || p.Last.Source != a ||
				p.Last.Stage != p2p.NileSourceInventory || p.Progress != (p2p.NileFetchProgress{}) ||
				(p.Choice == nil) != (tc.kind == p2p.NileStopLocal) {
				t.Fatalf("guarded tail check replaced the original decision: %+v, %+v", out, p)
			}
			wantNileTailInventoryReads(t, x.current.reads[offset:], 2, local.Revision, false)
			t.Logf("%s source=%+v reply_anchor=%d next_class=%s next_action=%s reads=%v fetches=0",
				tc.name, a, ids[0].number, p.Last.Kind, tc.action, x.current.reads[offset:])
		})
	}
}
