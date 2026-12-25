package p2p_test

import (
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func newNileAnnouncementEvidenceFixture(t *testing.T, viaBackup bool) (*nileAnnouncementRetryFixture, *p2p.NileAnnouncedCandidate) {
	t.Helper()
	x := newSourceFixture(t, 2)
	assertNileAnnouncementViewUnchanged(t, x.current)
	x.opts.Sync.MaxHeight = 4
	c, err := p2p.NewNileSourceCoordinator([]string{"fixture-A", "fixture-B"}, x.opts, func() time.Time { return x.f.now },
		func() (p2p.NileHelloChainView, error) {
			x.acquired++
			return x.current, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	x.coord = c
	beginNileAnnouncements(t, x)
	a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
	b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 25}
	attachNileAnnouncer(t, x, a)
	admitNileAnnouncer(t, x, a)
	if viaBackup {
		attachNileAnnouncer(t, x, b)
		admitNileAnnouncer(t, x, b)
	}
	packet := nileAnnouncementWire(1, x.f.ids[3][:])
	f := &nileAnnouncementRetryFixture{sourceFixture: x, a: a, b: b, packet: packet,
		first: fetchNileAnnouncement(t, x, a, packet, x.f.ids[3])}
	return f, handoffNileConsumerFixture(t, f, viaBackup)
}

func assertNileAnnouncementViewUnchanged(t *testing.T, v *localHelloViewFixture) {
	t.Helper()
	local, ids, bodies := v.local, maps.Clone(v.history), maps.Clone(v.bodies)
	t.Cleanup(func() {
		if v.local != local || !maps.Equal(v.history, ids) || !maps.Equal(v.bodies, bodies) {
			t.Fatalf("announcement recovery wrote to %s", nileViewSummary(local))
		}
	})
}

func announcementEvidenceView(x *sourceFixture, revision uint64, solid, head int64) *localHelloViewFixture {
	v := newLocalHelloView(x.f.ids, 0, solid, head)
	v.local.Revision, v.current = revision, revision
	return v
}

func TestNileAnnouncementRemembersVerifiedSolid(t *testing.T) {
	for _, mode := range []string{"same_solid", "advance", "regress", "regress_after_read_error", "unchanged_revision"} {
		t.Run(mode, func(t *testing.T) {
			x, h := newNileAnnouncementEvidenceFixture(t, false)
			c, initial := x.coord, x.current.local
			x.current = announcementEvidenceView(x.sourceFixture, 42, 2, 2)
			assertNileAnnouncementViewUnchanged(t, x.current)
			first, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedUnknown)
			if err != nil || !first.ViewChecked || first.Status != p2p.NileAnnouncementUncertain || first.Local.Solid.ID != x.f.ids[2] {
				t.Fatalf("first read did not observe #2 solid with #3 unresolved: %+v, %v", first, err)
			}
			wantNileConsumerBlocked(t, c)
			if mode == "regress_after_read_error" {
				x.current = announcementEvidenceView(x.sourceFixture, 43, 2, 3)
				delete(x.current.history, 2)
				assertNileAnnouncementViewUnchanged(t, x.current)
				result, err := c.RecheckAnnouncementResult()
				wantNileViewError(t, err, p2p.NileMissingHistory, p2p.NileInspectLocalView)
				if result.Status != p2p.NileAnnouncementHistoryMissing {
					t.Fatalf("wrong missing-history disposition: %+v", result)
				}
			}
			revision, solid := uint64(44), int64(2)
			switch mode {
			case "advance":
				solid = 3
			case "regress", "regress_after_read_error":
				solid = 1
			case "unchanged_revision":
				revision = 42
			}
			x.current = announcementEvidenceView(x.sourceFixture, revision, solid, 3)
			assertNileAnnouncementViewUnchanged(t, x.current)
			r, err := c.RecheckAnnouncementResult()
			windowErr := c.StartAnnouncements()
			t.Logf("%s start=%s checked=%s next=%s status=%s err=%v window=%v requests=1 handoffs=1",
				mode, nileViewSummary(initial), nileViewSummary(first.Local), nileViewSummary(x.current.local), r.Status, err, windowErr)
			if mode == "same_solid" || mode == "advance" {
				wantNileCanonicalInclusion(t, r, err, h.Batch.Source, initial, x.current.local, p2p.NileChainPoint{Number: 3, ID: x.f.ids[3]})
				if windowErr != nil {
					t.Fatalf("consistent view could not open the window: %v", windowErr)
				}
				return
			}
			status, reason := p2p.NileAnnouncementFinalityConflict, p2p.NileSolidConflict
			if mode == "unchanged_revision" {
				status, reason = p2p.NileAnnouncementViewUnverified, p2p.NileInvalidLocalView
			}
			wantNileViewError(t, err, reason, p2p.NileInspectLocalView)
			wantNileSyncError(t, windowErr, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			if r.Status != status || r.Next != p2p.NileInspectLocalView {
				t.Fatalf("contradictory view allowed an announcement window: %+v, %v, %v", r, err, windowErr)
			}
			wantNileConsumerBlocked(t, c)
		})
	}
}

func TestNileAnnouncementEvidenceBlocksLateReportsAfterCheckedConflict(t *testing.T) {
	for _, mode := range []string{"different_solid_id", "snapshot_row_conflict", "nonadjacent_token_reuse"} {
		t.Run(mode, func(t *testing.T) {
			x, h := newNileAnnouncementEvidenceFixture(t, false)
			c := x.coord
			x.current = announcementEvidenceView(x.sourceFixture, 42, 2, 2)
			assertNileAnnouncementViewUnchanged(t, x.current)
			first, err := c.RecheckAnnouncementResult() // Leave the receipt unused and timely.
			if err != nil || first.Status != p2p.NileAnnouncementWaitingResult || !first.ViewChecked || first.Reported != "" {
				t.Fatalf("no checked solid from the unreported handoff: %+v, %v", first, err)
			}
			bad := announcementEvidenceView(x.sourceFixture, 43, 2, 3)
			status, reason := p2p.NileAnnouncementFinalityConflict, p2p.NileSolidConflict
			switch mode {
			case "different_solid_id":
				bad.local.Solid.ID[31] ^= 1
				bad.history[2] = bad.local.Solid.ID
			case "snapshot_row_conflict":
				bad = announcementEvidenceView(x.sourceFixture, 42, 2, 2)
				wrong := bad.local.Solid.ID
				wrong[31] ^= 1
				bad.history[2] = wrong
				status, reason = p2p.NileAnnouncementViewUnverified, p2p.NileInvalidLocalView
			case "nonadjacent_token_reuse":
				fork := announcementEvidenceView(x.sourceFixture, 9, 2, 3)
				fork.local.Head.ID[31] ^= 1
				fork.history[3] = fork.local.Head.ID
				assertNileAnnouncementViewUnchanged(t, fork)
				x.current = fork
				r, err := c.RecheckAnnouncementResult()
				if err != nil || r.Status != p2p.NileAnnouncementFork || !r.ViewChecked || r.Reported != "" {
					t.Fatalf("an unfinalized fork at a different revision rewrote finality: %+v, %v", r, err)
				}
				wantNileConsumerBlocked(t, c)
				t.Logf("checked unfinalized fork: %s reads=%v", nileViewSummary(fork.local), fork.reads)
				bad = announcementEvidenceView(x.sourceFixture, 42, 2, 3)
				status, reason = p2p.NileAnnouncementViewUnverified, p2p.NileInvalidLocalView
			}
			assertNileAnnouncementViewUnchanged(t, bad)
			x.current = bad
			r, err := c.RecheckAnnouncementResult()
			wantNileViewError(t, err, reason, p2p.NileInspectLocalView)
			if r.Status != status || r.Next != p2p.NileInspectLocalView || r.ViewChecked != (status == p2p.NileAnnouncementFinalityConflict) {
				t.Fatalf("wrong resolution for a checked conflict: %+v", r)
			}
			if mode == "nonadjacent_token_reuse" && !slices.Equal(bad.reads, []string{"snapshot", "revision:42"}) {
				t.Fatalf("compared rows on a reused revision: %v", bad.reads)
			}
			// A caller changing the fixture view does not clear the conflict.
			x.current = announcementEvidenceView(x.sourceFixture, 7, 2, 3)
			assertNileAnnouncementViewUnchanged(t, x.current)
			if !x.f.now.Before(h.ResultDue) {
				t.Fatal("receipt had already timed out instead of being revoked")
			}
			wantNileConsumerReportRejected(t, c, h.Receipt)
			for i := 0; i < 3; i++ {
				wantNileConsumerBlocked(t, c)
				p := c.Poll()
				if p.Stage != p2p.NileSourceAnnouncementReview || !p.Until.IsZero() || p.Last.Err != err {
					t.Fatalf("poll changed the conflict or reopened a receipt: %+v", p)
				}
			}
			if len(x.current.reads) != 0 {
				t.Fatalf("a late report or Poll ran implicit reconciliation: %v", x.current.reads)
			}
			good, err := c.RecheckAnnouncementResult()
			if err != nil || good.Status != p2p.NileAnnouncementCanonicalIncluded || good.Reported != "" ||
				good.Local != x.current.local || c.Poll().Choice != nil {
				t.Fatalf("independent compatible recheck did not prove the candidate: %+v, %v", good, err)
			}
			t.Logf("%s checked=%s rejected=%s reads=%v restored=%s requests=1 handoffs=1 rechecks=%d choices=0",
				mode, nileViewSummary(first.Local), nileViewSummary(bad.local), bad.reads, nileViewSummary(good.Local), x.acquired-1)
		})
	}
}

func TestNileAnnouncementEvidenceDoesNotAdoptUnverifiedSolid(t *testing.T) {
	for _, mode := range []string{"missing_checkpoint", "high_row_missing", "high_row_wrong", "read_error", "revision_lost_after_rows"} {
		t.Run(mode, func(t *testing.T) {
			x, h := newNileAnnouncementEvidenceFixture(t, false)
			c := x.coord
			x.current = announcementEvidenceView(x.sourceFixture, 42, 2, 2)
			first, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedUnknown)
			if err != nil || first.Status != p2p.NileAnnouncementUncertain || !first.ViewChecked {
				t.Fatalf("fixture did not record its initial checkpoint: %+v, %v", first, err)
			}
			_, p4 := nileConsumerNextBlock(t, x.f.ids)
			bad := announcementEvidenceView(x.sourceFixture, 43, 2, 3)
			bad.local.Head, bad.local.Solid = p4, p4
			bad.history[4], bad.bodies[4] = p4.ID, true
			status, next := p2p.NileAnnouncementViewUnverified, p2p.NileInspectLocalView
			var reason p2p.NileAdmissionReason
			switch mode {
			case "missing_checkpoint":
				delete(bad.history, 2)
				status, reason = p2p.NileAnnouncementHistoryMissing, p2p.NileMissingHistory
			case "high_row_missing":
				delete(bad.history, 4)
				status, reason = p2p.NileAnnouncementHistoryMissing, p2p.NileMissingHistory
			case "high_row_wrong":
				wrong := p4.ID
				wrong[31] ^= 1
				bad.history[4] = wrong
				reason = p2p.NileInvalidLocalView
			case "read_error":
				bad.lookupErr = errors.New("fixture canonical index unavailable")
				reason = p2p.NileLocalReadFailed
			case "revision_lost_after_rows":
				bad.beforeCheck = func() { bad.current++ }
				reason, next = p2p.NileStaleLocalView, p2p.NileRefreshLocalView
			}
			assertNileAnnouncementViewUnchanged(t, bad)
			x.current = bad
			out, err := c.RecheckAnnouncementResult()
			wantNileViewError(t, err, reason, next)
			if out.Status != status || out.Next != next {
				t.Fatalf("view without the required rows or current revision became a checkpoint: %+v", out)
			}
			wantNileConsumerBlocked(t, c)
			x.current = announcementEvidenceView(x.sourceFixture, 7, 2, 3)
			assertNileAnnouncementViewUnchanged(t, x.current)
			good, err := c.RecheckAnnouncementResult()
			if err != nil || good.Status != p2p.NileAnnouncementCanonicalIncluded || good.Local != x.current.local || c.Poll().Choice != nil {
				t.Fatalf("unverified high data raised the floor or released the old candidate: %+v, %v", good, err)
			}
			t.Logf("%s checked=%s rejected=%s reads=%v restored=%s requests=1 handoffs=1 rechecks=3 choices=0",
				mode, nileViewSummary(first.Local), nileViewSummary(bad.local), bad.reads, nileViewSummary(good.Local))
		})
	}
}

func TestNileAnnouncementEvidenceSurvivesBackupAndTimeout(t *testing.T) {
	x, h := newNileAnnouncementEvidenceFixture(t, true)
	c := x.coord
	if h.Batch.Source != x.b || x.f.now != x.first.Deadline {
		t.Fatal("fixture did not hand off on B after A's exact timeout")
	}
	x.current = announcementEvidenceView(x.sourceFixture, 42, 2, 2)
	assertNileAnnouncementViewUnchanged(t, x.current)
	first, err := c.RecheckAnnouncementResult()
	if err != nil || first.Status != p2p.NileAnnouncementWaitingResult || !first.ViewChecked {
		t.Fatalf("failed to learn local solid #2 without settling B's consumer: %+v, %v", first, err)
	}
	x.f.now = h.ResultDue
	if stop := c.Poll(); stop.Stage != p2p.NileSourceAnnouncementReview || stop.Choice != nil ||
		stop.Progress != (p2p.NileFetchProgress{}) || stop.Last.Kind != p2p.NileStopConsumer || !stop.Until.IsZero() {
		t.Fatalf("B's consumer timeout became retry or progress: %+v", stop)
	}
	x.current = announcementEvidenceView(x.sourceFixture, 43, 1, 3)
	assertNileAnnouncementViewUnchanged(t, x.current)
	bad, err := c.RecheckAnnouncementResult()
	wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileInspectLocalView)
	if bad.Status != p2p.NileAnnouncementFinalityConflict || bad.Source != x.b || bad.Candidate.ID != x.f.ids[3] {
		t.Fatalf("backup or timeout forgot the checked solid or replaced the candidate: %+v", bad)
	}
	wantNileConsumerReportRejected(t, c, h.Receipt)
	wantNileConsumerBlocked(t, c)
	t.Logf("A timeout then B handoff/consumer timeout: checked=%s rejected=%s A_requests=1 B_requests=1 handoffs=1 rechecks=2 choices=0",
		nileViewSummary(first.Local), nileViewSummary(bad.Local))
}

func TestNileAnnouncementEvidenceChecksWindowAndHelloRecovery(t *testing.T) {
	for _, mode := range []string{"before_window", "before_live_hello", "before_history_hello", "stale_history_reader", "provisional_window_stale"} {
		t.Run(mode, func(t *testing.T) {
			x, h := newNileAnnouncementEvidenceFixture(t, false)
			c := x.coord
			x.current = announcementEvidenceView(x.sourceFixture, 42, 2, 2)
			part, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedUnknown)
			if err != nil || part.Status != p2p.NileAnnouncementUncertain || !part.ViewChecked {
				t.Fatalf("could not establish checkpoint: %+v, %v", part, err)
			}
			x.current = announcementEvidenceView(x.sourceFixture, 43, 2, 3)
			assertNileAnnouncementViewUnchanged(t, x.current)
			approved, err := c.RecheckAnnouncementResult()
			if err != nil || approved.Status != p2p.NileAnnouncementCanonicalIncluded || c.Poll().Choice != nil {
				t.Fatalf("verified inclusion implicitly started work or failed: %+v, %v", approved, err)
			}
			bad := announcementEvidenceView(x.sourceFixture, 44, 1, 3)
			status, reason, next := p2p.NileAnnouncementFinalityConflict, p2p.NileSolidConflict, p2p.NileInspectLocalView
			if mode == "before_live_hello" {
				// All advertised boundaries and the revision still match. The
				// original #1 solid has changed in an interior index row.
				bad = announcementEvidenceView(x.sourceFixture, 43, 2, 3)
				wrong := x.f.ids[1]
				wrong[31] ^= 1
				bad.history[1] = wrong
			} else if mode == "stale_history_reader" {
				bad = announcementEvidenceView(x.sourceFixture, 43, 2, 3)
				bad.current++
				status, reason, next = p2p.NileAnnouncementViewUnverified, p2p.NileStaleLocalView, p2p.NileRefreshLocalView
			} else if mode == "provisional_window_stale" {
				bad = x.current
				status, reason, next = p2p.NileAnnouncementViewUnverified, p2p.NileStaleLocalView, p2p.NileRefreshLocalView
			}
			assertNileAnnouncementViewUnchanged(t, bad)
			var failedHello *p2p.NileLocalHello
			failed := p2p.NileSyncSource{Peer: x.a.Peer, Connection: 51}
			choices := 0
			switch mode {
			case "before_window":
				x.current = bad
				err = c.StartAnnouncements()
			case "before_live_hello":
				beginNileAnnouncements(t, x.sourceFixture)
				x.current = bad
				failedHello, err = c.AttachAnnouncer(failed, localHelloFixtureEndpoint(), localHelloStartMillis)
			case "provisional_window_stale":
				beginNileAnnouncements(t, x.sourceFixture)
				bad.current++ // The window is still holding the same reader.
				err = c.Poll().Last.Err
			default:
				c.Resume()
				choice := x.choose(t, x.a.Peer)
				choices++
				x.current = bad
				failedHello, err = c.Attach(choice, failed, localHelloFixtureEndpoint(), localHelloStartMillis)
			}
			wantNileViewError(t, err, reason, next)
			if p := c.Poll(); failedHello != nil || p.Stage != p2p.NileSourceAnnouncementReview || p.Choice != nil ||
				p.Last.Kind != p2p.NileStopLocal || p.Last.Err != err {
				t.Fatalf("bad recovery released a HELLO, lost the reason, or blamed a peer: hello=%+v poll=%+v", failedHello, p)
			}
			failedReads := slices.Clone(bad.reads)
			observed, err := c.RecheckAnnouncementResult()
			wantNileViewError(t, err, reason, next)
			if observed.Status != status || observed.Next != next || observed.Candidate != approved.Candidate {
				t.Fatalf("local recovery error did not keep the original decision under review: %+v", observed)
			}
			// The old callbacks and control methods must not read this new
			// view until an independent recheck is explicitly requested.
			x.current = announcementEvidenceView(x.sourceFixture, 7, 2, 3)
			assertNileAnnouncementViewUnchanged(t, x.current)
			wantNileConsumerBlocked(t, c)
			wantNileConsumerReportRejected(t, c, h.Receipt)
			if cand, err := c.TakeAnnouncedCandidate(failed); cand != nil || err == nil || len(x.current.reads) != 0 {
				t.Fatalf("an old connection consumed work or ran a hidden recheck: %+v, %v", cand, err)
			}
			if mode == "before_live_hello" {
				// The proof must survive the aborted window, not just block
				// one local HELLO. Verify the old checkpoint on a new view.
				x.current = announcementEvidenceView(x.sourceFixture, 8, 1, 3)
				assertNileAnnouncementViewUnchanged(t, x.current)
				r, err := c.RecheckAnnouncementResult()
				wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileInspectLocalView)
				if r.Status != p2p.NileAnnouncementFinalityConflict || r.Candidate != approved.Candidate {
					t.Fatalf("aborted live window lost the original checkpoint or handoff: %+v", r)
				}
				x.current = announcementEvidenceView(x.sourceFixture, 7, 2, 3)
				assertNileAnnouncementViewUnchanged(t, x.current)
			}
			ready, err := c.RecheckAnnouncementResult()
			if err != nil || ready.Status != p2p.NileAnnouncementCanonicalIncluded || ready.Local != x.current.local || c.Poll().Choice != nil {
				t.Fatalf("explicit read did not verify compatible recovery: %+v, %v", ready, err)
			}
			beginNileAnnouncements(t, x.sourceFixture)
			wantNileSyncError(t, c.StartAnnouncements(), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			b := p2p.NileSyncSource{Peer: x.b.Peer, Connection: 57}
			attachNileAnnouncer(t, x.sourceFixture, b)
			admitNileAnnouncer(t, x.sourceFixture, b)
			if old, err := c.Receive(b, x.packet); err != nil || old != (p2p.NileSourceMessages{}) {
				t.Fatalf("canonical #3 reannouncement opened work: %+v, %v", old, err)
			}
			raw4, p4 := nileConsumerNextBlock(t, x.f.ids)
			req := fetchNileAnnouncement(t, x.sourceFixture, b, nileAnnouncementWire(1, p4.ID[:]), p4.ID)
			fresh := takeNileAnnouncementForConsumer(t, x.sourceFixture, b, raw4, p4)
			if fresh.Receipt == h.Receipt || fresh.Batch.Anchor != ready.Local.Head || c.Poll().Progress.BufferedBytes != 0 {
				t.Fatalf("new handoff reused old evidence or a block buffer: %+v", fresh)
			}
			wantNileConsumerReportRejected(t, c, h.Receipt)
			if dup, err := c.TakeAnnouncedCandidate(b); dup != nil || err == nil {
				t.Fatalf("new candidate handed off twice: %+v, %v", dup, err)
			}
			if r, err := c.ReportAnnouncementResult(fresh.Receipt, p2p.NileAnnouncementReportedUnknown); err != nil ||
				r.Status != p2p.NileAnnouncementUncertain || r.Candidate != p4 || r.Local != ready.Local {
				t.Fatalf("new handoff inherited an old conclusion: %+v, %v", r, err)
			}
			t.Logf("%s approved=%s rejected=%s status=%s reads=%v resumed=%s request=%x new_ID=%x requests=2 handoffs=2 choices=%d recovery_hellos=1 views=%d",
				mode, nileViewSummary(approved.Local), nileViewSummary(bad.local), observed.Status, failedReads,
				nileViewSummary(ready.Local), req.Message, p4.ID, choices, x.acquired)
		})
	}
}

func TestNileAnnouncementEvidenceLimitPreservesOldRevision(t *testing.T) {
	x, h := newNileAnnouncementEvidenceFixture(t, false)
	c := x.coord
	checked := 0
	for rev := uint64(100); rev < 200; rev++ {
		x.current = announcementEvidenceView(x.sourceFixture, rev, 2, 2)
		r, err := c.RecheckAnnouncementResult()
		if err != nil {
			wantNileViewError(t, err, p2p.NileAdmissionReason("announcement_evidence_limit"), p2p.NileInspectLocalView)
			if checked == 0 || r.Status != p2p.NileAnnouncementViewUnverified || r.ViewChecked {
				t.Fatalf("a full ledger did not stop new work: %+v, checked=%d", r, checked)
			}
			break
		}
		checked++
		if r.Status != p2p.NileAnnouncementWaitingResult || !r.ViewChecked {
			t.Fatalf("no valid unresolved observation at revision %d: %+v", rev, r)
		}
	}
	if checked == 100 {
		t.Fatal("did not bound per-handoff observations")
	}
	wantNileConsumerBlocked(t, c)
	x.current = announcementEvidenceView(x.sourceFixture, 100, 2, 3)
	assertNileAnnouncementViewUnchanged(t, x.current)
	_, err := c.RecheckAnnouncementResult()
	wantNileViewError(t, err, p2p.NileInvalidLocalView, p2p.NileInspectLocalView)
	wantNileConsumerReportRejected(t, c, h.Receipt)
	wantNileConsumerBlocked(t, c)
	t.Logf("checked=%d before refusing overflow; first changed token still rejected; requests=1 handoffs=1 rechecks=%d choices=0", checked, x.acquired-1)
}
