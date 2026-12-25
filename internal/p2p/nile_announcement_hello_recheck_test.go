package p2p_test

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func startNileLimitedHelloWindow(t *testing.T, x *sourceFixture, wait time.Duration) time.Time {
	t.Helper()
	src := x.attach(t, x.choose(t, "fixture-A"), 9).Source
	m := wantNileHeadMatch(t, x, src, nileAnnouncerHello(t, x.current.local.Head.Number))
	due := x.f.now.Add(wait)
	if err := x.coord.StartAnnouncementsFromHeadMatch(*m, wait); err != nil {
		t.Fatal(err)
	}
	if out := x.coord.Poll(); out.Stage != p2p.NileSourceAnnouncements || !out.Until.Equal(due) || out.Choice != nil {
		t.Fatalf("limited handover lost its initial observation deadline: %+v", out)
	}
	return due
}

func wantNileAheadHelloRecheck(t *testing.T, x *sourceFixture, out p2p.NileSessionMessages, err error,
	src p2p.NileSyncSource, head p2p.NileChainPoint) p2p.NileSourceReport {
	t.Helper()
	wantNileAnnouncementHistory(t, x, out.NileSourceMessages, err, src, head, p2p.NileAnnouncementHelloAhead)
	r := x.coord.Poll()
	if !r.Until.IsZero() || r.Last.Stage != p2p.NileSourceAnnouncements || out.Pong != nil || out.Departure != nil {
		t.Fatalf("leading HELLO did not leave a local-only history stop: %+v, %+v", out, r)
	}
	return r
}

func TestNileLimitedHelloAdvancedSixCases(t *testing.T) {
	for _, mode := range []string{"equal", "new_2", "new_3", "after_included", "other_fetch", "standalone"} {
		t.Run(mode, func(t *testing.T) {
			const wait = time.Minute
			var x *sourceFixture
			var due time.Time
			if mode == "after_included" {
				previous := newNileFollowUpFixture(t)
				x = previous.sourceFixture
				h := handoffNileContinuationBlock(t, x, previous.a, 2)
				verifyNileContinuationBlock(t, x, h, 42)
				due = startNileIdleRecheck(t, x, wait)
			} else {
				x = newNileGuardedHistoryFixture(t, 1)
				assertNileTransitionViewUnchanged(t, x.current)
				if mode == "standalone" {
					due = startNileIdleRecheck(t, x, wait)
				} else {
					due = startNileLimitedHelloWindow(t, x, wait)
				}
			}
			c, f := x.coord, x.f
			src := p2p.NileSyncSource{Peer: "fixture-A", Connection: 37}
			hello := attachNileAnnouncer(t, x, src)
			if mode == "equal" {
				admitNileAnnouncer(t, x, src)
				req := fetchNileAnnouncement(t, x, src, nileAnnouncementWire(1, f.ids[2][:]), f.ids[2])
				t.Logf("equal head, #2 request=%+v revision=%d deadline=%s",
					req.Source, req.ViewRevision, req.Deadline.UTC())
				return
			}
			var req *p2p.NileFetchRequest
			if mode == "other_fetch" {
				admitNileAnnouncer(t, x, src)
				req = fetchNileAnnouncement(t, x, src, nileAnnouncementWire(1, f.ids[2][:]), f.ids[2])
				src = p2p.NileSyncSource{Peer: "fixture-B", Connection: 39}
				hello = attachNileAnnouncer(t, x, src)
			}
			local := x.current.local
			height := local.Head.Number + 1
			if mode == "new_3" {
				height = 3
			}
			out, err := c.ReceiveWithKeepalive(src, nileAnnouncerHello(t, height))
			p := c.Poll()
			t.Logf("%s local=%s source=%+v peer_head=%d/%x hello_due=%s idle_due=%s stage=%s wait=%v last=%s history=%t error=%v",
				mode, nileViewSummary(local), src, height, f.ids[height], hello.Deadline.UTC(), due.UTC(),
				p.Stage, p.Until.Sub(f.now), p.Last.Kind, out.History != nil, err)
			if p.Choice != nil || out.Fetch != nil || out.Summary != nil || out.Pong != nil || out.Departure != nil {
				t.Fatalf("peer HELLO automatically started work: %+v, %+v", out, p)
			}
			switch mode {
			case "other_fetch":
				wantNileSyncError(t, err, p2p.NileAnnouncementUnaligned, p2p.NileVerifyAncestor)
				if p.Stage != p2p.NileSourceBlocks || p.Source != req.Source || !p.Until.Equal(req.Deadline) ||
					p.Progress != (p2p.NileFetchProgress{Requested: 1}) || out.History != nil || p.Last.Kind != p2p.NileStopSourceRejected {
					t.Fatalf("advancing but unaligned source interrupted an admitted fetch: %+v, %+v", out, p)
				}
			case "standalone":
				wantNileSyncError(t, err, p2p.NileAnnouncementUnaligned, p2p.NileVerifyAncestor)
				if p.Stage != p2p.NileSourceAnnouncements || !p.Until.Equal(due) || out.History != nil ||
					p.Last.Kind != p2p.NileStopSourceRejected || p.Progress != (p2p.NileFetchProgress{}) {
					t.Fatalf("standalone idle behavior changed: %+v, %+v", out, p)
				}
			default:
				if p.Stage != p2p.NileSourcePaused || p.Last.Kind == p2p.NileStopSourceRejected || out.History == nil || err != nil {
					t.Fatalf("first compatible ahead HELLO should immediately suggest history instead of waiting: %+v, %+v", out, p)
				}
				wantNileAheadHelloRecheck(t, x, out, err, src, p2p.NileChainPoint{Number: height, ID: f.ids[height]})
			}
		})
	}
}

func TestNileLimitedHelloAdvancedCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name string
		view p2p.NileAdmissionReason
		sync p2p.NileSyncReason
		next p2p.NileAdmissionAction
	}{
		{"same_height_fork", "", p2p.NileAnnouncementUnaligned, p2p.NileVerifyAncestor},
		{"behind", "", p2p.NileAnnouncementUnaligned, p2p.NileVerifyAncestor},
		{"wrong_network", p2p.NileInvalidHello, "", p2p.NileSelectAnotherPeer},
		{"wrong_genesis", p2p.NileInvalidHello, "", p2p.NileSelectAnotherPeer},
		{"missing_retained_anchor", p2p.NilePeerCannotBridge, "", p2p.NileSelectAnotherPeer},
		{"height_limit", "", p2p.NileSyncHeightLimit, p2p.NileSelectAnotherPeer},
		{"solid_conflict", p2p.NileSolidConflict, "", p2p.NileSelectAnotherPeer},
		{"higher_solid_conflict", p2p.NileSolidConflict, "", p2p.NileSelectAnotherPeer},
		{"solid_not_comparable", "", p2p.NileAnnouncementUnaligned, p2p.NileVerifyAncestor},
		{"missing_local_solid_row", p2p.NileMissingHistory, "", p2p.NileInspectLocalView},
		{"matching_higher_solid", "", "", p2p.NileVerifyAncestor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := int64(2)
			if tc.name == "missing_local_solid_row" {
				head = 3
			}
			x := newNileGuardedHistoryFixture(t, head)
			c, f := x.coord, x.f
			peer := nileTransitionPeer(t, x, 1, 3)
			switch tc.name {
			case "same_height_fork":
				peer = nileTransitionPeer(t, x, 1, 2)
				peer.HeadBlockId.Hash[31] ^= 1
			case "behind":
				peer = nileTransitionPeer(t, x, 1, 1)
			case "wrong_network":
				peer.Version++
			case "wrong_genesis":
				peer.GenesisBlockId.Hash[31] ^= 1
			case "missing_retained_anchor":
				peer.LowestBlockNum = 3
			case "height_limit":
				peer.HeadBlockId.Number = 5
				binary.BigEndian.PutUint64(peer.HeadBlockId.Hash, 5)
			case "solid_conflict":
				peer.SolidBlockId.Hash[31] ^= 1
			case "higher_solid_conflict":
				peer = nileTransitionPeer(t, x, 2, 3)
				peer.SolidBlockId.Hash[31] ^= 1
			case "solid_not_comparable":
				peer = nileTransitionPeer(t, x, 3, 3)
			case "missing_local_solid_row":
				peer = nileTransitionPeer(t, x, 2, 3)
				_, point := nileConsumerNextBlock(t, f.ids)
				peer.HeadBlockId.Number, peer.HeadBlockId.Hash = point.Number, point.ID[:]
				delete(x.current.history, 2) // boundary rows and bodies remain available
			case "matching_higher_solid":
				peer = nileTransitionPeer(t, x, 2, 3)
			}
			assertNileTransitionViewUnchanged(t, x.current)
			due := startNileLimitedHelloWindow(t, x, time.Minute)
			src := p2p.NileSyncSource{Peer: "fixture-A", Connection: 37}
			attachNileAnnouncer(t, x, src)
			out, err := c.ReceiveWithKeepalive(src, helloBytes(t, peer))
			p := c.Poll()
			if tc.name == "matching_higher_solid" {
				wantNileAheadHelloRecheck(t, x, out, err, src, p2p.NileChainPoint{Number: 3, ID: f.ids[3]})
			} else {
				kind, stage, until := p2p.NileStopSourceRejected, p2p.NileSourceAnnouncements, due
				if tc.view != "" {
					wantNileViewError(t, err, tc.view, tc.next)
					if tc.next == p2p.NileInspectLocalView {
						kind, stage, until = p2p.NileStopLocal, p2p.NileSourcePaused, time.Time{}
					}
				} else {
					wantNileSyncError(t, err, tc.sync, tc.next)
				}
				if out != (p2p.NileSessionMessages{}) || p.Last.Kind != kind || p.Stage != stage || p.Last.Source != src ||
					!p.Until.Equal(until) || p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) {
					t.Fatalf("unusable peer claim was treated as normal advancement: %+v, %+v", out, p)
				}
			}
			t.Logf("%s local=%s peer=%+v head=%d/%x solid=%d/%x lowest=%d status=%s until=%s cause=%s next=%s history=%t",
				tc.name, nileViewSummary(x.current.local), src, peer.HeadBlockId.Number, peer.HeadBlockId.Hash,
				peer.SolidBlockId.Number, peer.SolidBlockId.Hash, peer.LowestBlockNum, p.Stage, p.Until.UTC(), p.Last.Kind, tc.next, out.History != nil)
		})
	}
}

func TestNileLimitedHelloAdvancedDeadlinesAndView(t *testing.T) {
	for _, mode := range []string{"before_hello_deadline", "at_hello_deadline", "during_hello_check",
		"at_idle_deadline", "during_idle_check", "stale_before", "stale_during"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileGuardedHistoryFixture(t, 2)
			c, f := x.coord, x.f
			assertNileTransitionViewUnchanged(t, x.current)
			wait := time.Minute
			if mode == "at_idle_deadline" || mode == "during_idle_check" {
				wait = x.opts.Sync.Timeout / 2
			}
			idleDue := startNileLimitedHelloWindow(t, x, wait)
			src := p2p.NileSyncSource{Peer: "fixture-A", Connection: 37}
			hello := attachNileAnnouncer(t, x, src)
			proofChecks := 0
			switch mode {
			case "before_hello_deadline":
				f.now = hello.Deadline.Add(-time.Nanosecond)
			case "at_hello_deadline":
				f.now = hello.Deadline
			case "at_idle_deadline":
				f.now = idleDue
			case "stale_before":
				x.current.current++
			default:
				x.current.beforeCheck = func() {
					proofChecks++
					if proofChecks != 2 {
						return // advance at the check that would publish the result
					}
					switch mode {
					case "stale_during":
						x.current.current++
					case "during_hello_check":
						f.now = hello.Deadline
					case "during_idle_check":
						f.now = idleDue
					}
				}
			}
			out, err := c.ReceiveWithKeepalive(src, nileAnnouncerHello(t, 3))
			p := c.Poll()
			if mode == "before_hello_deadline" {
				wantNileAheadHelloRecheck(t, x, out, err, src, p2p.NileChainPoint{Number: 3, ID: f.ids[3]})
			} else {
				if out != (p2p.NileSessionMessages{}) || p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) {
					t.Fatalf("expired or stale HELLO published work: %+v, %+v", out, p)
				}
				switch mode {
				case "stale_before", "stale_during":
					wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
					if p.Stage != p2p.NileSourcePaused || !p.Until.IsZero() || p.Last.Kind != p2p.NileStopLocal ||
						p.Last.Source != (p2p.NileSyncSource{}) {
						t.Fatalf("stale local view was attributed to the peer: %+v", p)
					}
				case "at_idle_deadline", "during_idle_check":
					wantNileSyncError(t, err, p2p.NileAnnouncementIdleDue, p2p.NileIgnoreSyncMessage)
					wantNileIdleRecheck(t, p, x.current.local, idleDue, p2p.NileIdleWaitingHello)
				case "at_hello_deadline":
					wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
					if p.Stage != p2p.NileSourceAnnouncements || !p.Until.Equal(idleDue) ||
						p.Last.Kind != p2p.NileStopSourceTimeout || p.Last.Source != src {
						t.Fatalf("late peer data was not retired under the original timers: %+v", p)
					}
				case "during_hello_check":
					wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
					if p.Stage != p2p.NileSourcePaused || !p.Until.IsZero() || p.Last.Kind != p2p.NileStopLocal {
						t.Fatalf("elapsed processing time was attributed to the peer: %+v", p)
					}
				}
			}
			t.Logf("%s read_revision=%d current_revision=%d proof_checks=%d observed=%s hello_due=%s idle_due=%s stage=%s cause=%s wake=%s history=%t",
				mode, x.current.local.Revision, x.current.current, proofChecks, f.now.UTC(), hello.Deadline.UTC(), idleDue.UTC(), p.Stage, p.Last.Kind, p.Until.UTC(), out.History != nil)
		})
	}
}

func TestNileLimitedHelloAdvancedPreservesOtherWork(t *testing.T) {
	for _, mode := range []string{"pending_hello", "admitted_idle", "admitted_then_left", "buffered", "consumer"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileGuardedHistoryFixture(t, 1)
			c, f := x.coord, x.f
			assertNileTransitionViewUnchanged(t, x.current)
			due := startNileLimitedHelloWindow(t, x, time.Minute)
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 37}
			aHello := attachNileAnnouncer(t, x, a)
			if mode != "pending_hello" {
				admitNileAnnouncer(t, x, a)
			}
			if mode == "admitted_then_left" {
				if err := c.Disconnect(a); err != nil {
					t.Fatal(err)
				}
			}
			b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 39}
			attachNileAnnouncer(t, x, b)
			raw2 := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[2])
			if mode == "buffered" || mode == "consumer" {
				fetchNileAnnouncement(t, x, a, nileAnnouncementWire(1, f.ids[2][:]), f.ids[2])
				if mode == "consumer" {
					takeNileAnnouncementForConsumer(t, x, a, raw2, p2p.NileChainPoint{Number: 2, ID: f.ids[2]})
				} else if out, err := c.Receive(a, raw2); err != nil || out != (p2p.NileSourceMessages{}) {
					t.Fatalf("valid A payload was not held: %+v, %v", out, err)
				}
			}
			before := c.Poll()
			out, err := c.ReceiveWithKeepalive(b, nileAnnouncerHello(t, 2))
			after := c.Poll()
			if out != (p2p.NileSessionMessages{}) || after.Choice != nil || after.Stage != before.Stage || after.Progress != before.Progress {
				t.Fatalf("B's unaligned HELLO preempted another source or work: %+v, %+v -> %+v", out, before, after)
			}
			if mode == "consumer" {
				wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
				if after != before || after.Stage != p2p.NileSourceConsumer {
					t.Fatalf("an unrelated HELLO disturbed the unresolved local handoff: %+v -> %+v", before, after)
				}
				wantNileConsumerBlocked(t, c)
			} else {
				wantNileSyncError(t, err, p2p.NileAnnouncementUnaligned, p2p.NileVerifyAncestor)
				until := due
				switch mode {
				case "pending_hello":
					until = aHello.Deadline
				case "buffered":
					until = before.Until
				}
				if !after.Until.Equal(until) || after.Last.Kind != p2p.NileStopSourceRejected || after.Last.Source != b {
					t.Fatalf("original wait or attribution changed on the protected path: %+v", after)
				}
			}
			handoffs := 0
			switch mode {
			case "pending_hello", "admitted_idle":
				if mode == "pending_hello" {
					admitNileAnnouncer(t, x, a)
				}
				fetchNileAnnouncement(t, x, a, nileAnnouncementWire(1, f.ids[2][:]), f.ids[2])
			case "buffered":
				h, err := c.TakeAnnouncedCandidate(a)
				if err != nil || h == nil || h.Batch == nil || h.Batch.Anchor != x.current.local.Head ||
					len(h.Batch.Blocks) != 1 || h.Batch.Blocks[0].ID != f.ids[2] ||
					after.Progress.BufferedBytes != len(raw2) || c.Poll().Progress.BufferedBytes != 0 {
					t.Fatalf("B's HELLO lost or duplicated A's buffered candidate: %+v, %v", h, err)
				}
				handoffs++
			case "consumer":
				handoffs++ // existing unresolved handoff, no second delivery
			}
			t.Logf("%s local=%s B=%+v stage=%s cause=%s requested=%d buffered=%d until=%s preserved_handoffs=%d no_history_signal=true",
				mode, nileViewSummary(x.current.local), b, after.Stage, after.Last.Kind, after.Progress.Requested,
				after.Progress.BufferedBytes, after.Until.UTC(), handoffs)
		})
	}
}

func TestNileLimitedHelloAdvancedExplicitHistory(t *testing.T) {
	prior := newNileFollowUpFixture(t)
	x := prior.sourceFixture
	c, f := x.coord, x.f
	h2 := handoffNileContinuationBlock(t, x, prior.a, 2)
	verifyNileContinuationBlock(t, x, h2, 42)
	startNileIdleRecheck(t, x, time.Minute)
	b := p2p.NileSyncSource{Peer: prior.b.Peer, Connection: 37}
	attachNileAnnouncer(t, x, b)

	// A HELLO can only report a prospective head. The fresh history
	// exchange chooses its own canonical anchor and checked inventory.
	claim := nileTransitionPeer(t, x, 1, 3)
	claim.HeadBlockId.Hash[31] ^= 1
	proposed := p2p.NileChainPoint{Number: 3, ID: [32]byte(claim.HeadBlockId.Hash)}
	wire := helloBytes(t, claim)
	out, err := c.ReceiveWithKeepalive(b, wire)
	stop := wantNileAheadHelloRecheck(t, x, out, err, b, proposed)
	wantNileKeepaliveRejected(t, c, b, wire, p2p.NileSyncWrongSource)
	wantNileKeepaliveRejected(t, c, b, nileAnnouncementWire(1, proposed.ID[:]), p2p.NileSyncWrongSource)
	f.now = f.now.Add(time.Hour)
	if again := c.Poll(); again != stop {
		t.Fatalf("poll or a retired packet replayed the local recovery: %+v", again)
	}

	c.Resume()
	choice := x.choose(t, b.Peer)
	old, err := c.Attach(choice, b, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
	if old != nil {
		t.Fatalf("history reused the retired live connection: %+v", old)
	}
	source := x.attach(t, choice, 51).Source
	wantNileKeepaliveRejected(t, c, b, wire, p2p.NileSyncWrongSource)
	req := bufferNileHistoryGuardFixture(t, x, source, 2, 3)
	ready := c.Poll()
	h3 := takeNileGuardedHistoryFixture(t, x, source, 3, 3)
	observed, err := c.ReportGuardedHistoryResult(h3.Receipt, p2p.NileHistoryReportedCommitted)
	if err != nil || observed.Status != p2p.NileHistoryNeedsRecheck || x.current.local.Head.Number != 2 {
		t.Fatalf("claimed head or unverified local report advanced history: %+v, %v", observed, err)
	}
	wantNileGuardPending(t, c, source)
	t.Logf("retired=%+v advertised=3/%x stop=%s anchor=%s fresh=%+v rev=%d history_requests=1 exact=3/%x history_handoffs=1 buffered=%d→0 proof=%s",
		b, proposed.ID, stop.Last.Kind, nileViewSummary(x.current.local), req.Source, h3.Batch.ViewRevision, h3.Batch.Blocks[0].ID,
		ready.Progress.BufferedBytes, observed.Status)
}
