package p2p_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

type nileHandoffEvidenceObservation struct {
	status, reported string
	source           p2p.NileSyncSource
	fromRevision     uint64
	parent, point    p2p.NileChainPoint
	viewChecked      bool
	local            p2p.NileChainSnapshot
	next             p2p.NileAdmissionAction
}

func historyEvidenceObservation(r p2p.NileHistoryGuardResolution) nileHandoffEvidenceObservation {
	var point p2p.NileChainPoint
	if len(r.Points) == 1 {
		point = r.Points[0]
	}
	return nileHandoffEvidenceObservation{string(r.Status), string(r.Reported), r.Source, r.FromRevision,
		r.Anchor, point, r.ViewChecked, r.Local, r.Next}
}

func liveEvidenceObservation(r p2p.NileAnnouncementResolution) nileHandoffEvidenceObservation {
	return nileHandoffEvidenceObservation{string(r.Status), string(r.Reported), r.Source, r.FromRevision,
		r.Parent, r.Candidate, r.ViewChecked, r.Local, r.Next}
}

type nileHandoffEvidenceFixture struct {
	*nileTailRevisionFixture
	live         bool
	discredited  *localHelloViewFixture
	source       p2p.NileSyncSource
	history      p2p.NileHistoryHandoffReceipt
	announcement p2p.NileAnnouncementReceipt
}

func newNileHandoffEvidenceFixture(t *testing.T, live bool) *nileHandoffEvidenceFixture {
	t.Helper()
	x := &nileHandoffEvidenceFixture{nileTailRevisionFixture: newNileTailRevisionFixture(t), live: live}
	x.opts.Sync.MaxHeight = 6 // leave room to verify the actual continuation request
	var err error
	x.coord, err = p2p.NewNileGuardedHistoryCoordinator([]string{"fixture-A", "fixture-B"}, x.opts,
		func() time.Time { return x.f.now }, func() (p2p.NileHelloChainView, error) {
			x.acquired++
			return x.current, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	c := x.coord
	a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
	x.begin(t, a, 1, true)
	x.discredit(t, a)
	x.discredited = x.current
	x.current = x.viewAt(43)
	assertNileTransitionViewUnchanged(t, x.current)
	x.source = p2p.NileSyncSource{Peer: a.Peer, Connection: 47}
	if live {
		if err := c.StartAnnouncementsWithIdleRecheck(4 * time.Second); err != nil {
			t.Fatal(err)
		}
		x.attachLive(t, x.source, 43)
		peer := nileTailInventoryPeer(t, x.sourceFixture, 1, x.head)
		if out, err := c.Receive(x.source, helloBytes(t, peer)); err != nil || out != (p2p.NileSourceMessages{}) {
			t.Fatalf("announcement HELLO did not admit the fresh connection: %+v, %v", out, err)
		}
		fetchNileAnnouncement(t, x.sourceFixture, x.source, nileAnnouncementWire(1, x.next.ID[:]), x.next.ID)
		x.announcement = takeNileAnnouncementForConsumer(t, x.sourceFixture, x.source, x.raw, x.next).Receipt
	} else {
		c.Resume()
		x.attach(t, x.choose(t, a.Peer), x.source.Connection)
		x.begin(t, x.source, 0, false)
		requireSourceFetch(t, c, x.source, x.inventory, [][32]byte{x.next.ID})
		if out, err := c.ReceiveWithKeepalive(x.source, x.raw); err != nil || out != (p2p.NileSessionMessages{}) {
			t.Fatalf("valid guarded #5 did not reach the checked buffer: %+v, %v", out, err)
		}
		h, err := c.TakeGuardedHistoryBatch(x.source)
		if err != nil || h == nil || h.Batch == nil || h.Batch.Source != x.source || h.Batch.ViewRevision != 43 ||
			h.Batch.Anchor != x.head || len(h.Batch.Blocks) != 1 || h.Batch.Blocks[0].ID != x.next.ID {
			t.Fatalf("history handoff at the fresh binding: %+v, %v", h, err)
		}
		x.history = h.Receipt
		h, err = c.TakeGuardedHistoryBatch(x.source)
		wantNileSyncError(t, err, p2p.NileHistoryGuardPending, p2p.NileIgnoreSyncMessage)
		if h != nil {
			t.Fatal("replayed the original guarded candidate")
		}
	}
	return x
}

func (x *nileHandoffEvidenceFixture) attachLive(t *testing.T, src p2p.NileSyncSource, revision uint64) {
	t.Helper()
	hello, err := x.coord.AttachAnnouncer(src, localHelloFixtureEndpoint(), localHelloStartMillis)
	if err != nil || hello == nil || hello.Source != src || hello.ViewRevision != revision {
		t.Fatalf("live HELLO %+v: %+v, %v", src, hello, err)
	}
}

func (x *nileHandoffEvidenceFixture) useIncludedView(t *testing.T, revision uint64, solid int64) {
	t.Helper()
	v := x.viewAt(revision)
	v.local.Head, v.history[5], v.bodies[5] = x.next, x.next.ID, true
	v.local.Solid = p2p.NileChainPoint{Number: solid, ID: v.history[solid]}
	x.current = v
	assertNileTransitionViewUnchanged(t, v)
}

func (x *nileHandoffEvidenceFixture) recheck() (nileHandoffEvidenceObservation, error) {
	if x.live {
		r, err := x.coord.RecheckAnnouncementResult()
		return liveEvidenceObservation(r), err
	}
	r, err := x.coord.RecheckGuardedHistoryResult()
	return historyEvidenceObservation(r), err
}

func (x *nileHandoffEvidenceFixture) reportUnknown() (nileHandoffEvidenceObservation, error) {
	if x.live {
		r, err := x.coord.ReportAnnouncementResult(x.announcement, p2p.NileAnnouncementReportedUnknown)
		return liveEvidenceObservation(r), err
	}
	r, err := x.coord.ReportGuardedHistoryResult(x.history, p2p.NileHistoryReportedUnknown)
	return historyEvidenceObservation(r), err
}

func (x *nileHandoffEvidenceFixture) status() (nileHandoffEvidenceObservation, bool) {
	if x.live {
		r, ok := x.coord.AnnouncementHandoffStatus()
		return liveEvidenceObservation(r), ok
	}
	r, ok := x.coord.GuardedHistoryStatus()
	return historyEvidenceObservation(r), ok
}

func (x *nileHandoffEvidenceFixture) wantObservation(t *testing.T, got nileHandoffEvidenceObservation,
	historyStatus p2p.NileHistoryHandoffStatus, liveStatus p2p.NileAnnouncementStatus, checked bool, next p2p.NileAdmissionAction) {
	t.Helper()
	want := string(historyStatus)
	if x.live {
		want = string(liveStatus)
	}
	if got.status != want || got.viewChecked != checked || got.next != next || got.source != x.source ||
		got.fromRevision != 43 || got.parent != x.head || got.point != x.next {
		t.Fatalf("handoff lost its result, binding or next action: got %+v want %s checked=%t next=%s", got, want, checked, next)
	}
	if recorded, ok := x.status(); !ok || recorded != got {
		t.Fatalf("stored result differs from the returned observation: %+v, %+v", recorded, got)
	}
	t.Logf("source=%+v from=%d attempted=%d #5=%x checked=%t result_revision=%d status=%s next=%s reported=%s",
		got.source, got.fromRevision, x.current.local.Revision, got.point.ID, checked, got.local.Revision, got.status, got.next, got.reported)
}

func (x *nileHandoffEvidenceFixture) wantUnverified(t *testing.T, got nileHandoffEvidenceObservation, err error, stale bool) {
	t.Helper()
	reason, action := p2p.NileInvalidLocalView, p2p.NileInspectLocalView
	if stale {
		reason, action = p2p.NileStaleLocalView, p2p.NileRefreshLocalView
	}
	wantNileViewError(t, err, reason, action)
	if !stale && (!strings.Contains(err.Error(), "handoff result verification blocked") ||
		!strings.Contains(err.Error(), "height 3") || !strings.Contains(err.Error(), "revision 41")) {
		t.Fatalf("lost discredited revision diagnostic: %v", err)
	}
	x.wantObservation(t, got, p2p.NileHistoryViewUnverified, p2p.NileAnnouncementViewUnverified, false, action)
	if got.local != (p2p.NileChainSnapshot{}) {
		t.Fatalf("an unchecked view was published: %+v", got)
	}
	x.coord.Resume()
	for i := 0; i < 3; i++ {
		p := x.coord.Poll()
		if p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) ||
			(p.Stage != p2p.NileSourceHistoryGuardReview && p.Stage != p2p.NileSourceAnnouncementReview) {
			t.Fatalf("recovery escaped observation or recheck: %+v", p)
		}
	}
}

func (x *nileHandoffEvidenceFixture) wantIncluded(t *testing.T, got nileHandoffEvidenceObservation, err error) {
	t.Helper()
	next := p2p.NileVerifyAncestor
	if x.live {
		next = p2p.NileOpenAnnouncementWindow
	}
	if err != nil || got.local != x.current.local {
		t.Fatalf("included result was not verified on the independent view: %+v, %v", got, err)
	}
	x.wantObservation(t, got, p2p.NileHistoryIncluded, p2p.NileAnnouncementCanonicalIncluded, true, next)
}

func (x *nileHandoffEvidenceFixture) wantLateReportRejected(t *testing.T) {
	t.Helper()
	reason := p2p.NileHistoryGuardBadReceipt
	if x.live {
		reason = p2p.NileAnnouncementBadReceipt
	}
	before, ok := x.status()
	views := x.acquired
	_, err := x.reportUnknown()
	wantNileSyncError(t, err, reason, p2p.NileIgnoreSyncMessage)
	if after, remains := x.status(); before != after || ok != remains || x.acquired != views {
		t.Fatal("old report changed the retained decision or read a new view")
	}
}

func TestNileHandoffEvidenceDiscreditedRevisionNeverCertifiesResult(t *testing.T) {
	for _, live := range []bool{false, true} {
		mode := "history"
		if live {
			mode = "announcement"
		}
		t.Run(mode, func(t *testing.T) {
			x := newNileHandoffEvidenceFixture(t, live)
			c := x.coord
			// Same object and same rejected revision, with no receipt at all.
			x.current = x.discredited
			offset := len(x.current.reads)
			got, err := x.recheck()
			x.wantUnverified(t, got, err, false)
			if got.reported != "" || !slices.Equal(x.current.reads[offset:], []string{"snapshot", "revision:41"}) {
				t.Fatalf("unreported recheck used disputed rows or consumed a report: %+v, reads=%v", got, x.current.reads[offset:])
			}

			// A different object with the same identity falsely offers an
			// included candidate and a higher solid. Neither is evidence.
			x.useIncludedView(t, 41, 5)
			got, err = x.reportUnknown()
			x.wantUnverified(t, got, err, false)
			if got.reported != string(p2p.NileHistoryReportedUnknown) ||
				!slices.Equal(x.current.reads, []string{"snapshot", "revision:41"}) {
				t.Fatalf("did not retain just the one-time report: %+v reads=%v", got, x.current.reads)
			}
			x.wantLateReportRejected(t)

			x.useIncludedView(t, 44, 2)
			got, err = x.recheck()
			x.wantIncluded(t, got, err)
			if got.reported != string(p2p.NileHistoryReportedUnknown) {
				t.Fatal("trusted reconciliation lost the original report")
			}
			c.Resume()
			selected := x.choose(t, x.source.Peer)
			x.useIncludedView(t, 41, 5)
			got, err = x.recheck()
			x.wantUnverified(t, got, err, false)
			hello, err := c.Attach(selected, p2p.NileSyncSource{Peer: x.source.Peer, Connection: 61},
				localHelloFixtureEndpoint(), localHelloStartMillis)
			wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if hello != nil {
				t.Fatal("withdrawn recovery choice produced a HELLO")
			}

			x.useIncludedView(t, 41, 5)
			x.current.current = 45 // snapshot is now expired as well as discredited
			got, err = x.recheck()
			x.wantUnverified(t, got, err, true)
			if !slices.Equal(x.current.reads, []string{"snapshot", "revision:41"}) {
				t.Fatalf("expired view supplied rows: %v", x.current.reads)
			}

			x.useIncludedView(t, 46, 1)
			got, err = x.recheck()
			wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileInspectLocalView)
			x.wantObservation(t, got, p2p.NileHistorySolidConflict, p2p.NileAnnouncementFinalityConflict, true, p2p.NileInspectLocalView)
			c.Resume()
			if report := c.Poll(); report.Choice != nil || report.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("reliable solid point was lost: %+v", report)
			}
			x.useIncludedView(t, 7, 2) // newer evidence, not a numerical comparison
			got, err = x.recheck()
			x.wantIncluded(t, got, err)
			x.wantLateReportRejected(t)
			x.fetchOneSuccessor(t)
			x.wantLateReportRejected(t)
		})
	}
}

func (x *nileHandoffEvidenceFixture) fetchOneSuccessor(t *testing.T) {
	t.Helper()
	c := x.coord
	six := p2p.NileChainPoint{Number: 6, ID: syntheticNileID(6)}
	fresh := p2p.NileSyncSource{Peer: x.source.Peer, Connection: 67}
	if x.live {
		if err := c.StartAnnouncementsWithIdleRecheck(4 * time.Second); err != nil {
			t.Fatal(err)
		}
		x.attachLive(t, fresh, 7)
		peer := nileTailInventoryPeer(t, x.sourceFixture, 2, x.next)
		if out, err := c.Receive(fresh, helloBytes(t, peer)); err != nil || out != (p2p.NileSourceMessages{}) {
			t.Fatalf("continued announcement source: %+v, %v", out, err)
		}
		wantNileKeepaliveRejected(t, c, x.source, x.raw, p2p.NileSyncWrongSource)
		fetchNileAnnouncement(t, x.sourceFixture, fresh, nileAnnouncementWire(1, six.ID[:]), six.ID)
	} else {
		c.Resume()
		p := c.Poll()
		if p.Stage != p2p.NileSourceConnecting || p.Choice == nil {
			t.Fatalf("verified recovery did not select an eligible historical source: %+v", p)
		}
		fresh = x.attach(t, *p.Choice, fresh.Connection).Source
		peer := nileTailInventoryPeer(t, x.sourceFixture, 2, six)
		want := []p2p.NileChainPoint{x.current.local.Solid, x.head, x.next}
		beginNileTailInventory(t, x.sourceFixture, fresh, peer, false, want)
		wantNileKeepaliveRejected(t, c, x.source, x.raw, p2p.NileSyncWrongSource)
		reply := nileInventoryBytes([]nileWirePoint{{5, x.next.ID[:]}, {6, six.ID[:]}}, 0)
		requireSourceFetch(t, c, fresh, reply, [][32]byte{six.ID})
	}
	t.Logf("continued source=%+v rev=7 #5_requests=1 #5_handoffs=1 new_request_only=6/%x", fresh, six.ID)
}

func TestNileHandoffEvidenceWithdrawsRecoveryAtActualContinue(t *testing.T) {
	for _, mode := range []string{"history_attach", "announcement_to_history", "announcement_window", "announcement_attach"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileHandoffEvidenceFixture(t, mode != "history_attach")
			c := x.coord
			x.useIncludedView(t, 44, 2)
			got, err := x.recheck()
			x.wantIncluded(t, got, err)
			fresh := p2p.NileSyncSource{Peer: x.source.Peer, Connection: 61}
			var hello *p2p.NileLocalHello
			switch mode {
			case "history_attach", "announcement_to_history":
				c.Resume()
				choice := x.choose(t, fresh.Peer)
				x.useIncludedView(t, 41, 5)
				hello, err = c.Attach(choice, fresh, localHelloFixtureEndpoint(), localHelloStartMillis)
			case "announcement_window":
				x.useIncludedView(t, 41, 5)
				err = c.StartAnnouncementsWithIdleRecheck(4 * time.Second)
			case "announcement_attach":
				if err := c.StartAnnouncementsWithIdleRecheck(4 * time.Second); err != nil {
					t.Fatal(err)
				}
				x.useIncludedView(t, 41, 5)
				hello, err = c.AttachAnnouncer(fresh, localHelloFixtureEndpoint(), localHelloStartMillis)
			}
			after, ok := x.status()
			if hello != nil || !ok {
				t.Fatalf("continuation accepted the disputed revision or lost the binding: %+v, %+v, %v", hello, after, err)
			}
			x.wantUnverified(t, after, err, false)
			x.wantLateReportRejected(t)
			x.useIncludedView(t, 7, 2)
			got, err = x.recheck()
			x.wantIncluded(t, got, err)
			t.Logf("%s: refused HELLO/work on rev41, reauthorized only with explicit independent recheck; #5 handoffs=1 new requests=0", mode)
		})
	}
}
