package p2p_test

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func TestNileAnnouncementConsumerDeadlineDoesNotRetry(t *testing.T) {
	for _, mode := range []string{"original_A", "retry_B"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileAnnouncementRetryFixture(t)
			c, f := x.coord, x.f
			x.announceBackup(t)
			source := x.a
			if mode == "retry_B" {
				f.now = x.first.Deadline
				source = x.claimB(t, f.now.Add(x.opts.Sync.Timeout)).Source
			}
			raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
			if _, err := c.Receive(source, raw); err != nil {
				t.Fatal(err)
			}
			requireAnnouncedHandoff(t, x.sourceFixture, source, raw)
			before := c.Poll()
			if before.Stage != p2p.NileSourceConsumer || !before.Progress.AwaitingConsumer ||
				before.Progress.BufferedBytes != 0 || before.Until.IsZero() {
				t.Errorf("announcement consumer needs a bounded wait without retained bytes: %+v", before)
			}
			f.now = f.now.Add(time.Hour)
			after := c.Poll()
			t.Logf("source=%s after 60m stage=%s untilZero=%t requested=%d buffered=%d", source.Peer,
				after.Stage, after.Until.IsZero(), after.Progress.Requested, after.Progress.BufferedBytes)
			if after.Stage != p2p.NileSourceAnnouncementReview || !after.Until.IsZero() || after.Choice != nil ||
				after.Progress != (p2p.NileFetchProgress{}) || after.Last.Kind != p2p.NileStopConsumer {
				t.Errorf("unresolved consumer should need verification, not wait forever or retry: %+v", after)
			}
			wantNileConsumerBlocked(t, c)
		})
	}
}

func takeNileAnnouncementForConsumer(t *testing.T, x *sourceFixture, source p2p.NileSyncSource,
	block []byte, point p2p.NileChainPoint) *p2p.NileAnnouncedCandidate {
	t.Helper()
	if out, err := x.coord.Receive(source, block); err != nil || out != (p2p.NileSourceMessages{}) {
		t.Fatalf("receive candidate: %+v, %v", out, err)
	}
	before := x.coord.Poll()
	result, err := x.coord.TakeAnnouncedCandidate(source)
	if err != nil || result == nil || result.Batch == nil || result.Receipt == (p2p.NileAnnouncementReceipt{}) ||
		result.Batch.Receipt != (p2p.NileFetchReceipt{}) || result.Batch.Anchor != x.current.local.Head ||
		result.Batch.ViewRevision != x.current.local.Revision || result.Batch.Source != source ||
		len(result.Batch.Blocks) != 1 || result.Batch.Blocks[0].ID != point.ID ||
		result.Batch.Blocks[0].Number != point.Number || !bytes.Equal(result.Batch.Blocks[0].Payload, block[1:]) ||
		!result.ResultDue.Equal(x.f.now.Add(x.opts.Sync.Timeout)) {
		t.Fatalf("receipt-bearing candidate did not match the requested bytes, view or deadline: %+v, %v", result, err)
	}
	after := x.coord.Poll()
	if before.Progress.BufferedBytes != len(block) || after.Progress != (p2p.NileFetchProgress{AwaitingConsumer: true}) ||
		after.Stage != p2p.NileSourceConsumer || !after.Until.Equal(result.ResultDue) {
		t.Fatalf("handoff did not release its payload and establish a bounded wait: before=%+v after=%+v", before, after)
	}
	again, err := x.coord.TakeBatch(source)
	wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	if again != nil {
		t.Fatal("parallel legacy consumer got a second handoff")
	}
	return result
}

func handoffNileConsumerFixture(t *testing.T, x *nileAnnouncementRetryFixture, viaBackup bool) *p2p.NileAnnouncedCandidate {
	t.Helper()
	source := x.a
	if viaBackup {
		x.announceBackup(t)
		x.f.now = x.first.Deadline
		source = x.claimB(t, x.f.now.Add(x.opts.Sync.Timeout)).Source
	}
	point := p2p.NileChainPoint{Number: 3, ID: x.f.ids[3]}
	return takeNileAnnouncementForConsumer(t, x.sourceFixture, source, nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3]), point)
}

func wantNileConsumerBlocked(t *testing.T, c *p2p.NileSourceCoordinator) {
	t.Helper()
	c.Resume()
	if r := c.Poll(); r.Choice != nil || r.Progress.Requested != 0 || r.Progress.BufferedBytes != 0 {
		t.Fatalf("unresolved decision started more work: %+v", r)
	}
	wantNileSyncError(t, c.StartAnnouncements(), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
}

func wantNileConsumerReportRejected(t *testing.T, c *p2p.NileSourceCoordinator, receipt p2p.NileAnnouncementReceipt) {
	t.Helper()
	_, err := c.ReportAnnouncementResult(receipt, p2p.NileAnnouncementReportedNotSubmitted)
	wantNileSyncError(t, err, p2p.NileAnnouncementBadReceipt, p2p.NileIgnoreSyncMessage)
}

func nextNileConsumerView(x *sourceFixture, low, solid int64, revision uint64) *localHelloViewFixture {
	v := newLocalHelloView(x.f.ids, low, solid, 3)
	v.local.Revision, v.current = revision, revision
	return v
}

func wantNileCanonicalInclusion(t *testing.T, got p2p.NileAnnouncementResolution, err error,
	source p2p.NileSyncSource, before, after p2p.NileChainSnapshot, candidate p2p.NileChainPoint) {
	t.Helper()
	if err != nil || got.Status != p2p.NileAnnouncementCanonicalIncluded || !got.ViewChecked ||
		got.Local != after || got.FromRevision != before.Revision || got.Parent != before.Head ||
		got.Candidate != candidate || got.Source != source || got.Next != p2p.NileOpenAnnouncementWindow {
		t.Fatalf("wrong verified inclusion: %+v, %v", got, err)
	}
}

func TestNileAnnouncementConsumerReportAndViewOrder(t *testing.T) {
	for _, mode := range []string{"A_report_first", "B_view_first"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileAnnouncementRetryFixture(t)
			c, before := x.coord, x.current.local
			viaBackup := mode == "B_view_first"
			h := handoffNileConsumerFixture(t, x, viaBackup)
			source := h.Batch.Source
			candidate := p2p.NileChainPoint{Number: 3, ID: x.f.ids[3]}
			next := nextNileConsumerView(x.sourceFixture, 0, 1, 42)
			readBefore := len(x.current.reads)
			_, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementResult("ok"))
			wantNileSyncError(t, err, p2p.NileAnnouncementBadResult, p2p.NileIgnoreSyncMessage)
			wantNileConsumerReportRejected(t, c, p2p.NileAnnouncementReceipt{})
			if len(x.current.reads) != readBefore || x.acquired != 1 {
				t.Fatal("invalid consumer report read or changed the view")
			}
			// A caller may reuse its own returned metadata, but it cannot
			// change the private receipt's binding to the original fetch.
			h.Batch.Anchor.ID[31] ^= 1
			h.Batch.ViewRevision = 99
			h.Batch.Blocks[0].ID[31] ^= 1
			if viaBackup {
				if err := c.Disconnect(source); err != nil {
					t.Fatal(err)
				}
				x.current.current++
				x.current = next
				if r := c.Poll(); r.Stage != p2p.NileSourceConsumer || !r.Until.Equal(h.ResultDue) {
					t.Fatalf("view arriving before consumer report retired the valid receipt: %+v", r)
				}
			}
			out, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedCommitted)
			if !viaBackup {
				if err != nil || out.Status != p2p.NileAnnouncementWaitingView || out.Local != before ||
					out.Candidate != candidate || out.Next != p2p.NileRefreshLocalView {
					t.Fatalf("committed report alone authorized progress: %+v, %v", out, err)
				}
				wantNileConsumerBlocked(t, c)
				x.current = next
				out, err = c.RecheckAnnouncementResult()
			}
			wantNileCanonicalInclusion(t, out, err, source, before, next.local, candidate)
			if out.Reported != p2p.NileAnnouncementReportedCommitted ||
				!slices.Equal(next.reads, []string{"snapshot", "canonical:1@42", "canonical:2@42", "canonical:3@42", "revision:42"}) ||
				next.local.Head.ID != x.f.ids[3] || next.local.Solid.ID != x.f.ids[1] {
				t.Fatalf("inclusion did not come from the expected pinned index: %+v, reads=%v", out, next.reads)
			}
			wantNileConsumerReportRejected(t, c, h.Receipt)
			if r := c.Poll(); r.Stage != p2p.NileSourcePaused || r.Last.Kind != p2p.NileStopAnnouncementVerified ||
				r.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("verified local view was not a paused, non-writing recovery decision: %+v", r)
			}
			t.Logf("%s: requests=%d handoffs=1 recovery=1 retained_bytes=0 checked_reads=%v old=%s new=%s",
				mode, map[bool]int{false: 1, true: 2}[viaBackup], next.reads, nileViewSummary(before), nileViewSummary(next.local))
		})
	}
}

func TestNileAnnouncementConsumerUnknownNeedsIndependentEvidence(t *testing.T) {
	for _, mode := range []string{"unknown_report", "missing_report", "stop", "stop_after_read_failure"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileAnnouncementRetryFixture(t)
			h := handoffNileConsumerFixture(t, x, false)
			c, before := x.coord, x.current.local
			candidate := p2p.NileChainPoint{Number: 3, ID: x.f.ids[3]}
			var result p2p.NileAnnouncementResolution
			var err error
			switch mode {
			case "unknown_report":
				result, err = c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedUnknown)
			case "missing_report":
				x.f.now = h.ResultDue
				result, err = c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedCommitted)
				wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileIgnoreSyncMessage)
				result, err = c.RecheckAnnouncementResult()
			case "stop":
				c.StopAnnouncements()
				result, err = c.RecheckAnnouncementResult()
			case "stop_after_read_failure":
				x.current.snapshotErr = errors.New("fixture view temporarily unavailable")
				failed, err := c.RecheckAnnouncementResult()
				wantNileViewError(t, err, p2p.NileLocalReadFailed, p2p.NileInspectLocalView)
				if failed.Status != p2p.NileAnnouncementViewUnverified || failed.Next != p2p.NileInspectLocalView {
					t.Fatalf("unavailable view did not require local repair: %+v", failed)
				}
				// The failed recheck already retired the peer window.
				c.StopAnnouncements()
				x.current.snapshotErr = nil
				result, err = c.RecheckAnnouncementResult()
			}
			if err != nil || result.Status != p2p.NileAnnouncementUncertain || result.Local != before ||
				result.Next != p2p.NileRefreshLocalView || result.Candidate != candidate {
				t.Fatalf("silence or unknown became committed or not-submitted: %+v, %v", result, err)
			}
			wantNileConsumerBlocked(t, c)
			wantNileConsumerReportRejected(t, c, h.Receipt)
			next := nextNileConsumerView(x.sourceFixture, 0, 1, 42)
			// The candidate is now an interior canonical row, not the head.
			_, top := nileConsumerNextBlock(t, x.f.ids)
			next.local.Head = top
			next.bodies[top.Number], next.history[top.Number] = true, top.ID
			x.current = next
			result, err = c.RecheckAnnouncementResult()
			wantNileCanonicalInclusion(t, result, err, x.a, before, next.local, candidate)
			if !slices.Equal(next.reads, []string{"snapshot", "canonical:1@42", "canonical:2@42", "canonical:3@42", "canonical:4@42", "revision:42"}) {
				t.Fatalf("did not independently establish candidate and new head: %v", next.reads)
			}
			t.Logf("%s: requests=1 handoffs=1 no retry, independent_recovery=1 checked=%v old=%s new=%s",
				mode, next.reads, nileViewSummary(before), nileViewSummary(next.local))
		})
	}
}

func TestNileAnnouncementConsumerNotSubmittedRequiresBoundHistory(t *testing.T) {
	for _, changed := range []bool{false, true} {
		name := map[bool]string{false: "same_verified_view", true: "proof_changed_before_attach"}[changed]
		t.Run(name, func(t *testing.T) {
			x := newNileAnnouncementRetryFixture(t)
			c, before := x.coord, x.current.local
			h := handoffNileConsumerFixture(t, x, false)
			err := c.RejectBatch(x.a, h.Batch.Receipt)
			wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			got, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedNotSubmitted)
			if err != nil || got.Status != p2p.NileAnnouncementNotSubmitted || !got.ViewChecked ||
				got.Local != before || got.Next != p2p.NileVerifyAncestor {
				t.Fatalf("definite no-submit did not require a fresh checked history path: %+v, %v", got, err)
			}
			wantNileSyncError(t, c.StartAnnouncements(), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			wantNileConsumerReportRejected(t, c, h.Receipt)
			c.Resume()
			ticket := x.choose(t, x.a.Peer)
			if changed {
				x.current = nextNileConsumerView(x.sourceFixture, 0, 1, 42)
				hello, err := c.Attach(ticket, p2p.NileSyncSource{Peer: x.a.Peer, Connection: 51},
					localHelloFixtureEndpoint(), localHelloStartMillis)
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
				if hello != nil || c.Poll().Choice != nil || c.Poll().Stage != p2p.NileSourceAnnouncementReview {
					t.Fatal("history opened on a view different from the verified decision")
				}
				verified, err := c.RecheckAnnouncementResult()
				wantNileCanonicalInclusion(t, verified, err, x.a, before, x.current.local,
					p2p.NileChainPoint{Number: 3, ID: x.f.ids[3]})
				t.Log("view changed before history attach: requests=1 handoffs=1 history_HELLO=0; new read, not report, proved inclusion")
				return
			}
			fresh := x.attach(t, ticket, 51)
			summary, err := c.Receive(fresh.Source, sourcePeerHello(t).Message)
			if err != nil || summary.Summary == nil || summary.Fetch != nil ||
				!slices.Equal(decodeNileSummary(t, summary.Summary.Message), []p2p.NileChainPoint{before.Solid, before.Head}) ||
				x.current.local != before {
				t.Fatalf("fresh history did not begin from the checked local view: %+v, %v", summary, err)
			}
			t.Logf("not submitted: requests=1 handoffs=1 history_summaries=1 repeat_live=0 unchanged %s", nileViewSummary(before))
		})
	}
	t.Run("definite_no_submit_on_unfinalized_fork", func(t *testing.T) {
		x := newNileAnnouncementRetryFixture(t)
		c := x.coord
		h := handoffNileConsumerFixture(t, x, false)
		fork := newLocalHelloView(x.f.ids, 0, 1, 2)
		fork.local.Revision, fork.current = 42, 42
		fork.local.Head.ID[31] ^= 1
		fork.history[2] = fork.local.Head.ID
		x.current = fork
		out, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedNotSubmitted)
		if err != nil || out.Status != p2p.NileAnnouncementFork || out.Next != p2p.NileVerifyAncestor ||
			!out.ViewChecked || out.Local != fork.local || out.Parent != h.Batch.Anchor {
			t.Fatalf("new fork above unchanged solid did not require checked history: %+v, %v", out, err)
		}
		wantNileSyncError(t, c.StartAnnouncements(), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
		c.Resume()
		history := x.attach(t, x.choose(t, x.a.Peer), 51)
		ids := x.f.ids
		ids[2] = fork.local.Head.ID
		requireLocalHelloWire(t, history.Message, localHelloFixtureEndpoint(), ids, 0, 1, 2)
		r, err := c.Receive(history.Source, sourcePeerHello(t).Message)
		if err != nil || r.Summary == nil || r.Fetch != nil || r.History != nil ||
			!slices.Equal(decodeNileSummary(t, r.Summary.Message), []p2p.NileChainPoint{fork.local.Solid, fork.local.Head}) {
			t.Fatalf("new history did not include the unchanged solid and exact current fork head: %+v, %v", r, err)
		}
		t.Logf("unfinalized fork plus decisive no-submit: requests=1 handoffs=1 history_summaries=1 repeat_live=0 checked %s",
			nileViewSummary(fork.local))
	})
}

func nileConsumerNextBlock(t *testing.T, ids [4][32]byte) ([]byte, p2p.NileChainPoint) {
	t.Helper()
	block := nileFetchFixtureBlocks(t)[3]
	block.BlockHeader.RawData.Number = 4
	block.BlockHeader.RawData.ParentHash = slices.Clone(ids[3][:])
	block.BlockHeader.RawData.Timestamp++
	return nileFetchWireBlock(t, block), p2p.NileChainPoint{Number: 4, ID: nileFetchComputedID(t, block)}
}

func TestNileAnnouncementConsumerReopensAtVerifiedHeadOnly(t *testing.T) {
	x := newSourceFixture(t, 2)
	// Keep the original #0–3 sampled chain and synthesize only its next
	// block. The coordinator's local height policy allows this one extra.
	x.opts.Sync.MaxHeight = 4
	c, err := p2p.NewNileSourceCoordinator([]string{"fixture-A", "fixture-B"}, x.opts,
		func() time.Time { return x.f.now },
		func() (p2p.NileHelloChainView, error) {
			x.acquired++
			return x.current, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	x.coord = c
	before := x.current.local
	beginNileAnnouncements(t, x)
	a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
	attachNileAnnouncer(t, x, a)
	admitNileAnnouncer(t, x, a)
	id3 := p2p.NileChainPoint{Number: 3, ID: x.f.ids[3]}
	fetchNileAnnouncement(t, x, a, nileAnnouncementWire(1, id3.ID[:]), id3.ID)
	h := takeNileAnnouncementForConsumer(t, x, a, nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3]), id3)
	// Evidence wins even if no consumer report has arrived.
	x.current = nextNileConsumerView(x, 0, 1, 42)
	out, err := c.RecheckAnnouncementResult()
	wantNileCanonicalInclusion(t, out, err, a, before, x.current.local, id3)
	wantNileConsumerReportRejected(t, c, h.Receipt)
	// A fresh window is bound to the verified revision, not just a taller height.
	x.current = nextNileConsumerView(x, 1, 1, 43)
	wantNileViewError(t, c.StartAnnouncements(), p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
	out, err = c.RecheckAnnouncementResult()
	wantNileCanonicalInclusion(t, out, err, a, before, x.current.local, id3)
	beginNileAnnouncements(t, x)
	_, err = c.AttachAnnouncer(a, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
	b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 34}
	attachNileAnnouncer(t, x, b)
	// Pruned local history still contains the peer's #1 solid claim.
	admitNileAnnouncer(t, x, b)
	block4, id4 := nileConsumerNextBlock(t, x.f.ids)
	fetchNileAnnouncement(t, x, b, nileAnnouncementWire(1, id4.ID[:]), id4.ID)
	h2 := takeNileAnnouncementForConsumer(t, x, b, block4, id4)
	stable, ids, bodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
	wantNileConsumerReportRejected(t, c, h.Receipt) // late decision while another handoff exists
	if r := c.Poll(); r.Stage != p2p.NileSourceConsumer || r.Source != b || !r.Until.Equal(h2.ResultDue) ||
		x.current.local != stable || !maps.Equal(x.current.history, ids) || !maps.Equal(x.current.bodies, bodies) {
		t.Fatalf("late old decision touched the new handoff or local chain: %+v", r)
	}
	t.Logf("reopened on #3 at rev43: requests=2 handoffs=2 distinct_IDs=%x/%x, second_source=%s retained=0; unchanged %s",
		id3.ID, id4.ID, b.Peer, nileViewSummary(stable))
}

func TestNileAnnouncementConsumerCannotInferInclusionFromHeight(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status p2p.NileAnnouncementStatus
		reason p2p.NileAdmissionReason
	}{
		{"same_height_other_id", p2p.NileAnnouncementFork, ""},
		{"matching_tip_wrong_index", p2p.NileAnnouncementViewUnverified, p2p.NileInvalidLocalView},
		{"pruned_old_solid", p2p.NileAnnouncementHistoryMissing, p2p.NileMissingHistory},
		{"taller_head_missing_candidate", p2p.NileAnnouncementHistoryMissing, p2p.NileMissingHistory},
		{"prior_solid_id_changed", p2p.NileAnnouncementFinalityConflict, p2p.NileSolidConflict},
		{"solid_height_regressed", p2p.NileAnnouncementFinalityConflict, p2p.NileSolidConflict},
		{"alternative_id_now_solid", p2p.NileAnnouncementFinalityConflict, p2p.NileSolidConflict},
		{"same_revision_with_new_head", p2p.NileAnnouncementViewUnverified, p2p.NileInvalidLocalView},
		{"stale_after_exact_ids", p2p.NileAnnouncementViewUnverified, p2p.NileStaleLocalView},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newNileAnnouncementRetryFixture(t)
			c := x.coord
			h := handoffNileConsumerFixture(t, x, false)
			next := nextNileConsumerView(x.sourceFixture, 0, 1, 42)
			switch tc.name {
			case "same_height_other_id", "alternative_id_now_solid":
				next.local.Head.ID[31] ^= 1
				next.history[3] = next.local.Head.ID
				if tc.name == "alternative_id_now_solid" {
					next.local.Solid = next.local.Head
				}
			case "matching_tip_wrong_index":
				other := next.local.Head.ID
				other[31] ^= 1
				next.history[3] = other
			case "pruned_old_solid":
				next = nextNileConsumerView(x.sourceFixture, 2, 2, 42)
			case "taller_head_missing_candidate":
				_, top := nileConsumerNextBlock(t, x.f.ids)
				next.local.Head = top
				next.history[top.Number], next.bodies[top.Number] = top.ID, true
				delete(next.history, 3)
			case "prior_solid_id_changed":
				next.local.Solid.ID[31] ^= 1
				next.history[1] = next.local.Solid.ID
			case "solid_height_regressed":
				next.local.Solid = p2p.NileChainPoint{Number: 0, ID: x.f.ids[0]}
			case "same_revision_with_new_head":
				next.local.Revision, next.current = x.current.local.Revision, x.current.local.Revision
			case "stale_after_exact_ids":
				next.beforeCheck = func() { next.current++ }
			}
			x.current = next
			before, ids, bodies := next.local, maps.Clone(next.history), maps.Clone(next.bodies)
			out, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedCommitted)
			if tc.reason != "" {
				action := p2p.NileInspectLocalView
				if tc.reason == p2p.NileStaleLocalView {
					action = p2p.NileRefreshLocalView
				}
				wantNileViewError(t, err, tc.reason, action)
			} else if err != nil {
				t.Fatal(err)
			}
			wantChecked := tc.status != p2p.NileAnnouncementViewUnverified
			if out.Status != tc.status || out.ViewChecked != wantChecked ||
				(out.ViewChecked && out.Local != before) || out.Next == p2p.NileOpenAnnouncementWindow {
				t.Fatalf("partial/contradictory canonical evidence granted an inclusion: %+v", out)
			}
			wantNileConsumerBlocked(t, c)
			wantNileConsumerReportRejected(t, c, h.Receipt)
			if !maps.Equal(ids, next.history) || !maps.Equal(bodies, next.bodies) || next.local != before ||
				c.Poll().Stage != p2p.NileSourceAnnouncementReview {
				t.Fatal("failed canonical proof altered the chain or resumed work")
			}
			t.Logf("%s: requests=1 handoffs=1 recovery=0 retained=0 reason=%s checked=%v reads=%v unchanged %s",
				tc.name, out.Status, out.ViewChecked, next.reads, nileViewSummary(before))
		})
	}
}
