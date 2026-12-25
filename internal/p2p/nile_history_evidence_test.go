package p2p_test

import (
	"errors"
	"maps"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func newNileHistoryEvidenceFixture(t *testing.T) (*sourceFixture, *p2p.NileGuardedHistoryBatch) {
	t.Helper()
	x := newNileGuardedHistoryFixture(t, 1)
	a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
	bufferNileHistoryGuardFixture(t, x, a, 1, 3)
	h := takeNileGuardedHistoryFixture(t, x, a, 2, 3)
	return x, h
}

func preserveNileHistoryEvidenceView(t *testing.T, v *localHelloViewFixture) {
	t.Helper()
	local, ids, bodies := v.local, maps.Clone(v.history), maps.Clone(v.bodies)
	t.Cleanup(func() {
		if v.local != local || !maps.Equal(v.history, ids) || !maps.Equal(v.bodies, bodies) {
			t.Fatalf("checking guarded history wrote to %s", nileViewSummary(local))
		}
	})
}

func TestNileHistoryGuardRemembersVerifiedSolid(t *testing.T) {
	for _, mode := range []string{"same_solid", "advance", "regress", "regress_after_read_error", "reused_revision"} {
		t.Run(mode, func(t *testing.T) {
			x, h := newNileHistoryEvidenceFixture(t)
			c := x.coord
			x.current = freshNileHistoryGuardView(x, 42, 0, 2, 2)
			first, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedUnknown)
			if err != nil || !first.ViewChecked || first.Status != p2p.NileHistoryPartial ||
				first.Matched != 1 || first.Local.Solid.ID != x.f.ids[2] {
				t.Fatalf("partial result did not first observe the real #2 solid: %+v, %v", first, err)
			}
			wantNileGuardPending(t, c, h.Batch.Source)
			if mode == "regress_after_read_error" {
				x.current = freshNileHistoryGuardView(x, 43, 0, 2, 3)
				delete(x.current.history, 2)
				read, err := c.RecheckGuardedHistoryResult()
				wantNileViewError(t, err, p2p.NileMissingHistory, p2p.NileInspectLocalView)
				if read.Status != p2p.NileHistoryMissing {
					t.Fatalf("fixture did not expose a missing row: %+v", read)
				}
			}
			revision, solid := uint64(44), int64(2)
			switch mode {
			case "advance":
				solid = 3
			case "regress", "regress_after_read_error":
				solid = 1
			case "reused_revision":
				revision = 42
			}
			x.current = freshNileHistoryGuardView(x, revision, 0, solid, 3)
			preserveNileHistoryEvidenceView(t, x.current)
			next, err := c.RecheckGuardedHistoryResult()
			c.Resume()
			choice := c.Poll().Choice
			t.Logf("%s: first=%s; next=%s; status=%s selected=%t err=%v requests=1 handoffs=1 rechecks=%d reads=%v",
				mode, nileViewSummary(first.Local), nileViewSummary(x.current.local), next.Status, choice != nil, err,
				x.acquired-1, x.current.reads)
			if mode == "same_solid" || mode == "advance" {
				if err != nil || next.Status != p2p.NileHistoryIncluded || choice == nil || c.Poll().Choice != nil {
					t.Fatalf("valid complete view did not allow explicit recovery: %+v, %v", next, err)
				}
				return
			}
			status, reason := p2p.NileHistorySolidConflict, p2p.NileSolidConflict
			if mode == "reused_revision" {
				status, reason = p2p.NileHistoryViewUnverified, p2p.NileInvalidLocalView
			}
			wantNileViewError(t, err, reason, p2p.NileInspectLocalView)
			if next.Status != status || choice != nil || next.Next != p2p.NileInspectLocalView {
				t.Fatalf("inconsistent view was allowed to recover: %+v, %v", next, err)
			}
			wantNileGuardPending(t, c, h.Batch.Source)
			wantNileGuardReceiptRejected(t, c, h.Receipt)
		})
	}
}

func TestNileHistoryGuardUnverifiedHighViewDoesNotBecomeEvidence(t *testing.T) {
	for _, mode := range []string{"revision_changes_during_read", "missing_solid_row", "wrong_solid_row", "read_failed"} {
		t.Run(mode, func(t *testing.T) {
			x, h := newNileHistoryEvidenceFixture(t)
			c := x.coord
			x.current = freshNileHistoryGuardView(x, 42, 0, 2, 2)
			preserveNileHistoryEvidenceView(t, x.current)
			first, err := c.RecheckGuardedHistoryResult()
			if err != nil || first.Status != p2p.NileHistoryPartial || !first.ViewChecked {
				t.Fatalf("fixture did not establish a checked partial view: %+v, %v", first, err)
			}
			_, point4 := nileConsumerNextBlock(t, x.f.ids)
			high := freshNileHistoryGuardView(x, 43, 0, 3, 3)
			high.local.Solid, high.local.Head = point4, point4 // outside the candidate batch
			high.history[4], high.bodies[4] = point4.ID, true
			var reason p2p.NileAdmissionReason
			action, status := p2p.NileInspectLocalView, p2p.NileHistoryViewUnverified
			switch mode {
			case "revision_changes_during_read":
				high.beforeCheck = func() { high.current++ }
				reason, action = p2p.NileStaleLocalView, p2p.NileRefreshLocalView
			case "missing_solid_row":
				delete(high.history, 4)
				reason, status = p2p.NileMissingHistory, p2p.NileHistoryMissing
			case "wrong_solid_row":
				wrong := point4.ID
				wrong[31] ^= 1
				high.history[4] = wrong
				reason = p2p.NileInvalidLocalView
			case "read_failed":
				high.lookupErr = errors.New("fixture index unavailable")
				reason = p2p.NileLocalReadFailed
			}
			preserveNileHistoryEvidenceView(t, high)
			x.current = high
			r, err := c.RecheckGuardedHistoryResult()
			wantNileViewError(t, err, reason, action)
			if r.Status != status || r.Next != action {
				t.Fatalf("a failed check authorized the higher view: %+v", r)
			}
			wantNileGuardPending(t, c, h.Batch.Source)
			// Reading failed; the checked #2 remains the floor. The fixture's
			// next revision is numerically smaller, not semantically older.
			x.current = freshNileHistoryGuardView(x, 7, 0, 2, 3)
			preserveNileHistoryEvidenceView(t, x.current)
			r, err = c.RecheckGuardedHistoryResult()
			if err != nil || r.Status != p2p.NileHistoryIncluded || r.Matched != 2 || c.Poll().Choice != nil {
				t.Fatalf("failed higher view blocked a compatible explicit recheck or performed an implicit recovery: %+v, %v", r, err)
			}
			t.Logf("%s: checked=%s; failed=%s reads=%v then %s; requests=1 handoffs=1 rechecks=%d choices=0",
				mode, nileViewSummary(first.Local), nileViewSummary(high.local), high.reads, nileViewSummary(r.Local), x.acquired-1)
		})
	}
}

func TestNileHistoryGuardCheckedSolidIDAndUnusedReceipt(t *testing.T) {
	for _, mode := range []string{"same_height_different_id", "snapshot_row_conflict", "checkpoint_row_missing"} {
		t.Run(mode, func(t *testing.T) {
			x, h := newNileHistoryEvidenceFixture(t)
			c := x.coord
			x.current = freshNileHistoryGuardView(x, 42, 0, 2, 2)
			first, err := c.RecheckGuardedHistoryResult() // leave the receipt unused
			if err != nil || first.Status != p2p.NileHistoryPartial || first.Reported != "" {
				t.Fatalf("expected an independently verified prefix: %+v, %v", first, err)
			}
			bad := freshNileHistoryGuardView(x, 43, 0, 2, 3)
			status, reason := p2p.NileHistorySolidConflict, p2p.NileSolidConflict
			switch mode {
			case "checkpoint_row_missing":
				delete(bad.history, 2)
				status, reason = p2p.NileHistoryMissing, p2p.NileMissingHistory
			case "snapshot_row_conflict":
				bad = freshNileHistoryGuardView(x, 42, 0, 2, 2)
				wrong := bad.local.Solid.ID
				wrong[31] ^= 1
				bad.history[2] = wrong
				status, reason = p2p.NileHistoryViewUnverified, p2p.NileInvalidLocalView
			default:
				bad.local.Solid.ID[31] ^= 1
				bad.history[2] = bad.local.Solid.ID
			}
			preserveNileHistoryEvidenceView(t, bad)
			x.current = bad
			r, err := c.RecheckGuardedHistoryResult()
			wantNileViewError(t, err, reason, p2p.NileInspectLocalView)
			if r.Status != status || r.Reported != "" || r.ViewChecked != (status != p2p.NileHistoryViewUnverified) || r.Matched != 0 {
				t.Fatalf("did not stop at the previously checked #2: %+v", r)
			}
			// Supply a new, coherent view without touching the coordinator.
			// Neither Poll nor an unused receipt can clear a known conflict.
			x.current = freshNileHistoryGuardView(x, 7, 0, 2, 3)
			preserveNileHistoryEvidenceView(t, x.current)
			wantNileGuardPending(t, c, h.Batch.Source)
			if reason != p2p.NileMissingHistory {
				if !x.f.now.Before(h.ResultDue) {
					t.Fatal("fixture receipt expired independently of the conflict")
				}
				wantNileGuardReceiptRejected(t, c, h.Receipt)
			}
			if len(x.current.reads) != 0 || x.acquired != 3 {
				t.Fatal("polling an unresolved check acquired a replacement view")
			}
			good, err := c.RecheckGuardedHistoryResult()
			if err != nil || good.Status != p2p.NileHistoryIncluded || good.Local != x.current.local ||
				good.Reported != "" || c.Poll().Choice != nil {
				t.Fatalf("manual recheck did not verify both canonical IDs: %+v, %v", good, err)
			}
			c.Resume()
			x.choose(t, h.Batch.Source.Peer)
			t.Logf("%s: checked=%s; rejected=%s; reads=%v; restored=%s; requests=1 handoffs=1 rechecks=3 choices=1",
				mode, nileViewSummary(first.Local), nileViewSummary(bad.local), bad.reads, nileViewSummary(good.Local))
		})
	}
}

func TestNileHistoryGuardRemembersSolidBeyondCandidateBatch(t *testing.T) {
	x, h := newNileHistoryEvidenceFixture(t)
	c := x.coord
	_, solid4 := nileConsumerNextBlock(t, x.f.ids)
	seen := freshNileHistoryGuardView(x, 42, 0, 3, 3)
	seen.local.Solid, seen.local.Head = solid4, solid4
	seen.history[4], seen.bodies[4] = solid4.ID, true
	preserveNileHistoryEvidenceView(t, seen)
	x.current = seen
	r, err := c.RecheckGuardedHistoryResult()
	if err != nil || r.Status != p2p.NileHistoryIncluded || r.Local.Solid != solid4 || r.Matched != 2 {
		t.Fatalf("did not verify the current solid beyond the candidate batch: %+v, %v", r, err)
	}
	// All candidate IDs remain canonical, but #4 has a different ID.
	other := solid4
	other.ID[31] ^= 1
	changed := freshNileHistoryGuardView(x, 43, 0, 3, 3)
	changed.local.Solid, changed.local.Head = other, other
	changed.history[4], changed.bodies[4] = other.ID, true
	preserveNileHistoryEvidenceView(t, changed)
	x.current = changed
	r, err = c.RecheckGuardedHistoryResult()
	wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileInspectLocalView)
	if r.Status != p2p.NileHistorySolidConflict || r.Matched != 0 || !r.ViewChecked {
		t.Fatalf("full candidate batch bypassed the checked noncandidate solid: %+v", r)
	}
	wantNileGuardPending(t, c, h.Batch.Source)
	t.Logf("both candidate IDs stayed exact; checked=%s; changed=%s reads=%v requests=1 handoffs=1 rechecks=2 choices=0",
		nileViewSummary(seen.local), nileViewSummary(changed.local), changed.reads)
}

func TestNileHistoryGuardRejectsOlderTokenReuseWithoutFreezingFork(t *testing.T) {
	x, h := newNileHistoryEvidenceFixture(t)
	c := x.coord
	x.current = freshNileHistoryGuardView(x, 42, 0, 2, 2)
	if r, err := c.RecheckGuardedHistoryResult(); err != nil || r.Status != p2p.NileHistoryPartial {
		t.Fatalf("first view was not checked: %+v, %v", r, err)
	}
	fork := freshNileHistoryGuardView(x, 9, 0, 2, 3)
	fork.local.Head.ID[31] ^= 1
	fork.history[3] = fork.local.Head.ID
	preserveNileHistoryEvidenceView(t, fork)
	x.current = fork
	if r, err := c.RecheckGuardedHistoryResult(); err != nil || r.Status != p2p.NileHistoryFork || !r.ViewChecked {
		t.Fatalf("different unfinalized head was treated as a rewritten solid: %+v, %v", r, err)
	}
	reused := freshNileHistoryGuardView(x, 42, 0, 2, 3)
	preserveNileHistoryEvidenceView(t, reused)
	x.current = reused
	r, err := c.RecheckGuardedHistoryResult()
	wantNileViewError(t, err, p2p.NileInvalidLocalView, p2p.NileInspectLocalView)
	if r.ViewChecked || !slices.Equal(reused.reads, []string{"snapshot", "revision:42"}) {
		t.Fatalf("accepted a non-adjacent revision reuse: %+v, reads=%v", r, reused.reads)
	}
	wantNileGuardPending(t, c, h.Batch.Source)
	x.current = freshNileHistoryGuardView(x, 8, 0, 2, 3)
	preserveNileHistoryEvidenceView(t, x.current)
	r, err = c.RecheckGuardedHistoryResult()
	if err != nil || r.Status != p2p.NileHistoryIncluded || c.Poll().Choice != nil || x.acquired != 5 {
		t.Fatalf("recording a checked revision froze an unfinalized head across revisions: %+v, %v", r, err)
	}
	t.Logf("42→9→42(reused)→8: fork=%s; reused_reads=%v; restored=%s; requests=1 handoffs=1 rechecks=4 choices=0",
		nileViewSummary(fork.local), reused.reads, nileViewSummary(r.Local))
}

func TestNileHistoryGuardRechecksBeforeRecoveryHello(t *testing.T) {
	for _, mode := range []string{"solid_regression", "same_snapshot_changed_index"} {
		t.Run(mode, func(t *testing.T) {
			x, h := newNileHistoryEvidenceFixture(t)
			c, ids := x.coord, x.f.ids
			x.current = freshNileHistoryGuardView(x, 42, 0, 2, 2)
			if r, err := c.RecheckGuardedHistoryResult(); err != nil || r.Status != p2p.NileHistoryPartial {
				t.Fatalf("partial proof: %+v, %v", r, err)
			}
			rev43 := freshNileHistoryGuardView(x, 43, 0, 2, 3)
			preserveNileHistoryEvidenceView(t, rev43)
			x.current = rev43
			approved, err := c.RecheckGuardedHistoryResult()
			if err != nil || approved.Status != p2p.NileHistoryIncluded || c.Poll().Choice != nil {
				t.Fatalf("expected paused, verified handoff: %+v, %v", approved, err)
			}
			c.Resume()
			a := h.Batch.Source
			choice := x.choose(t, a.Peer)
			bad := freshNileHistoryGuardView(x, 44, 0, 1, 3)
			if mode == "same_snapshot_changed_index" {
				// HELLO boundaries (#0/#2/#3) match the approved view. The
				// earlier solid #1 no longer matches its canonical row.
				bad = freshNileHistoryGuardView(x, 43, 0, 2, 3)
				wrong := ids[1]
				wrong[31] ^= 1
				bad.history[1] = wrong
			}
			preserveNileHistoryEvidenceView(t, bad)
			x.current = bad
			failedSource := p2p.NileSyncSource{Peer: a.Peer, Connection: 51}
			hello, err := c.Attach(choice, failedSource, localHelloFixtureEndpoint(), localHelloStartMillis)
			wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileInspectLocalView)
			pending, ok := c.GuardedHistoryStatus()
			if !ok || hello != nil || pending.ViewChecked || pending.Next != p2p.NileInspectLocalView ||
				pending.Anchor != approved.Anchor || !slices.Equal(pending.Points, approved.Points) || c.Poll().Last.Kind != p2p.NileStopLocal {
				t.Fatalf("changed proof handed out HELLO, punished a peer, or discarded the candidate: %+v, %+v", hello, pending)
			}
			x.current = freshNileHistoryGuardView(x, 7, 0, 2, 3)
			preserveNileHistoryEvidenceView(t, x.current)
			wantNileGuardPending(t, c, a)
			wantNileGuardReceiptRejected(t, c, h.Receipt)
			wantNileKeepaliveRejected(t, c, failedSource, sourcePeerHello(t).Message, p2p.NileSyncWrongSource)
			if len(x.current.reads) != 0 {
				t.Fatal("late events performed an implicit recovery")
			}
			recovered, err := c.RecheckGuardedHistoryResult()
			if err != nil || recovered.Status != p2p.NileHistoryIncluded || c.Poll().Choice != nil {
				t.Fatalf("explicit compatible proof: %+v, %v", recovered, err)
			}
			c.Resume()
			b := x.attach(t, x.choose(t, a.Peer), 56)
			requireLocalHelloWire(t, b.Message, localHelloFixtureEndpoint(), ids, 0, 2, 3)
			if _, ok := c.GuardedHistoryStatus(); ok {
				t.Fatal("checked recovery left the old handoff active")
			}
			raw4, point4 := nileConsumerNextBlock(t, ids)
			var ahead core.HelloMessage
			if err := proto.Unmarshal(sourcePeerHello(t).Message[1:], &ahead); err != nil {
				t.Fatal(err)
			}
			ahead.HeadBlockId = &core.HelloMessage_BlockId{Number: 4, Hash: point4.ID[:]}
			summary, err := c.ReceiveWithKeepalive(b.Source, helloBytes(t, &ahead))
			if err != nil || summary.Summary == nil || summary.Summary.Source != b.Source || summary.Summary.ViewRevision != 7 ||
				!slices.Equal(decodeNileSummary(t, summary.Summary.Message), []p2p.NileChainPoint{recovered.Local.Solid, recovered.Local.Head}) {
				t.Fatalf("fresh history did not summarize full IDs at #2 and #3: %+v, %v", summary, err)
			}
			inv := nileInventoryBytes([]nileWirePoint{{number: 3, hash: ids[3][:]}, {number: 4, hash: point4.ID[:]}}, 0)
			fetch, err := c.ReceiveWithKeepalive(b.Source, inv)
			if err != nil || fetch.Fetch == nil || !slices.Equal(decodeNileFetchRequest(t, fetch.Fetch.Message), [][32]byte{point4.ID}) {
				t.Fatalf("fresh history did not request exactly the synthetic #4: %+v, %v", fetch, err)
			}
			if _, err := c.ReceiveWithKeepalive(b.Source, raw4); err != nil {
				t.Fatal(err)
			}
			fresh, err := c.TakeGuardedHistoryBatch(b.Source)
			if err != nil || fresh == nil || len(fresh.Batch.Blocks) != 1 || fresh.Batch.Blocks[0].ID != point4.ID ||
				fresh.Batch.Anchor != recovered.Local.Head || fresh.Receipt == h.Receipt || c.Poll().Progress.BufferedBytes != 0 {
				t.Fatalf("did not hand off just the new candidate with a new receipt: %+v, %v", fresh, err)
			}
			wantNileGuardReceiptRejected(t, c, h.Receipt)
			duplicate, err := c.TakeGuardedHistoryBatch(b.Source)
			wantNileSyncError(t, err, p2p.NileHistoryGuardPending, p2p.NileIgnoreSyncMessage)
			if duplicate != nil || x.acquired != 6 {
				t.Fatal("new candidate was reissued or old events acquired another view")
			}
			local, err := c.ReportGuardedHistoryResult(fresh.Receipt, p2p.NileHistoryReportedUnknown)
			if err != nil || local.Status != p2p.NileHistoryNeedsRecheck || local.Matched != 0 || !local.ViewChecked ||
				len(local.Points) != 1 || local.Points[0] != point4 || local.Local != recovered.Local {
				t.Fatalf("old handoff proof carried over to the new candidate: %+v, %v", local, err)
			}
			t.Logf("%s: approved=%s; failed=%s reads=%v; resumed=%s summary=%x fetch=%x new_id=%x; requests=2 handoffs=2 explicit_rechecks=3 later_report_checks=1 recovery_choices=2 hellos=1",
				mode, nileViewSummary(approved.Local), nileViewSummary(bad.local), bad.reads, nileViewSummary(local.Local), summary.Summary.Message, fetch.Fetch.Message, point4.ID)
		})
	}
}

func TestNileHistoryGuardEvidenceBoundDoesNotForgetFirstRevision(t *testing.T) {
	x, h := newNileHistoryEvidenceFixture(t)
	c := x.coord
	// No correctness assumption relies on this limit's exact size. Exercise
	// the observable stop and verify that it did not evict old evidence.
	checked := 0
	for revision := uint64(100); revision < 200; revision++ {
		x.current = freshNileHistoryGuardView(x, revision, 0, 2, 2)
		r, err := c.RecheckGuardedHistoryResult()
		if err != nil {
			wantNileViewError(t, err, p2p.NileHistoryEvidenceLimit, p2p.NileInspectLocalView)
			if checked == 0 || r.Status != p2p.NileHistoryViewUnverified || r.ViewChecked {
				t.Fatalf("capacity did not fail closed: %+v, checked=%d", r, checked)
			}
			break
		}
		checked++
		if r.Status != p2p.NileHistoryPartial || !r.ViewChecked {
			t.Fatalf("untrusted view entered the evidence history: %+v", r)
		}
	}
	if checked == 100 {
		t.Fatal("never bounded the checked-view history")
	}
	wantNileGuardPending(t, c, h.Batch.Source)
	x.current = freshNileHistoryGuardView(x, 100, 0, 2, 3)
	preserveNileHistoryEvidenceView(t, x.current)
	_, err := c.RecheckGuardedHistoryResult()
	wantNileViewError(t, err, p2p.NileInvalidLocalView, p2p.NileInspectLocalView)
	wantNileGuardPending(t, c, h.Batch.Source)
	t.Logf("checked=%d; limit rejected new revisions; contradictory reuse of first revision still rejected; requests=1 handoffs=1 rechecks=%d choices=0",
		checked, x.acquired-1)
}
