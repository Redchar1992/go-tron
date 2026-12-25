package p2p_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func TestNileAnnouncementHandoffStatusSevenCases(t *testing.T) {
	// Keep both pre-change controls runnable without the passive entry.
	type liveReader interface {
		AnnouncementHandoffStatus() (p2p.NileAnnouncementResolution, bool)
	}
	for _, mode := range []string{"no_read", "active_recheck", "before_report", "lost_result", "claim_only",
		"pending_selection", "before_deadline_poll"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileFollowUpFixture(t)
			c := x.coord
			reader, passive := any(c).(liveReader)
			if passive {
				if p, ok := reader.AnnouncementHandoffStatus(); ok || p != (p2p.NileAnnouncementResolution{}) {
					t.Fatalf("idle announcement window invented a handoff: %+v, %t", p, ok)
				}
			}
			from := x.current.local
			h := handoffNileContinuationBlock(t, x.sourceFixture, x.a, 2)
			point := p2p.NileChainPoint{Number: 2, ID: x.f.ids[2]}
			want := p2p.NileAnnouncementResolution{
				Status: p2p.NileAnnouncementWaitingResult, Source: x.a, FromRevision: from.Revision,
				Parent: from.Head, Candidate: point, Next: p2p.NileRefreshLocalView,
			}
			pending := mode == "no_read" || mode == "active_recheck" || mode == "pending_selection"
			var choice *p2p.NileSourceChoice
			if pending || mode == "claim_only" || mode == "lost_result" {
				if pending {
					x.current = freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 2)
					assertNileTransitionViewUnchanged(t, x.current)
				}
				result := p2p.NileAnnouncementReportedCommitted
				if mode == "lost_result" {
					result = p2p.NileAnnouncementReportedUnknown
				}
				var err error
				want, err = c.ReportAnnouncementResult(h.Receipt, result)
				if err != nil {
					t.Fatal(err)
				}
				if pending {
					wantNileCanonicalInclusion(t, want, nil, x.a, from, x.current.local, point)
					c.Resume()
					choice = c.Poll().Choice
					if choice == nil {
						t.Fatal("verified recovery did not allow a history selection")
					}
				}
			}
			if mode == "before_deadline_poll" {
				x.f.now = h.ResultDue
			}
			calls, reads := x.acquired, len(x.current.reads)
			switch {
			case mode == "no_read":
			case mode == "active_recheck" || !passive:
				got, err := c.RecheckAnnouncementResult()
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%s passive_available=%t expected=%s active=%s provider_delta=%d read_delta=%d",
					mode, passive, want.Status, got.Status, x.acquired-calls, len(x.current.reads)-reads)
				if mode == "active_recheck" && (got != want || x.acquired != calls+1) {
					t.Fatalf("active recheck failed to independently refresh the verified decision: %+v", got)
				}
			default:
				got, ok := reader.AnnouncementHandoffStatus()
				if !ok || got != want {
					t.Errorf("wrong cached handoff: %+v, %t, want %+v", got, ok, want)
				}
				got.Source.Connection++
				got.Parent.ID[31] ^= 1
				got.Candidate.ID[31] ^= 1
				got.Local.Head.ID[31] ^= 1
				again, ok := reader.AnnouncementHandoffStatus()
				if !ok || again != want {
					t.Errorf("caller changes altered the stored observation: %+v, %t", again, ok)
				}
				t.Logf("%s source=%+v from_rev=%d parent=%d/%x candidate=%d/%x report=%s status=%s checked=%t local=%s next=%s provider_delta=%d read_delta=%d",
					mode, again.Source, again.FromRevision, again.Parent.Number, again.Parent.ID, again.Candidate.Number, again.Candidate.ID,
					again.Reported, again.Status, again.ViewChecked, nileViewSummary(again.Local), again.Next, x.acquired-calls, len(x.current.reads)-reads)
			}
			if mode != "active_recheck" && (x.acquired != calls || len(x.current.reads) != reads) {
				t.Error("observing the handoff must not reacquire or read the chain view")
			}
			if pending {
				src := p2p.NileSyncSource{Peer: choice.Peer, Connection: 47}
				hello, err := c.Attach(*choice, src, localHelloFixtureEndpoint(), localHelloStartMillis)
				valid := err == nil && hello != nil
				t.Logf("%s previously_selected=%+v attached=%t error=%v", mode, src, valid, err)
				if mode == "active_recheck" {
					wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
					if hello != nil {
						t.Error("active recheck stopped invalidating the prior selection")
					}
				} else if !valid || hello.Source != src || hello.ViewRevision != x.current.local.Revision {
					t.Error("only the active recheck should invalidate an issued choice")
				} else if passive {
					if p, ok := reader.AnnouncementHandoffStatus(); ok || p != (p2p.NileAnnouncementResolution{}) {
						t.Fatalf("history HELLO bound, but old live handoff still visible: %+v, %t", p, ok)
					}
				}
			}
		})
	}
}

type nileHandoffStatusFixture struct {
	*sourceFixture
	a          p2p.NileSyncSource
	clockCalls int
}

func newNileHandoffStatusFixture(t *testing.T) *nileHandoffStatusFixture {
	t.Helper()
	x := &nileHandoffStatusFixture{sourceFixture: newSourceFixture(t, 1)}
	x.opts.Sync.MaxHeight = 4
	c, err := p2p.NewNileGuardedHistoryCoordinator([]string{"fixture-A", "fixture-B"}, x.opts,
		func() time.Time {
			x.clockCalls++
			return x.f.now
		}, func() (p2p.NileHelloChainView, error) {
			x.acquired++
			return x.current, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	x.coord = c
	assertNileTransitionViewUnchanged(t, x.current)
	startNileLimitedHelloWindow(t, x.sourceFixture, time.Minute)
	x.a = admitNileContinuationSource(t, x.sourceFixture, "fixture-A", 19)
	return x
}

func (x *nileHandoffStatusFixture) requireStatus(t *testing.T, want p2p.NileAnnouncementResolution, present bool) {
	t.Helper()
	clocks, providers, reads := x.clockCalls, x.acquired, len(x.current.reads)
	got, ok := x.coord.AnnouncementHandoffStatus()
	if ok != present || got != want || x.clockCalls != clocks || x.acquired != providers || len(x.current.reads) != reads {
		t.Fatalf("bad observation: %+v, present=%t; want %+v, present=%t; clock/provider/read deltas=%d/%d/%d",
			got, ok, want, present, x.clockCalls-clocks, x.acquired-providers, len(x.current.reads)-reads)
	}
}

func nileHandoffWaitingStatus(from p2p.NileChainSnapshot, source p2p.NileSyncSource, candidate p2p.NileChainPoint) p2p.NileAnnouncementResolution {
	return p2p.NileAnnouncementResolution{Status: p2p.NileAnnouncementWaitingResult, Source: source,
		FromRevision: from.Revision, Parent: from.Head, Candidate: candidate, Next: p2p.NileRefreshLocalView}
}

func TestNileAnnouncementHandoffStatusOnlyAfterDelivery(t *testing.T) {
	x := newNileHandoffStatusFixture(t)
	c, from := x.coord, x.current.local
	p2 := p2p.NileChainPoint{Number: 2, ID: x.f.ids[2]}
	none := p2p.NileAnnouncementResolution{}
	x.requireStatus(t, none, false)
	req := fetchNileAnnouncement(t, x.sourceFixture, x.a, nileAnnouncementWire(1, p2.ID[:]), p2.ID)
	x.requireStatus(t, none, false)
	raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[2])
	if out, err := c.ReceiveWithKeepalive(x.a, raw); err != nil || out != (p2p.NileSessionMessages{}) {
		t.Fatalf("buffering candidate: %+v, %v", out, err)
	}
	x.requireStatus(t, none, false)
	p := c.Poll()
	if p.Stage != p2p.NileSourceBatch || p.Source != x.a || !p.Until.Equal(req.Deadline) || p.Progress.BufferedBytes != len(raw) {
		t.Fatalf("status read altered pending delivery: %+v", p)
	}
	h, err := c.TakeAnnouncedCandidate(x.a)
	if err != nil || h == nil || h.Batch == nil || h.Batch.Anchor != from.Head || h.Batch.ViewRevision != from.Revision ||
		len(h.Batch.Blocks) != 1 || h.Batch.Blocks[0].ID != p2.ID {
		t.Fatalf("read prevented actual candidate delivery: %+v, %v", h, err)
	}
	want := nileHandoffWaitingStatus(from, x.a, p2)
	x.requireStatus(t, want, true)
	x.requireStatus(t, want, true)

	got, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedCommitted)
	want.Status, want.Reported = p2p.NileAnnouncementWaitingView, p2p.NileAnnouncementReportedCommitted
	want.Local, want.ViewChecked = from, true
	if err != nil || got != want {
		t.Fatalf("observation consumed receipt or turned a report into proof: %+v, %v", got, err)
	}
	x.requireStatus(t, want, true)
	wantNileConsumerReportRejected(t, c, h.Receipt)
	x.requireStatus(t, want, true)
	t.Logf("gossip→request→buffer %d bytes: absent; handoff source=%+v rev=%d parent=%d/%x candidate=%d/%x "+
		"receipt accepted once, status=%s report=%s checked=%t view=%s next=%s; observer clock/provider/read=0/0/0",
		len(raw), want.Source, want.FromRevision, want.Parent.Number, want.Parent.ID, p2.Number, p2.ID,
		want.Status, want.Reported, want.ViewChecked, nileViewSummary(want.Local), want.Next)
}

func TestNileAnnouncementHandoffStatusRecordedAssessments(t *testing.T) {
	x := newNileHandoffStatusFixture(t)
	c, from := x.coord, x.current.local
	h := handoffNileContinuationBlock(t, x.sourceFixture, x.a, 2)
	point := p2p.NileChainPoint{Number: 2, ID: x.f.ids[2]}
	want := nileHandoffWaitingStatus(from, x.a, point)
	got, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedUnknown)
	want.Status, want.Reported = p2p.NileAnnouncementUncertain, p2p.NileAnnouncementReportedUnknown
	want.Local, want.ViewChecked = from, true
	if err != nil || got != want {
		t.Fatalf("unknown report was not retained as unresolved: %+v, %v", got, err)
	}
	x.requireStatus(t, want, true)

	fork := freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 2)
	fork.local.Head.ID[31] ^= 1
	fork.history[2] = fork.local.Head.ID
	x.current = fork
	assertNileTransitionViewUnchanged(t, fork)
	x.requireStatus(t, want, true) // provider has advanced, but the previous judgement has not
	got, err = c.RecheckAnnouncementResult()
	want.Status, want.Local = p2p.NileAnnouncementFork, fork.local
	if err != nil || got != want {
		t.Fatalf("unexpected independent assessment of the same-height fork: %+v, %v", got, err)
	}
	x.requireStatus(t, want, true)

	x.current = freshNileHistoryGuardView(x.sourceFixture, 43, 0, 1, 2)
	x.current.lookupErr = errors.New("fixture canonical index unavailable")
	assertNileTransitionViewUnchanged(t, x.current)
	x.requireStatus(t, want, true)
	got, err = c.RecheckAnnouncementResult()
	wantNileViewError(t, err, p2p.NileLocalReadFailed, p2p.NileInspectLocalView)
	want.Status, want.Next = p2p.NileAnnouncementViewUnverified, p2p.NileInspectLocalView
	want.Local, want.ViewChecked = p2p.NileChainSnapshot{}, false
	if got != want {
		t.Fatalf("read failure left a verified view or lost the handoff identity: %+v", got)
	}
	x.requireStatus(t, want, true)

	x.current = freshNileHistoryGuardView(x.sourceFixture, 44, 0, 1, 2)
	assertNileTransitionViewUnchanged(t, x.current)
	x.requireStatus(t, want, true)
	got, err = c.RecheckAnnouncementResult()
	wantNileCanonicalInclusion(t, got, err, x.a, from, x.current.local, point)
	if got.Reported != p2p.NileAnnouncementReportedUnknown {
		t.Fatalf("independent proof rewrote the report: %+v", got)
	}
	x.requireStatus(t, got, true)
	t.Logf("candidate=2/%x remains original; rev41 status=%s, rev42 actual=2/%x status=%s, rev43 read_failure=%s checked=false, "+
		"rev44 status=%s report=%s next=%s; observer clock/provider/read=0/0/0",
		point.ID, p2p.NileAnnouncementUncertain, fork.local.Head.ID, p2p.NileAnnouncementFork, want.Status, got.Status, got.Reported, got.Next)
}

func TestNileAnnouncementHandoffStatusDoesNotProcessDeadlines(t *testing.T) {
	for _, mode := range []string{"poll", "report"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileHandoffStatusFixture(t)
			c, f := x.coord, x.f
			from := x.current.local
			h := handoffNileContinuationBlock(t, x.sourceFixture, x.a, 2)
			want := nileHandoffWaitingStatus(from, x.a, p2p.NileChainPoint{Number: 2, ID: f.ids[2]})
			f.now = h.ResultDue.Add(-time.Nanosecond)
			x.requireStatus(t, want, true)
			if p := c.Poll(); p.Stage != p2p.NileSourceConsumer || !p.Until.Equal(h.ResultDue) {
				t.Fatalf("candidate lost its original deadline: %+v", p)
			}

			f.now = h.ResultDue
			x.requireStatus(t, want, true)
			f.now = h.ResultDue.Add(time.Nanosecond)
			x.requireStatus(t, want, true) // elapsed time alone has not applied the transition
			want.Status = p2p.NileAnnouncementUncertain
			calls := x.acquired
			if mode == "report" {
				got, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedCommitted)
				wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileIgnoreSyncMessage)
				if got != want {
					t.Fatalf("late report bypassed the deadline: %+v", got)
				}
			}
			if p := c.Poll(); p.Stage != p2p.NileSourceAnnouncementReview || !p.Until.IsZero() ||
				p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) || p.Last.Kind != p2p.NileStopConsumer || x.acquired != calls {
				t.Fatalf("deadline processing restarted work or read the chain: %+v", p)
			}
			x.requireStatus(t, want, true)
			wantNileConsumerReportRejected(t, c, h.Receipt)
			x.requireStatus(t, want, true)
			t.Logf("%s due=%s observe at due−1ns/due/due+1ns still %s; processing → %s (no claim or verified view); observer clock/provider/read=0/0/0",
				mode, h.ResultDue.UTC(), p2p.NileAnnouncementWaitingResult, want.Status)
		})
	}
}

func TestNileAnnouncementHandoffStatusProvisionalContinuation(t *testing.T) {
	for _, mode := range []string{"bind", "withdraw_then_bind"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileHandoffStatusFixture(t)
			c, from := x.coord, x.current.local
			h2 := handoffNileContinuationBlock(t, x.sourceFixture, x.a, 2)
			point := p2p.NileChainPoint{Number: 2, ID: x.f.ids[2]}
			x.current = freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 2)
			assertNileTransitionViewUnchanged(t, x.current)
			last, err := c.ReportAnnouncementResult(h2.Receipt, p2p.NileAnnouncementReportedCommitted)
			wantNileCanonicalInclusion(t, last, err, x.a, from, x.current.local, point)
			x.requireStatus(t, last, true)
			startNileIdleRecheck(t, x.sourceFixture, time.Minute)
			x.requireStatus(t, last, true) // provisional recovery retains the original identity
			_, err = c.RecheckAnnouncementResult()
			wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)

			b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 37}
			if mode == "withdraw_then_bind" {
				x.current = freshNileHistoryGuardView(x.sourceFixture, 43, 0, 1, 2)
				assertNileTransitionViewUnchanged(t, x.current)
				x.requireStatus(t, last, true) // the newer view has not been checked
				hello, err := c.AttachAnnouncer(b, localHelloFixtureEndpoint(), localHelloStartMillis)
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
				if hello != nil {
					t.Fatalf("stale recovery bound a fresh local HELLO: %+v", hello)
				}
				withdrawn := last
				withdrawn.Status, withdrawn.Next = p2p.NileAnnouncementViewUnverified, p2p.NileRefreshLocalView
				withdrawn.Local, withdrawn.ViewChecked = p2p.NileChainSnapshot{}, false
				x.requireStatus(t, withdrawn, true)
				t.Logf("provisional HELLO failed on rev43; old source=%+v from_rev=%d candidate=2/%x status=%s checked=%t",
					withdrawn.Source, withdrawn.FromRevision, point.ID, withdrawn.Status, withdrawn.ViewChecked)
				last, err = c.RecheckAnnouncementResult()
				wantNileCanonicalInclusion(t, last, err, x.a, from, x.current.local, point)
				startNileIdleRecheck(t, x.sourceFixture, time.Minute)
				x.requireStatus(t, last, true)
				b.Connection = 39 // the rejected incarnation cannot be reused
			}
			localHello := attachNileAnnouncer(t, x.sourceFixture, b)
			x.requireStatus(t, p2p.NileAnnouncementResolution{}, false) // local HELLO, not remote admission, is the release boundary
			admitNileAnnouncer(t, x.sourceFixture, b)
			x.requireStatus(t, p2p.NileAnnouncementResolution{}, false)

			h3 := handoffNileContinuationBlock(t, x.sourceFixture, b, 3)
			next := nileHandoffWaitingStatus(x.current.local, b, p2p.NileChainPoint{Number: 3, ID: x.f.ids[3]})
			x.requireStatus(t, next, true)
			if h2.Receipt == h3.Receipt {
				t.Fatal("new live handoff reused the old receipt")
			}
			wantNileConsumerReportRejected(t, c, h2.Receipt)
			x.requireStatus(t, next, true)
			t.Logf("%s provisional source=%+v rev=%d, fresh local HELLO source=%+v rev=%d clears previous status; "+
				"new handoff from_rev=%d parent=%d/%x candidate=%d/%x status=%s report=%q checked=%t",
				mode, last.Source, last.Local.Revision, localHello.Source, localHello.ViewRevision,
				next.FromRevision, next.Parent.Number, next.Parent.ID, next.Candidate.Number, next.Candidate.ID, next.Status, next.Reported, next.ViewChecked)
		})
	}
}

func TestNileAnnouncementHandoffStatusHistorySeparation(t *testing.T) {
	x := newNileHandoffStatusFixture(t)
	c, from := x.coord, x.current.local
	h2 := handoffNileContinuationBlock(t, x.sourceFixture, x.a, 2)
	none := p2p.NileAnnouncementResolution{}
	if got, ok := c.GuardedHistoryStatus(); ok {
		t.Fatalf("guarded history observed a live handoff: %+v", got)
	}
	x.current = freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 2)
	assertNileTransitionViewUnchanged(t, x.current)
	last, err := c.ReportAnnouncementResult(h2.Receipt, p2p.NileAnnouncementReportedCommitted)
	wantNileCanonicalInclusion(t, last, err, x.a, from, x.current.local, p2p.NileChainPoint{Number: 2, ID: x.f.ids[2]})
	c.Resume()
	choice := x.choose(t, "fixture-B")
	x.requireStatus(t, last, true)
	x.requireStatus(t, last, true)
	history := x.attach(t, choice, 47).Source
	x.requireStatus(t, none, false)
	bufferNileHistoryGuardFixture(t, x.sourceFixture, history, 2, 3)
	x.requireStatus(t, none, false)
	takeNileGuardedHistoryFixture(t, x.sourceFixture, history, 3, 3)
	x.requireStatus(t, none, false)
	wantNileSyncError(t, c.StartAnnouncementsWithIdleRecheck(time.Minute), p2p.NileHistoryGuardPending, p2p.NileIgnoreSyncMessage)
	wantNileConsumerReportRejected(t, c, h2.Receipt)
	p, ok := c.GuardedHistoryStatus()
	point := p2p.NileChainPoint{Number: 3, ID: x.f.ids[3]}
	if !ok || p.Status != p2p.NileHistoryAwaitingResult || p.Source != history || p.FromRevision != x.current.local.Revision ||
		p.Anchor != x.current.local.Head || len(p.Points) != 1 || p.Points[0] != point {
		t.Fatalf("live status lookup disturbed the independent history handoff: %+v, %t", p, ok)
	}
	t.Logf("pending history choice survives passive live reads; fresh=%+v revision=%d anchor=%d/%x history_candidate=%d/%x "+
		"history_status=%s live_status=absent; old live receipt rejected",
		history, p.FromRevision, p.Anchor.Number, p.Anchor.ID, point.Number, point.ID, p.Status)
}
