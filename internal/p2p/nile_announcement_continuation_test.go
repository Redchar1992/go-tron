package p2p_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func handoffNileContinuationBlock(t *testing.T, x *sourceFixture, src p2p.NileSyncSource,
	n int64) *p2p.NileAnnouncedCandidate {
	t.Helper()
	point := p2p.NileChainPoint{Number: n, ID: x.f.ids[n]}
	fetchNileAnnouncement(t, x, src, nileAnnouncementWire(1, point.ID[:]), point.ID)
	return takeNileAnnouncementForConsumer(t, x, src, nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[n]), point)
}

func verifyNileContinuationBlock(t *testing.T, x *sourceFixture, h *p2p.NileAnnouncedCandidate, rev uint64) {
	t.Helper()
	c, before := x.coord, x.current.local
	point := p2p.NileChainPoint{Number: h.Batch.Blocks[0].Number, ID: h.Batch.Blocks[0].ID}
	result, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedUnknown)
	if err != nil || result.Status != p2p.NileAnnouncementUncertain || result.Local != before {
		t.Fatalf("candidate was treated as canonical before an independent view: %+v, %v", result, err)
	}
	wantNileSyncError(t, c.StartAnnouncementsWithIdleRecheck(time.Second), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)

	// Only the test's read-only view provider publishes a new verified head.
	x.current = freshNileHistoryGuardView(x, rev, before.Lowest, before.Solid.Number, point.Number)
	after := x.current.local
	assertNileTransitionViewUnchanged(t, x.current)
	got, err := c.RecheckAnnouncementResult()
	wantNileCanonicalInclusion(t, got, err, h.Batch.Source, before, after, point)
	t.Logf("handoff connection=%+v before=%s exact=%d/%x; independent view=%s action=%s",
		h.Batch.Source, nileViewSummary(before), point.Number, point.ID, nileViewSummary(after), got.Next)
}

func admitNileContinuationSource(t *testing.T, x *sourceFixture, peer string, connection uint64) p2p.NileSyncSource {
	t.Helper()
	src := p2p.NileSyncSource{Peer: peer, Connection: connection}
	attachNileAnnouncer(t, x, src)
	admitNileAnnouncer(t, x, src)
	return src
}

func wantNileUnhandedContinuationStop(t *testing.T, x *sourceFixture, req *p2p.NileFetchRequest,
	point p2p.NileChainPoint, p p2p.NileSourceReport, observed time.Time, released int, reason p2p.NileAnnouncementCandidateReason) {
	t.Helper()
	var d p2p.NileAnnouncementCandidateRecheck
	if p.Stage != p2p.NileSourcePaused || p.Choice != nil || !p.Until.IsZero() || p.Progress != (p2p.NileFetchProgress{}) ||
		p.Last.Kind != p2p.NileStopAnnouncementCandidateRecheck || p.Last.Source != (p2p.NileSyncSource{}) || p.Last.Stage != p2p.NileSourceBatch ||
		!errors.As(p.Last.Err, &d) || d.Reason != reason || d.Local != x.current.local || d.Candidate != point ||
		d.Source != req.Source || !d.Deadline.Equal(req.Deadline) || !d.ObservedAt.Equal(observed) ||
		d.ReleasedBytes != released || d.DroppedFollowUp || d.Next != p2p.NileVerifyAncestor {
		t.Fatalf("lost the neutral recheck and released-candidate facts: %+v diagnostic=%+v", p, d)
	}
	t.Logf("unhanded reason=%s source=%+v candidate=%d/%x deadline=%s observed=%s released=%d next=%s",
		d.Reason, d.Source, d.Candidate.Number, d.Candidate.ID, d.Deadline.UTC(), d.ObservedAt.UTC(), d.ReleasedBytes, d.Next)
}

func TestNileAnnouncementContinuationSixCases(t *testing.T) {
	for _, mode := range []string{"delivered", "idle", "no_reply", "before_take", "disconnect", "renew_history"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileFollowUpFixture(t)
			c, f := x.coord, x.f
			h := handoffNileContinuationBlock(t, x.sourceFixture, x.a, 2)
			verifyNileContinuationBlock(t, x.sourceFixture, h, 42)

			var due time.Time
			if mode == "renew_history" {
				c.Resume()
				source := x.attach(t, x.choose(t, x.b.Peer), 31).Source
				m := wantNileHeadMatch(t, x.sourceFixture, source, nileAnnouncerHello(t, 2))
				if err := c.StartAnnouncementsFromHeadMatch(*m, time.Second); err != nil {
					t.Fatal(err)
				}
			} else {
				due = startNileIdleRecheck(t, x.sourceFixture, time.Second)
			}
			b := admitNileContinuationSource(t, x.sourceFixture, x.b.Peer, 37)
			if mode == "idle" {
				f.now = due
				wantNileIdleRecheck(t, c.Poll(), x.current.local, due, p2p.NileIdleNoSuccessor)
				t.Logf("idle local=%s wake=%s and no #3 request or handoff", nileViewSummary(x.current.local), due.UTC())
				return
			}
			if mode == "delivered" {
				h3 := handoffNileContinuationBlock(t, x.sourceFixture, b, 3)
				t.Logf("delivered local=%s from=%+v id=3/%x requests=1 handoffs=1 consumer_due=%s",
					nileViewSummary(x.current.local), b, h3.Batch.Blocks[0].ID, h3.ResultDue.UTC())
				return
			}

			req := fetchNileAnnouncement(t, x.sourceFixture, b, nileAnnouncementWire(1, f.ids[3][:]), f.ids[3])
			raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
			bytesHeld := 0
			if mode != "no_reply" {
				if r, err := c.ReceiveWithKeepalive(b, raw); err != nil || r != (p2p.NileSessionMessages{}) {
					t.Fatalf("valid successor did not enter the fetch: %+v, %v", r, err)
				}
				p := c.Poll()
				bytesHeld = len(raw)
				if p.Stage != p2p.NileSourceBatch || p.Source != b || !p.Until.Equal(req.Deadline) ||
					p.Progress != (p2p.NileFetchProgress{Requested: 1, Received: 1, BufferedBytes: bytesHeld}) {
					t.Fatalf("expected buffered #3 before takeover: %+v", p)
				}
			}
			observed, reason := req.Deadline, p2p.NileAnnouncementCandidateExpired
			if mode == "disconnect" {
				observed, reason = f.now, p2p.NileAnnouncementCandidateDisconnected
				if err := c.Disconnect(b); err != nil {
					t.Fatal(err)
				}
			}
			f.now = req.Deadline
			mid := c.Poll()
			f.now = req.Deadline.Add(time.Hour)
			late := c.Poll()
			t.Logf("%s local=%s connection=%+v id=3/%x deadline=%s at=%s wake=%t next=%s after_1h=%s last=%s bytes=%d→%d requests=1 handoffs=0",
				mode, nileViewSummary(x.current.local), b, f.ids[3], req.Deadline.UTC(), mid.Stage, !mid.Until.IsZero(), mid.Until.UTC(),
				late.Stage, late.Last.Kind, bytesHeld, late.Progress.BufferedBytes)
			if late.Stage != p2p.NileSourcePaused || late.Choice != nil || !late.Until.IsZero() || late.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("continuation lost its bounded first-round recovery: at=%+v late=%+v", mid, late)
			}
			if mode == "no_reply" {
				cutoff := req.Deadline.Add(x.opts.Sync.Timeout)
				wantNileBoundedEvidenceWait(t, mid, cutoff)
				wantNileBoundedRoundStop(t, x, late, cutoff, f.now, p2p.NileAnnouncementRetryExpired, 1)
			} else {
				wantNileUnhandedContinuationStop(t, x.sourceFixture, req, p2p.NileChainPoint{Number: 3, ID: f.ids[3]},
					mid, observed, bytesHeld, reason)
				if late != mid {
					t.Fatalf("paused recovery reissued work or changed its cause: %+v -> %+v", mid, late)
				}
			}
		})
	}
}

func TestNileAnnouncementContinuationRequiresCurrentProof(t *testing.T) {
	x := newNileFollowUpFixture(t)
	c, before := x.coord, x.current.local
	h := handoffNileContinuationBlock(t, x.sourceFixture, x.a, 2)
	b := p2p.NileSyncSource{Peer: x.b.Peer, Connection: 37}
	wantBlocked := func() {
		t.Helper()
		c.Resume()
		wantNileSyncError(t, c.StartAnnouncementsWithIdleRecheck(time.Second), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
		if p := c.Poll(); p.Choice != nil || p.Progress.Requested != 0 || p.Progress.BufferedBytes != 0 {
			t.Fatalf("unverified handoff leaked work: %+v", p)
		}
	}
	wantBlocked() // the candidate has left the coordinator, but no report has arrived

	got, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedCommitted)
	if err != nil || got.Status != p2p.NileAnnouncementWaitingView || got.Local != before {
		t.Fatalf("consumer claim alone did not stay unverified: %+v, %v", got, err)
	}
	wantBlocked()
	fork := freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 2)
	fork.local.Head.ID[31] ^= 1
	fork.history[2] = fork.local.Head.ID
	x.current = fork
	assertNileTransitionViewUnchanged(t, fork)
	got, err = c.RecheckAnnouncementResult()
	if err != nil || got.Status != p2p.NileAnnouncementFork || got.Local != fork.local {
		t.Fatalf("same-height fork erroneously cleared the handoff: %+v, %v", got, err)
	}
	wantBlocked()

	p2 := p2p.NileChainPoint{Number: 2, ID: x.f.ids[2]}
	recheck := func(revision uint64) {
		t.Helper()
		x.current = freshNileHistoryGuardView(x.sourceFixture, revision, 0, 1, 2)
		assertNileTransitionViewUnchanged(t, x.current)
		r, err := c.RecheckAnnouncementResult()
		wantNileCanonicalInclusion(t, r, err, x.a, before, x.current.local, p2)
	}
	recheck(43)
	x.current = freshNileHistoryGuardView(x.sourceFixture, 44, 0, 1, 2)
	assertNileTransitionViewUnchanged(t, x.current)
	wantNileViewError(t, c.StartAnnouncementsWithIdleRecheck(time.Second), p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
	wantBlocked()

	recheck(44)
	startNileIdleRecheck(t, x.sourceFixture, time.Second)
	x.current = freshNileHistoryGuardView(x.sourceFixture, 45, 0, 1, 2)
	assertNileTransitionViewUnchanged(t, x.current)
	out, err := c.AttachAnnouncer(b, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
	if out != nil {
		t.Fatalf("an unverified revision got a HELLO: %+v", out)
	}
	wantBlocked()

	recheck(45)
	startNileIdleRecheck(t, x.sourceFixture, time.Second)
	b = admitNileContinuationSource(t, x.sourceFixture, b.Peer, 39)
	req := fetchNileAnnouncement(t, x.sourceFixture, b, nileAnnouncementWire(1, x.f.ids[3][:]), x.f.ids[3])
	x.f.now = req.Deadline
	wantNileBoundedEvidenceWait(t, c.Poll(), req.Deadline.Add(x.opts.Sync.Timeout))
	t.Logf("claim at rev41, fork rev42 id=2/%x, verified rev43 changed before start, verified rev44 changed before HELLO; rechecked rev45=%s from=%+v next=3/%x; new HELLOs=1 fetches=1 handoffs=0",
		fork.local.Head.ID, nileViewSummary(x.current.local), b, x.f.ids[3])
}

func TestNileAnnouncementContinuationRetryAndExplicitHistory(t *testing.T) {
	x := newNileFollowUpFixture(t)
	c, f := x.coord, x.f
	h := handoffNileContinuationBlock(t, x.sourceFixture, x.a, 2)
	verifyNileContinuationBlock(t, x.sourceFixture, h, 42)
	startNileIdleRecheck(t, x.sourceFixture, time.Second)
	resumed := &nileAnnouncementRetryFixture{
		sourceFixture: x.sourceFixture,
		a:             admitNileContinuationSource(t, x.sourceFixture, x.a.Peer, 35),
		b:             admitNileContinuationSource(t, x.sourceFixture, x.b.Peer, 37),
		packet:        nileAnnouncementWire(1, f.ids[3][:]),
	}
	first := fetchNileAnnouncement(t, x.sourceFixture, resumed.a, resumed.packet, f.ids[3])
	resumed.announceBackup(t)
	cutoff := first.Deadline.Add(x.opts.Sync.Timeout)
	f.now = first.Deadline
	if p := c.Poll(); p.Stage != p2p.NileSourceAnnouncementRetry || p.Source != resumed.b ||
		!p.Until.Equal(cutoff) || p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("same-ID B offer did not survive A's timeout: %+v", p)
	}
	retry := resumed.claimB(t, cutoff)
	wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
	wantNileKeepaliveRejected(t, c, resumed.a, raw, p2p.NileSyncWrongSource)
	f.now = cutoff
	stop := c.Poll()
	wantNileBoundedRoundStop(t, resumed, stop, cutoff, f.now, p2p.NileAnnouncementRetryExpired, 2)
	wantNileKeepaliveRejected(t, c, resumed.b, raw, p2p.NileSyncWrongSource)
	wantNileConsumerReportRejected(t, c, h.Receipt)
	if again := c.Poll(); again != stop {
		t.Fatalf("late events caused work before explicit history recovery: %+v", again)
	}

	c.Resume()
	choice := x.choose(t, resumed.b.Peer)
	old, err := c.Attach(choice, resumed.b, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
	if old != nil {
		t.Fatalf("retired B connection produced a history HELLO: %+v", old)
	}
	history := x.attach(t, choice, 51).Source
	req := bufferNileHistoryGuardFixture(t, x.sourceFixture, history, 2, 3)
	h3 := takeNileGuardedHistoryFixture(t, x.sourceFixture, history, 3, 3)
	status, err := c.ReportGuardedHistoryResult(h3.Receipt, p2p.NileHistoryReportedCommitted)
	if err != nil || status.Status != p2p.NileHistoryNeedsRecheck {
		t.Fatalf("history report replaced independent canonical evidence: %+v, %v", status, err)
	}
	wantNileGuardPending(t, c, history)
	t.Logf("local=%s first=%+v due=%s backup=%+v due=%s stop=%s; after explicit Resume history=%+v rev=%d only 3/%x; "+
		"continuation_fetches=2 history_fetches=1 #3_handoffs=1 released=%d awaiting=%s",
		nileViewSummary(x.current.local), first.Source, first.Deadline.UTC(), retry.Source, retry.Deadline.UTC(),
		stop.Last.Kind, req.Source, h3.Batch.ViewRevision, f.ids[3], len(raw), status.Status)
}

func TestNileAnnouncementContinuationAcrossTwoVerifiedHeads(t *testing.T) {
	x := newNileFollowUpFixture(t)
	c, f := x.coord, x.f
	h2 := handoffNileContinuationBlock(t, x.sourceFixture, x.a, 2)
	verifyNileContinuationBlock(t, x.sourceFixture, h2, 42)
	startNileIdleRecheck(t, x.sourceFixture, time.Second)
	b := admitNileContinuationSource(t, x.sourceFixture, x.b.Peer, 37)
	h3 := handoffNileContinuationBlock(t, x.sourceFixture, b, 3)
	wantNileConsumerReportRejected(t, c, h2.Receipt)
	verifyNileContinuationBlock(t, x.sourceFixture, h3, 43)

	// The next window gets new deadlines even after all old timers have elapsed.
	f.now = h3.ResultDue.Add(time.Hour)
	startNileIdleRecheck(t, x.sourceFixture, time.Second)
	a := admitNileContinuationSource(t, x.sourceFixture, x.a.Peer, 51)
	raw, p4 := nileConsumerNextBlock(t, f.ids)
	req := fetchNileAnnouncement(t, x.sourceFixture, a, nileAnnouncementWire(1, p4.ID[:]), p4.ID)
	if out, err := c.ReceiveWithKeepalive(a, raw); err != nil || out != (p2p.NileSessionMessages{}) {
		t.Fatalf("new window could not accept its direct successor: %+v, %v", out, err)
	}
	f.now = req.Deadline
	wantNileUnhandedContinuationStop(t, x.sourceFixture, req, p4, c.Poll(), f.now, len(raw), p2p.NileAnnouncementCandidateExpired)
	if got, err := c.TakeAnnouncedCandidate(a); err == nil || got != nil {
		t.Fatalf("late consumer got an expired #4: %+v, %v", got, err)
	}
	t.Logf("two independent continuations: rev41→42→43, requests=3 handoffs=2; no handoff for expired #4, unchanged %s",
		nileViewSummary(x.current.local))
}

func TestNileAnnouncementContinuationLegacyPolicy(t *testing.T) {
	for _, mode := range []string{"explicit_unbounded", "standalone_idle_only"} {
		t.Run(mode, func(t *testing.T) {
			var x *sourceFixture
			var a p2p.NileSyncSource
			if mode == "explicit_unbounded" {
				from := newNileFollowUpFixture(t)
				x, a = from.sourceFixture, from.a
			} else {
				x = newNileGuardedHistoryFixture(t, 1)
				assertNileTransitionViewUnchanged(t, x.current)
				startNileIdleRecheck(t, x, time.Second)
				a = admitNileContinuationSource(t, x, "fixture-A", 19)
			}
			h := handoffNileContinuationBlock(t, x, a, 2)
			verifyNileContinuationBlock(t, x, h, 42)
			if mode == "explicit_unbounded" {
				beginNileAnnouncements(t, x)
				if p := x.coord.Poll(); !p.Until.IsZero() {
					t.Fatalf("explicit legacy entry silently armed a timer: %+v", p)
				}
			} else {
				startNileIdleRecheck(t, x, time.Second)
			}
			b := admitNileContinuationSource(t, x, "fixture-B", 37)
			req := fetchNileAnnouncement(t, x, b, nileAnnouncementWire(1, x.f.ids[3][:]), x.f.ids[3])
			x.f.now = req.Deadline.Add(time.Hour)
			p := x.coord.Poll()
			if p.Stage != p2p.NileSourceAnnouncements || !p.Until.IsZero() || p.Last.Kind != p2p.NileStopSourceTimeout ||
				p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("old request policy silently became bounded: %+v", p)
			}
			t.Logf("%s local=%s #3 requests=1 handoffs=0 stage=%s cause=%s wake=%t",
				mode, nileViewSummary(x.current.local), p.Stage, p.Last.Kind, !p.Until.IsZero())
		})
	}
}
