package p2p_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func newNileBoundedAnnouncementFixture(t *testing.T) (*nileAnnouncementRetryFixture, time.Time) {
	t.Helper()
	x := newNileGuardedHistoryFixture(t, 2)
	assertNileTransitionViewUnchanged(t, x.current)
	source := x.attach(t, x.choose(t, "fixture-A"), 9).Source
	m := wantNileHeadMatch(t, x, source, nileAnnouncerHello(t, 2))
	wait := x.opts.Sync.Timeout / 2
	due := x.f.now.Add(wait)
	if err := x.coord.StartAnnouncementsFromHeadMatch(*m, wait); err != nil {
		t.Fatal(err)
	}
	a := p2p.NileSyncSource{Peer: source.Peer, Connection: 19}
	b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 25}
	for _, p := range []p2p.NileSyncSource{a, b} {
		attachNileAnnouncer(t, x, p)
		admitNileAnnouncer(t, x, p)
	}
	return &nileAnnouncementRetryFixture{sourceFixture: x, a: a, b: b, packet: nileAnnouncementWire(1, x.f.ids[3][:])}, due
}

func startNileBoundedRound(t *testing.T, x *nileAnnouncementRetryFixture) time.Time {
	t.Helper()
	x.first = fetchNileAnnouncement(t, x.sourceFixture, x.a, x.packet, x.f.ids[3])
	return x.first.Deadline.Add(x.opts.Sync.Timeout)
}

func wantNileBoundedRoundStop(t *testing.T, x *nileAnnouncementRetryFixture, p p2p.NileSourceReport,
	cutoff, observed time.Time, reason p2p.NileSyncReason, tried int) p2p.NileAnnouncementRoundRecheck {
	t.Helper()
	var note p2p.NileAnnouncementRoundRecheck
	if p.Stage != p2p.NileSourcePaused || p.Choice != nil || !p.Until.IsZero() || p.Progress != (p2p.NileFetchProgress{}) ||
		p.Last.Kind != p2p.NileStopAnnouncementRoundRecheck || p.Last.Source != (p2p.NileSyncSource{}) ||
		!errors.As(p.Last.Err, &note) || note.Local != x.current.local ||
		note.Announced != (p2p.NileChainPoint{Number: 3, ID: x.f.ids[3]}) || note.Reason != reason ||
		!note.Cutoff.Equal(cutoff) || !note.ObservedAt.Equal(observed) || note.SourcesTried != tried || note.Next != p2p.NileVerifyAncestor {
		t.Fatalf("expected a neutral local recheck with the fixed cutoff: %+v detail=%+v", p, note)
	}
	return note
}

func wantNileBoundedEvidenceWait(t *testing.T, p p2p.NileSourceReport, cutoff time.Time) {
	t.Helper()
	if p.Stage != p2p.NileSourceAnnouncementEvidenceWait || p.Source != (p2p.NileSyncSource{}) || p.Choice != nil ||
		!p.Until.Equal(cutoff) || p.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("failed request did not give the event loop a fixed next wake: %+v", p)
	}
}

func TestNileBoundedAnnouncementFirstRoundRecheck(t *testing.T) {
	for _, mode := range []string{"disconnect", "timeout", "exhausted", "backup", "quiet"} {
		t.Run(mode, func(t *testing.T) {
			x, due := newNileBoundedAnnouncementFixture(t)
			c, f := x.coord, x.f
			if mode == "quiet" {
				f.now = due
				wantNileIdleRecheck(t, c.Poll(), x.current.local, due, p2p.NileIdleNoSuccessor)
				return
			}
			cutoff := startNileBoundedRound(t, x)
			if mode == "backup" || mode == "exhausted" {
				x.announceBackup(t)
			}
			if mode == "disconnect" {
				if err := c.Disconnect(x.a); err != nil {
					t.Fatal(err)
				}
			} else {
				f.now = x.first.Deadline
			}
			mid := c.Poll()
			if mode == "backup" || mode == "exhausted" {
				if mid.Stage != p2p.NileSourceAnnouncementRetry || !mid.Until.Equal(cutoff) || mid.Source != x.b {
					t.Fatalf("lost B's timely same-ID offer: %+v", mid)
				}
				x.claimB(t, cutoff)
				if mode == "backup" {
					point := p2p.NileChainPoint{Number: 3, ID: f.ids[3]}
					raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
					h := takeNileAnnouncementForConsumer(t, x.sourceFixture, x.b, raw, point)
					t.Logf("backup tried A and B, announced=%x from=%+v cutoff=%s consumer_until=%s requests=2 handoffs=1",
						point.ID, h.Batch.Source, cutoff.UTC(), h.ResultDue.UTC())
					return
				}
				if err := c.Disconnect(x.b); err != nil {
					t.Fatal(err)
				}
				mid = c.Poll()
			}
			observed, reason, tried := cutoff.Add(time.Hour), p2p.NileAnnouncementRetryExpired, 1
			if mode == "exhausted" {
				observed, reason, tried = f.now, p2p.NileAnnouncementRetryExhausted, 2
				wantNileBoundedRoundStop(t, x, mid, cutoff, observed, reason, tried)
			} else {
				wantNileBoundedEvidenceWait(t, mid, cutoff)
			}
			f.now = cutoff.Add(time.Hour)
			late := c.Poll()
			t.Logf("%s local=%s point=3/%x has_wake=%t wake=%s cutoff=%s late_stage=%s late_last=%s late_choice=%t",
				mode, nileViewSummary(x.current.local), f.ids[3], !mid.Until.IsZero(), mid.Until.UTC(), cutoff.UTC(), late.Stage, late.Last.Kind, late.Choice != nil)
			wantNileBoundedRoundStop(t, x, late, cutoff, observed, reason, tried)
			if next := c.Poll(); next != late {
				t.Fatalf("poll after a local stop reissued work or changed the diagnostic: %+v", next)
			}
		})
	}
}

func TestNileBoundedAnnouncementCutoffMessageAndPollOrdering(t *testing.T) {
	for _, order := range []string{"poll_first", "announcement_first"} {
		for _, offset := range []struct {
			name string
			by   time.Duration
		}{{"before", -time.Nanosecond}, {"at", 0}, {"after", time.Nanosecond}} {
			t.Run(order+"/"+offset.name, func(t *testing.T) {
				x, _ := newNileBoundedAnnouncementFixture(t)
				c, f := x.coord, x.f
				cutoff := startNileBoundedRound(t, x)
				if err := c.Disconnect(x.a); err != nil {
					t.Fatal(err)
				}
				f.now = cutoff.Add(offset.by)
				if order == "poll_first" {
					p := c.Poll()
					if offset.by < 0 {
						wantNileBoundedEvidenceWait(t, p, cutoff)
					} else {
						wantNileBoundedRoundStop(t, x, p, cutoff, f.now, p2p.NileAnnouncementRetryExpired, 1)
					}
				}
				out, err := c.ReceiveWithKeepalive(x.b, x.packet)
				if out != (p2p.NileSessionMessages{}) {
					t.Fatalf("announcement restarted or auto-claimed a round: %+v", out)
				}
				if offset.by < 0 {
					if err != nil {
						t.Fatal(err)
					}
					if p := c.Poll(); p.Stage != p2p.NileSourceAnnouncementRetry || p.Source != x.b ||
						!p.Until.Equal(cutoff) || p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) {
						t.Fatalf("last timely offer was lost or extended the deadline: %+v", p)
					}
					wantNileKeepalivePong(t, c, x.b)
					f.now = cutoff // valid offer was not claimed before the cutoff
				} else if order == "poll_first" {
					wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
				} else {
					wantNileSyncError(t, err, p2p.NileAnnouncementRetryExpired, p2p.NileVerifyAncestor)
				}
				wantNileBoundedRoundStop(t, x, c.Poll(), cutoff, f.now, p2p.NileAnnouncementRetryExpired, 1)
				wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
				wantNileKeepaliveRejected(t, c, x.a, x.packet, p2p.NileSyncWrongSource)
				wantNileKeepaliveRejected(t, c, x.b, []byte{0x22, 0xc0}, p2p.NileSyncWrongSource)
				t.Logf("%s/%s cutoff=%s stop=%s anchor=%x candidate=%x revision=%d requests=1 handoffs=0 choices_after_stop=0",
					order, offset.name, cutoff.UTC(), f.now.UTC(), x.current.local.Head.ID, f.ids[3], x.current.local.Revision)
			})
		}
	}
}

func TestNileBoundedAnnouncementBackupIsExplicitAndConsumerKeepsControl(t *testing.T) {
	for _, order := range []string{"poll_first", "announcement_first"} {
		t.Run(order, func(t *testing.T) {
			x, _ := newNileBoundedAnnouncementFixture(t)
			c, f := x.coord, x.f
			cutoff := startNileBoundedRound(t, x)
			// B advertises for the first time at A's request deadline,
			// after which local readiness must not depend on event order.
			f.now = x.first.Deadline
			if order == "poll_first" {
				wantNileBoundedEvidenceWait(t, c.Poll(), cutoff)
			}
			x.announceBackup(t)
			p := c.Poll()
			if p.Stage != p2p.NileSourceAnnouncementRetry || p.Source != x.b || !p.Until.Equal(cutoff) ||
				p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("backup could not be claimed explicitly before the cutoff: %+v", p)
			}
			req := x.claimB(t, cutoff)
			f.now = cutoff.Add(-time.Nanosecond)
			point := p2p.NileChainPoint{Number: 3, ID: f.ids[3]}
			raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
			wantNileKeepaliveRejected(t, c, x.a, raw, p2p.NileSyncWrongSource)
			h := takeNileAnnouncementForConsumer(t, x.sourceFixture, x.b, raw, point)
			f.now = cutoff
			if p := c.Poll(); p.Stage != p2p.NileSourceConsumer || p.Choice != nil ||
				p.Progress != (p2p.NileFetchProgress{AwaitingConsumer: true}) || !p.Until.Equal(h.ResultDue) {
				t.Fatalf("the local round cutoff interrupted a valid consumer handoff: %+v", p)
			}
			f.now = h.ResultDue
			if p := c.Poll(); p.Stage != p2p.NileSourceAnnouncementReview || p.Choice != nil || p.Last.Kind != p2p.NileStopConsumer {
				t.Fatalf("unconfirmed handoff did not remain under P12 review: %+v", p)
			}
			wantNileConsumerBlocked(t, c)
			wantNileConsumerReportRejected(t, c, h.Receipt)
			t.Logf("%s offer exactly at A deadline, B fetch=%x B cutoff=%s handoff_due=%s local=%s requested=2 handoffs=1",
				order, req.Message, cutoff.UTC(), h.ResultDue.UTC(), nileViewSummary(x.current.local))
		})
	}
}

func TestNileBoundedAnnouncementClippedBackupCutoffIsLocal(t *testing.T) {
	for _, order := range []string{"poll_first", "block_first"} {
		t.Run(order, func(t *testing.T) {
			x, _ := newNileBoundedAnnouncementFixture(t)
			c, f := x.coord, x.f
			cutoff := startNileBoundedRound(t, x)
			x.announceBackup(t)
			f.now = cutoff.Add(-time.Nanosecond)
			req := x.claimB(t, cutoff) // the local window caps B to a nanosecond
			f.now = cutoff
			if order == "poll_first" {
				wantNileBoundedRoundStop(t, x, c.Poll(), cutoff, f.now, p2p.NileAnnouncementRetryExpired, 2)
			}
			raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
			out, err := c.ReceiveWithKeepalive(x.b, raw)
			if out != (p2p.NileSessionMessages{}) {
				t.Fatalf("a block at the local cutoff revived the round: %+v", out)
			}
			if order == "poll_first" {
				wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			} else {
				wantNileSyncError(t, err, p2p.NileAnnouncementRetryExpired, p2p.NileVerifyAncestor)
			}
			wantNileBoundedRoundStop(t, x, c.Poll(), cutoff, f.now, p2p.NileAnnouncementRetryExpired, 2)
			if batch, err := c.TakeAnnouncedCandidate(x.b); batch != nil || err == nil {
				t.Fatalf("late block became a consumer obligation: %+v, %v", batch, err)
			}
			t.Logf("%s B deadline=%s block_at=%s requested=2 handoffs=0 local=%s", order, req.Deadline.UTC(), f.now.UTC(), nileViewSummary(x.current.local))
		})
	}
}

func TestNileBoundedAnnouncementExplicitHistoryAfterRecheck(t *testing.T) {
	for _, mode := range []string{"cutoff", "stale_poll", "stale_message"} {
		t.Run(mode, func(t *testing.T) {
			x, _ := newNileBoundedAnnouncementFixture(t)
			c, f := x.coord, x.f
			initial := x.current.local
			cutoff := startNileBoundedRound(t, x)
			if err := c.Disconnect(x.a); err != nil {
				t.Fatal(err)
			}
			f.now = cutoff.Add(-time.Nanosecond)
			wantNileBoundedEvidenceWait(t, c.Poll(), cutoff)
			old := nileAnnouncementWire(1, f.ids[2][:])
			if msg, err := c.ReceiveWithKeepalive(x.b, old); err != nil || msg != (p2p.NileSessionMessages{}) {
				t.Fatalf("an already known ID triggered work: %+v, %v", msg, err)
			}
			wantNileKeepalivePong(t, c, x.b)
			wantNileKeepaliveRejected(t, c, x.a, x.packet, p2p.NileSyncWrongSource)
			wantNileBoundedEvidenceWait(t, c.Poll(), cutoff)
			f.now = cutoff
			if mode == "cutoff" {
				wantNileKeepaliveRejected(t, c, x.b, []byte{0x22, 0xc0}, p2p.NileAnnouncementRetryExpired)
				wantNileBoundedRoundStop(t, x, c.Poll(), cutoff, f.now, p2p.NileAnnouncementRetryExpired, 1)
			} else {
				x.current.current++ // the pinned proof just stopped being current
				if mode == "stale_message" {
					out, err := c.ReceiveWithKeepalive(x.b, x.packet)
					wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
					if out != (p2p.NileSessionMessages{}) {
						t.Fatalf("stale source created work at cutoff: %+v", out)
					}
				}
				p := c.Poll()
				wantNileViewError(t, p.Last.Err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
				if p.Stage != p2p.NileSourcePaused || p.Last.Kind != p2p.NileStopLocal || p.Choice != nil {
					t.Fatalf("stale view did not take priority over window timeout: %+v", p)
				}
				x.current = freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 2)
				assertNileTransitionViewUnchanged(t, x.current)
			}
			wantNileKeepaliveRejected(t, c, x.b, x.packet, p2p.NileSyncWrongSource)
			if p := c.Poll(); p.Choice != nil || p.Stage != p2p.NileSourcePaused {
				t.Fatalf("late events automatically moved into history: %+v", p)
			}
			c.Resume()
			choice := x.choose(t, x.b.Peer)
			oldHello, err := c.Attach(choice, x.b, localHelloFixtureEndpoint(), localHelloStartMillis)
			wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
			if oldHello != nil {
				t.Fatal("retired live connection was recycled as history")
			}
			fresh := x.attach(t, choice, 31).Source
			r := bufferNileHistoryGuardFixture(t, x.sourceFixture, fresh, 2, 3)
			h := takeNileGuardedHistoryFixture(t, x.sourceFixture, fresh, 3, 3)
			if r.Source != fresh || h.Batch.Anchor != x.current.local.Head || len(h.Batch.Blocks) != 1 ||
				h.Batch.Blocks[0].ID != f.ids[3] || c.Poll().Progress.BufferedBytes != 0 {
				t.Fatalf("new history didn't exclusively fetch the missing successor from #2: %+v", h)
			}
			unverified, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
			if err != nil || unverified.Status != p2p.NileHistoryNeedsRecheck || unverified.Local != x.current.local {
				t.Fatalf("timeout fallback bypassed P16 outcome verification: %+v, %v", unverified, err)
			}
			wantNileGuardPending(t, c, fresh)
			t.Logf("%s original=%s restored=%s history_fetch=%x prefix_anchor=%x successor=%x choices=2 HELLOs=4 announcement_requests=1 history_requests=1 handoffs=1",
				mode, nileViewSummary(initial), nileViewSummary(x.current.local), r.Message, h.Batch.Anchor.ID, f.ids[3])
		})
	}
}

func TestNileBoundedAnnouncementLocalAbortDoesNotResetRound(t *testing.T) {
	x, _ := newNileBoundedAnnouncementFixture(t)
	cutoff := startNileBoundedRound(t, x)
	x.announceBackup(t)
	if err := x.coord.Cancel(x.a); err != nil {
		t.Fatal(err)
	}
	wantNileBoundedRoundStop(t, x, x.coord.Poll(), cutoff, x.f.now, p2p.NileAnnouncementRetryAborted, 1)
	wantNileAnnouncementNoRetry(t, x.coord, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	wantNileKeepaliveRejected(t, x.coord, x.b, x.packet, p2p.NileSyncWrongSource)
}

func TestNileBoundedAnnouncementDoesNotChangeLegacyRoundExpiry(t *testing.T) {
	for _, mode := range []string{"legacy_unlimited", "standalone_idle_recheck"} {
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c, f := x.coord, x.f
			assertNileTransitionViewUnchanged(t, x.current)
			if mode == "standalone_idle_recheck" {
				startNileIdleRecheck(t, x, x.opts.Sync.Timeout/2)
			} else {
				beginNileAnnouncements(t, x)
			}
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 19}
			b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 25}
			for _, src := range []p2p.NileSyncSource{a, b} {
				attachNileAnnouncer(t, x, src)
				admitNileAnnouncer(t, x, src)
			}
			xr := &nileAnnouncementRetryFixture{sourceFixture: x, a: a, b: b, packet: nileAnnouncementWire(1, f.ids[3][:])}
			cutoff := startNileBoundedRound(t, xr)
			if err := c.Disconnect(a); err != nil {
				t.Fatal(err)
			}
			f.now = cutoff
			p := c.Poll()
			if p.Stage != p2p.NileSourceAnnouncements || p.Choice != nil || !p.Until.IsZero() {
				t.Fatalf("P21-specific failed-round policy leaked into the original mode: %+v", p)
			}
			wantNileAnnouncementNoRetry(t, c, p2p.NileAnnouncementRetryExpired, p2p.NileVerifyAncestor)
			req := fetchNileAnnouncement(t, x, b, xr.packet, f.ids[3]) // original manual/late fresh path remains
			if !req.Deadline.Equal(cutoff.Add(x.opts.Sync.Timeout)) {
				t.Fatalf("original policy could not begin a fresh round: %+v", req)
			}
			t.Logf("%s legacy cutoff allowed a fresh packet; previous_cutoff=%s new_deadline=%s requests=2 handoffs=0",
				mode, cutoff.UTC(), req.Deadline.UTC())
		})
	}
}
