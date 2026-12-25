package p2p_test

import (
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func wantNileDeferredHelloStop(t *testing.T, x *sourceFixture, report p2p.NileSourceReport,
	lost, hintSource p2p.NileSyncSource, claimed p2p.NileChainPoint, kind p2p.NileSourceStop) {
	t.Helper()
	var d p2p.NileDeferredHelloRecheck
	want := p2p.NileAnnouncementRecovery{Source: hintSource, ViewRevision: x.current.local.Revision,
		LocalHead: x.current.local.Head, Announced: claimed, Reason: p2p.NileAnnouncementHelloAhead}
	if report.Stage != p2p.NileSourcePaused || report.Choice != nil || !report.Until.IsZero() || report.Progress != (p2p.NileFetchProgress{}) ||
		report.Last.Kind != kind || report.Last.Source != lost || report.Last.Stage != p2p.NileSourceAnnouncements ||
		!errors.As(report.Last.Err, &d) || d.Hint != want || !d.ObservedAt.Equal(x.f.now) || d.Next != p2p.NileVerifyAncestor {
		t.Fatalf("wanted local recheck with distinct loss and claimed head: report=%+v diagnostic=%+v want=%+v", report, d, want)
	}
	if kind == p2p.NileStopSourceTimeout {
		wantNileSyncError(t, report.Last.Err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
	}
	t.Logf("stop at=%s lost=%+v cause=%s local=%s retired_hint_source=%+v claim=%d/%x next=%s no_progress=true",
		d.ObservedAt.UTC(), lost, kind, nileViewSummary(x.current.local), d.Hint.Source, d.Hint.Announced.Number, d.Hint.Announced.ID, d.Next)
}

func wantNileParallelAheadRejection(t *testing.T, c *p2p.NileSourceCoordinator, b p2p.NileSyncSource, wire []byte) {
	t.Helper()
	out, err := c.ReceiveWithKeepalive(b, wire)
	wantNileSyncError(t, err, p2p.NileAnnouncementUnaligned, p2p.NileVerifyAncestor)
	if out != (p2p.NileSessionMessages{}) {
		t.Fatalf("the parallel HELLO emitted work or a mode change: %+v", out)
	}
}

func TestNileDeferredAheadHelloSixCases(t *testing.T) {
	for _, mode := range []string{"A_admitted", "A_expired", "A_dropped", "B_wrong_network", "B_behind", "standalone"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileGuardedHistoryFixture(t, 2)
			c, f, local := x.coord, x.f, x.current.local
			assertNileTransitionViewUnchanged(t, x.current)
			var idle time.Time
			if mode == "standalone" {
				idle = startNileIdleRecheck(t, x, time.Minute)
			} else {
				idle = startNileLimitedHelloWindow(t, x, time.Minute)
			}
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 37}
			b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 39}
			helloA := attachNileAnnouncer(t, x, a)
			attachNileAnnouncer(t, x, b)
			peer := nileTransitionPeer(t, x, 1, 3)
			switch mode {
			case "B_wrong_network":
				peer.Version++
			case "B_behind":
				peer = nileTransitionPeer(t, x, 1, 1)
			}
			out, err := c.ReceiveWithKeepalive(b, helloBytes(t, peer))
			if mode == "B_wrong_network" {
				wantNileViewError(t, err, p2p.NileInvalidHello, p2p.NileSelectAnotherPeer)
			} else {
				wantNileSyncError(t, err, p2p.NileAnnouncementUnaligned, p2p.NileVerifyAncestor)
			}
			first := c.Poll()
			if out != (p2p.NileSessionMessages{}) || first.Stage != p2p.NileSourceAnnouncements ||
				first.Last.Kind != p2p.NileStopSourceRejected || first.Last.Source != b ||
				first.Choice != nil || !first.Until.Equal(helloA.Deadline) || first.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("B changed A's pending HELLO or started work: %+v, %+v", out, first)
			}
			switch mode {
			case "A_admitted":
				admitNileAnnouncer(t, x, a)
				req := fetchNileAnnouncement(t, x, a, nileAnnouncementWire(1, f.ids[3][:]), f.ids[3])
				t.Logf("A admitted unchanged: local=%s A=%+v requested=3/%x deadline=%s", nileViewSummary(local), a, f.ids[3], req.Deadline.UTC())
				return
			case "A_dropped":
				if err := c.Disconnect(a); err != nil {
					t.Fatal(err)
				}
			default:
				f.now = helloA.Deadline.Add(-time.Nanosecond)
				if p := c.Poll(); p != first {
					t.Fatalf("the other HELLO lost its original deadline before expiry: %+v -> %+v", first, p)
				}
				f.now = helloA.Deadline
			}
			got := c.Poll()
			t.Logf("%s local=%s B=%+v claim=%d/%x A=%+v A_due=%s idle_due=%s time_to_idle=%s first=%s final=%s last=%s next_wake=%s",
				mode, nileViewSummary(local), b, peer.HeadBlockId.Number, peer.HeadBlockId.Hash, a, helloA.Deadline.UTC(), idle.UTC(),
				idle.Sub(f.now), first.Last.Kind, got.Stage, got.Last.Kind, got.Until.UTC())
			if got.Choice != nil || got.Progress != (p2p.NileFetchProgress{}) || x.current.local != local {
				t.Fatalf("dropping the last source issued work or advanced local progress: %+v", got)
			}
			switch mode {
			case "A_expired", "A_dropped":
				if got.Stage != p2p.NileSourcePaused || !got.Until.IsZero() {
					t.Fatalf("no source left; expected immediate local history recheck instead of waiting out idle: %+v", got)
				}
				loss := p2p.NileStopSourceTimeout
				if mode == "A_dropped" {
					loss = p2p.NileStopSourceDisconnected
				}
				wantNileDeferredHelloStop(t, x, got, a, b, p2p.NileChainPoint{Number: 3, ID: f.ids[3]}, loss)
			default:
				if got.Stage != p2p.NileSourceAnnouncements || !got.Until.Equal(idle) ||
					got.Last.Kind != p2p.NileStopSourceTimeout || got.Last.Source != a {
					t.Fatalf("an ineligible hint changed the original idle wait: %+v", got)
				}
			}
		})
	}
}

func newNileDeferredContinuation(t *testing.T) *sourceFixture {
	t.Helper()
	old := newNileFollowUpFixture(t)
	x := old.sourceFixture
	h := handoffNileContinuationBlock(t, x, old.a, 2)
	verifyNileContinuationBlock(t, x, h, 42)
	return x
}

func TestNileDeferredAheadHelloIneligibleClaims(t *testing.T) {
	for _, mode := range []string{"B_already_expired", "B_expires_while_checked", "B_solid_uncomparable",
		"B_solid_conflict", "B_tail_solid_conflict", "B_height_ceiling", "B_cannot_bridge"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileDeferredContinuation(t)
			c, f := x.coord, x.f
			idle := startNileIdleRecheck(t, x, time.Minute)
			b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 37}
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 39}
			helloB := attachNileAnnouncer(t, x, b)
			f.now = f.now.Add(x.opts.Sync.Timeout / 4)
			helloA := attachNileAnnouncer(t, x, a)
			higher := nileTransitionPeer(t, x, 1, 3)
			checks := 0
			kind := p2p.NileStopSourceRejected
			switch mode {
			case "B_already_expired":
				f.now = helloB.Deadline
				kind = p2p.NileStopSourceTimeout
			case "B_expires_while_checked":
				x.current.beforeCheck = func() {
					checks++
					if checks == 3 { // optional corroboration, after ordinary rejection and revision check
						f.now = helloB.Deadline
					}
				}
			case "B_solid_uncomparable":
				higher = nileTransitionPeer(t, x, 3, 3)
			case "B_solid_conflict":
				higher.SolidBlockId.Hash[31] ^= 1
			case "B_tail_solid_conflict":
				higher = nileTransitionPeer(t, x, 2, 3)
				higher.SolidBlockId.Hash[31] ^= 1
			case "B_height_ceiling":
				higher.HeadBlockId.Number = 5
				binary.BigEndian.PutUint64(higher.HeadBlockId.Hash, 5)
			case "B_cannot_bridge":
				higher.LowestBlockNum = 3
			}
			out, err := c.ReceiveWithKeepalive(b, helloBytes(t, higher))
			switch mode {
			case "B_already_expired":
				wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
			case "B_cannot_bridge":
				wantNileViewError(t, err, p2p.NilePeerCannotBridge, p2p.NileSelectAnotherPeer)
			case "B_solid_conflict":
				wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileSelectAnotherPeer)
			default:
				wantNileSyncError(t, err, p2p.NileAnnouncementUnaligned, p2p.NileVerifyAncestor)
			}
			if mode == "B_expires_while_checked" && !f.now.Equal(helloB.Deadline) {
				t.Fatal("clock did not cross B's deadline inside corroboration")
			}
			before := c.Poll()
			if out != (p2p.NileSessionMessages{}) || before.Last.Kind != kind || before.Last.Source != b ||
				before.Stage != p2p.NileSourceAnnouncements || !before.Until.Equal(helloA.Deadline) ||
				before.Choice != nil || before.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("B was not retired with its original classification while A waited: %+v, %+v", out, before)
			}
			f.now = helloA.Deadline
			after := c.Poll()
			var hint p2p.NileDeferredHelloRecheck
			if after.Stage != p2p.NileSourceAnnouncements || after.Last.Kind != p2p.NileStopSourceTimeout || after.Last.Source != a ||
				!after.Until.Equal(idle) || errors.As(after.Last.Err, &hint) || after.Choice != nil {
				t.Fatalf("invalid or late claim escaped into a history hint: %+v", after)
			}
			t.Logf("%s B=%+v head=%d/%x solid=%d/%x B_due=%s A_due=%s cause=%s A_still_waited=true final=%s original_idle_due=%s hint=false",
				mode, b, higher.HeadBlockId.Number, higher.HeadBlockId.Hash, higher.SolidBlockId.Number, higher.SolidBlockId.Hash,
				helloB.Deadline.UTC(), helloA.Deadline.UTC(), before.Last.Kind, after.Stage, after.Until.UTC())
		})
	}
}

func TestNileDeferredAheadHelloWaitsForAllPendingLosses(t *testing.T) {
	for _, mode := range []string{"third_hello_timeout", "third_hello_rejected", "cancel_only", "cancel_then_loss",
		"idle_first", "view_changed", "new_hint_generation"} {
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			x.opts.Sync.MaxHeight = 4
			c, err := p2p.NewNileGuardedHistoryCoordinator([]string{"fixture-A", "fixture-B", "fixture-C"}, x.opts,
				func() time.Time { return x.f.now }, func() (p2p.NileHelloChainView, error) { return x.current, nil })
			if err != nil {
				t.Fatal(err)
			}
			x.coord = c
			assertNileTransitionViewUnchanged(t, x.current)
			wait := time.Minute
			if mode == "idle_first" {
				wait = x.opts.Sync.Timeout / 2
			}
			idle := startNileLimitedHelloWindow(t, x, wait)
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 37}
			b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 39}
			third := p2p.NileSyncSource{Peer: "fixture-C", Connection: 41}
			helloA := attachNileAnnouncer(t, x, a)
			attachNileAnnouncer(t, x, b)
			var other *p2p.NileLocalHello
			if mode == "third_hello_timeout" || mode == "third_hello_rejected" || mode == "cancel_then_loss" {
				other = attachNileAnnouncer(t, x, third)
			}
			raw := nileAnnouncerHello(t, 3)
			wantNileParallelAheadRejection(t, c, b, raw)
			if pre := c.Poll(); pre.Stage != p2p.NileSourceAnnouncements || pre.Last.Source != b ||
				pre.Last.Kind != p2p.NileStopSourceRejected || pre.Choice != nil || pre.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("recording only a hint displaced parallel admission: %+v", pre)
			}

			lost, kind := a, p2p.NileStopSourceDisconnected
			switch mode {
			case "cancel_only", "cancel_then_loss":
				if err := c.Cancel(a); err != nil {
					t.Fatal(err)
				}
				kind = p2p.NileStopCancelled
				if mode == "cancel_then_loss" {
					lost, kind = third, p2p.NileStopSourceDisconnected
					if err := c.Disconnect(third); err != nil {
						t.Fatal(err)
					}
				}
			case "idle_first":
				if !idle.Before(helloA.Deadline) {
					t.Fatalf("fixture must reach idle expiry before A's HELLO deadline: %s, %s", idle, helloA.Deadline)
				}
				x.f.now = idle
				if err := c.Disconnect(a); err != nil {
					t.Fatal(err)
				}
			case "view_changed":
				x.current.current++
				if err := c.Disconnect(a); err != nil {
					t.Fatal(err)
				}
			case "new_hint_generation":
				newB := p2p.NileSyncSource{Peer: b.Peer, Connection: 47}
				helloB2 := attachNileAnnouncer(t, x, newB)
				wantNileKeepaliveRejected(t, c, b, raw, p2p.NileSyncWrongSource)
				if err := c.Disconnect(a); err != nil {
					t.Fatal(err)
				}
				if p := c.Poll(); p.Stage != p2p.NileSourceAnnouncements || p.Choice != nil || !p.Until.Equal(helloB2.Deadline) {
					t.Fatalf("new B generation was preempted by the retired incarnation's hint: %+v", p)
				}
				if err := c.Disconnect(newB); err != nil {
					t.Fatal(err)
				}
				lost = newB
			default:
				if err := c.Disconnect(a); err != nil {
					t.Fatal(err)
				}
				if p := c.Poll(); p.Stage != p2p.NileSourceAnnouncements || p.Choice != nil || p.Last.Source != a ||
					p.Last.Kind != p2p.NileStopSourceDisconnected || !p.Until.Equal(other.Deadline) {
					t.Fatalf("the third HELLO was preempted: %+v", p)
				}
				lost = third
				if mode == "third_hello_timeout" {
					x.f.now = other.Deadline
					kind = p2p.NileStopSourceTimeout
				} else {
					wantNileParallelAheadRejection(t, c, third, nileAnnouncerHello(t, 1))
					kind = p2p.NileStopSourceRejected
				}
			}
			r := c.Poll()
			if mode == "third_hello_timeout" {
				wantNileDeferredHelloStop(t, x, r, lost, b, p2p.NileChainPoint{Number: 3, ID: x.f.ids[3]}, kind)
				return
			}
			var hint p2p.NileDeferredHelloRecheck
			if r.Choice != nil || r.Progress != (p2p.NileFetchProgress{}) || errors.As(r.Last.Err, &hint) {
				t.Fatalf("called for history without valid evidence or all required losses: %+v", r)
			}
			switch mode {
			case "idle_first":
				wantNileIdleRecheck(t, r, x.current.local, idle, p2p.NileIdleAllRetired)
			case "view_changed":
				wantNileViewError(t, r.Last.Err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
				if r.Stage != p2p.NileSourcePaused || r.Last.Kind != p2p.NileStopLocal ||
					r.Last.Source != (p2p.NileSyncSource{}) || !r.Until.IsZero() {
					t.Fatalf("old view was reused or its failure attributed to a peer: %+v", r)
				}
			default:
				if r.Stage != p2p.NileSourceAnnouncements || !r.Until.Equal(idle) || r.Last.Kind != kind || r.Last.Source != lost {
					t.Fatalf("non-qualifying outcome did not preserve original wait/attribution: %+v", r)
				}
			}
			t.Logf("%s local=%s last=%s source=%+v until=%s stage=%s hint=false",
				mode, nileViewSummary(x.current.local), r.Last.Kind, r.Last.Source, r.Until.UTC(), r.Stage)
		})
	}
}

func TestNileDeferredAheadHelloPreservesAdmittedWork(t *testing.T) {
	for _, mode := range []string{"A_admitted_then_left", "fetch", "buffered", "await_consumer"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileGuardedHistoryFixture(t, 2)
			c, f := x.coord, x.f
			assertNileTransitionViewUnchanged(t, x.current)
			idle := startNileLimitedHelloWindow(t, x, time.Minute)
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 37}
			b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 39}
			attachNileAnnouncer(t, x, a)
			attachNileAnnouncer(t, x, b)
			higher := nileAnnouncerHello(t, 3)
			wantNileParallelAheadRejection(t, c, b, higher)
			admitNileAnnouncer(t, x, a)
			if mode == "A_admitted_then_left" {
				if err := c.Disconnect(a); err != nil {
					t.Fatal(err)
				}
				var hint p2p.NileDeferredHelloRecheck
				p := c.Poll()
				if p.Stage != p2p.NileSourceAnnouncements || p.Choice != nil || !p.Until.Equal(idle) ||
					p.Last.Kind != p2p.NileStopSourceDisconnected || p.Last.Source != a || errors.As(p.Last.Err, &hint) {
					t.Fatalf("a former first-HELLO observation survived A's successful admission: %+v", p)
				}
				t.Logf("admitted then left: source=%+v original_idle=%s cause=%s recheck_hint=false", a, idle.UTC(), p.Last.Kind)
				return
			}

			b.Connection = 47
			attachNileAnnouncer(t, x, b)
			req := fetchNileAnnouncement(t, x, a, nileAnnouncementWire(1, f.ids[3][:]), f.ids[3])
			raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
			var localDecision p2p.NileAnnouncementResolution
			if mode == "buffered" {
				if out, err := c.ReceiveWithKeepalive(a, raw); err != nil || out != (p2p.NileSessionMessages{}) {
					t.Fatalf("candidate could not be buffered: %+v, %v", out, err)
				}
			} else if mode == "await_consumer" {
				takeNileAnnouncementForConsumer(t, x, a, raw, p2p.NileChainPoint{Number: 3, ID: f.ids[3]})
				var ok bool
				localDecision, ok = c.AnnouncementHandoffStatus()
				if !ok || localDecision.Status != p2p.NileAnnouncementWaitingResult {
					t.Fatalf("expected an unresolved live decision: %+v", localDecision)
				}
			}
			before := c.Poll()
			out, err := c.ReceiveWithKeepalive(b, higher)
			if mode == "await_consumer" {
				wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			} else {
				wantNileSyncError(t, err, p2p.NileAnnouncementUnaligned, p2p.NileVerifyAncestor)
			}
			after := c.Poll()
			if out != (p2p.NileSessionMessages{}) || after.Stage != before.Stage || after.Source != a || after.Choice != nil ||
				after.Progress != before.Progress || !after.Until.Equal(before.Until) {
				t.Fatalf("an unaligned HELLO disturbed existing work: %+v %+v -> %+v", out, before, after)
			}
			switch mode {
			case "fetch":
				if after.Stage != p2p.NileSourceBlocks || !after.Until.Equal(req.Deadline) || after.Progress.Requested != 1 {
					t.Fatalf("in-flight request was not preserved: %+v", after)
				}
			case "buffered":
				h, err := c.TakeAnnouncedCandidate(a)
				if err != nil || h == nil || h.Batch == nil || len(h.Batch.Blocks) != 1 || h.Batch.Blocks[0].ID != f.ids[3] ||
					after.Progress.BufferedBytes != len(raw) || c.Poll().Progress.BufferedBytes != 0 {
					t.Fatalf("validated buffered body no longer handed off once: %+v, %v", h, err)
				}
			case "await_consumer":
				if got, ok := c.AnnouncementHandoffStatus(); after != before || !ok || got != localDecision {
					t.Fatalf("the unresolved decision was replaced: %+v, %t", got, ok)
				}
				wantNileConsumerBlocked(t, c)
			}
			t.Logf("%s A=%+v other_HELLO=%+v stage=%s deadline=%s requested=%d held=%d no_mode_switch=true",
				mode, a, b, after.Stage, after.Until.UTC(), after.Progress.Requested, after.Progress.BufferedBytes)
		})
	}
}

func TestNileDeferredAheadHelloResumesThroughFreshHistory(t *testing.T) {
	x := newNileDeferredContinuation(t)
	c, f := x.coord, x.f
	idle := startNileIdleRecheck(t, x, time.Minute)
	a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 37}
	b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 39}
	helloA := attachNileAnnouncer(t, x, a)
	attachNileAnnouncer(t, x, b)
	peer := nileTransitionPeer(t, x, 2, 3) // a comparable solid, not new local finality
	peer.HeadBlockId.Hash[31] ^= 1         // independent above-head claim
	wire := helloBytes(t, peer)
	point := p2p.NileChainPoint{Number: 3, ID: [32]byte(peer.HeadBlockId.Hash)}
	wantNileParallelAheadRejection(t, c, b, wire)
	if p := c.Poll(); p.Stage != p2p.NileSourceAnnouncements || !p.Until.Equal(helloA.Deadline) || p.Choice != nil {
		t.Fatalf("deferred hint disturbed A's original HELLO deadline: %+v", p)
	}
	left := wantNileDeparture(t, c, a, []byte{0x21, 0x08, 0x08}, p2p.NileSourceHello, 8, true, true)
	stop := c.Poll()
	wantNileDeferredHelloStop(t, x, stop, a, b, point, p2p.NileStopSourceDisconnected)
	wantNileDepartureCause(t, stop, *left)
	wantNileKeepaliveRejected(t, c, a, nileAnnouncerHello(t, 2), p2p.NileSyncWrongSource)
	wantNileKeepaliveRejected(t, c, b, wire, p2p.NileSyncWrongSource)
	f.now = idle.Add(time.Hour)
	if got := c.Poll(); got != stop {
		t.Fatalf("a repeated poll or retired frame changed the one recorded pause: %+v -> %+v", stop, got)
	}

	c.Resume()
	choice := x.choose(t, b.Peer)
	stale, err := c.Attach(choice, b, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
	if stale != nil {
		t.Fatalf("used the discarded announcement connection for history: %+v", stale)
	}
	source := x.attach(t, choice, 51).Source
	wantNileKeepaliveRejected(t, c, b, wire, p2p.NileSyncWrongSource)
	fetch := bufferNileHistoryGuardFixture(t, x, source, 2, 3)
	ready := c.Poll()
	h := takeNileGuardedHistoryFixture(t, x, source, 3, 3)
	got, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
	if err != nil || got.Status != p2p.NileHistoryNeedsRecheck || x.current.local.Head.Number != 2 || x.current.local.Solid.Number != 1 {
		t.Fatalf("a HELLO claim or unverified report advanced the trusted chain: %+v, %v", got, err)
	}
	wantNileGuardPending(t, c, source)
	t.Logf("P25 deferred claim=%d/%x lost=%+v hint_source=%+v no live fetch; explicit Resume fresh=%+v "+
		"anchor=%s history_requests=%d actual=3/%x history_handoffs=1 bytes=%d→0 guard=%s",
		point.Number, point.ID, a, b, source, nileViewSummary(x.current.local), fetch.Requested, h.Batch.Blocks[0].ID, ready.Progress.BufferedBytes, got.Status)
}
