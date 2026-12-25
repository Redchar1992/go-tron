package p2p_test

import (
	"maps"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Drive actual HELLO/summary, inventory and block messages through the
// coordinator. Decoders use independently specified wire tags.
func bufferNileHistoryGuardFixture(t *testing.T, x *sourceFixture, source p2p.NileSyncSource, anchor, last int64) *p2p.NileFetchRequest {
	t.Helper()
	c, f := x.coord, x.f
	r, err := c.ReceiveWithKeepalive(source, sourcePeerHello(t).Message)
	if err != nil || r.Summary == nil || r.Fetch != nil || r.Pong != nil ||
		r.Summary.Source != source || r.Summary.ViewRevision != x.current.local.Revision {
		t.Fatalf("history HELLO did not produce its checked summary: %+v, %v", r, err)
	}
	points := decodeNileSummary(t, r.Summary.Message)
	if len(points) == 0 || points[len(points)-1] != x.current.local.Head {
		t.Fatalf("wrong local summary: %+v", points)
	}
	r, err = c.ReceiveWithKeepalive(source, f.reply(anchor, last))
	if err != nil || r.Fetch == nil || r.Summary != nil || r.Pong != nil || r.Fetch.Source != source ||
		!slices.Equal(decodeNileFetchRequest(t, r.Fetch.Message), f.ids[anchor+1:last+1]) {
		t.Fatalf("history inventory did not produce the exact request: %+v, %v", r, err)
	}
	blocks := nileFetchFixtureBlocks(t)
	for n := last; n > anchor; n-- {
		if event, err := c.ReceiveWithKeepalive(source, nileFetchWireBlock(t, blocks[n])); err != nil ||
			event != (p2p.NileSessionMessages{}) {
			t.Fatalf("history block #%d not buffered: %+v, %v", n, event, err)
		}
	}
	return r.Fetch
}

func interruptNileHistoryGuardFixture(t *testing.T, x *sourceFixture, mode string, req *p2p.NileFetchRequest) {
	t.Helper()
	switch mode {
	case "timeout":
		x.f.now = req.Deadline
		x.coord.Poll()
	case "disconnect":
		if err := x.coord.Disconnect(req.Source); err != nil {
			t.Fatal(err)
		}
	case "cancel":
		if err := x.coord.Cancel(req.Source); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("unknown interruption", mode)
	}
}

func TestNileHistoryGuardLegacyBoundary(t *testing.T) {
	for _, mode := range []string{"timeout", "disconnect", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c, f := x.coord, x.f
			local, index, bodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
			a := x.attach(t, x.choose(t, "fixture-A"), 17)
			first := bufferNileHistoryGuardFixture(t, x, a.Source, 2, 3)
			left, err := c.TakeBatch(a.Source)
			if err != nil || left == nil || len(left.Blocks) != 1 || left.Blocks[0].ID != f.ids[3] ||
				left.Receipt == (p2p.NileFetchReceipt{}) {
				t.Fatalf("first capacity-only handoff: %+v, %v", left, err)
			}
			interruptNileHistoryGuardFixture(t, x, mode, first)
			stop := c.Poll()
			c.Resume() // no report at all from the first candidate consumer
			b := x.attach(t, x.choose(t, a.Source.Peer), 32)
			bufferNileHistoryGuardFixture(t, x, b.Source, 2, 3)
			right, err := c.TakeBatch(b.Source)
			if err != nil || right == nil || len(right.Blocks) != 1 || right.Blocks[0].ID != left.Blocks[0].ID ||
				right.ViewRevision != left.ViewRevision || x.current.local != local ||
				!maps.Equal(x.current.history, index) || !maps.Equal(x.current.bodies, bodies) {
				t.Fatalf("unexpected legacy replay result: %+v, %v", right, err)
			}
			t.Logf("legacy %s: former=%s requests=2 handoffs=2 id=%x sameRevision=%t priorResult=unknown unchanged=%s",
				mode, stop.Last.Kind, right.Blocks[0].ID, right.ViewRevision == left.ViewRevision, nileViewSummary(local))
		})
	}
}

func newNileGuardedHistoryFixture(t *testing.T, head int64) *sourceFixture {
	t.Helper()
	x := newSourceFixture(t, head)
	x.opts.Sync.MaxHeight = 4
	c, err := p2p.NewNileGuardedHistoryCoordinator([]string{"fixture-A", "fixture-B"}, x.opts,
		func() time.Time { return x.f.now },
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

func takeNileGuardedHistoryFixture(t *testing.T, x *sourceFixture, src p2p.NileSyncSource, first, last int64) *p2p.NileGuardedHistoryBatch {
	t.Helper()
	c := x.coord
	before := c.Poll()
	got, err := c.TakeGuardedHistoryBatch(src)
	if err != nil || got == nil || got.Batch == nil || got.Batch.Source != src ||
		got.Batch.Anchor != x.current.local.Head || got.Batch.ViewRevision != x.current.local.Revision ||
		got.Batch.Receipt != (p2p.NileFetchReceipt{}) || got.Receipt == (p2p.NileHistoryHandoffReceipt{}) ||
		!got.ResultDue.Equal(x.f.now.Add(x.opts.Sync.Timeout)) || int64(len(got.Batch.Blocks)) != last-first+1 {
		t.Fatalf("did not deliver the guarded historical handoff: %+v, %v", got, err)
	}
	for i, block := range got.Batch.Blocks {
		at := first + int64(i)
		if block.Number != at || block.ID != x.f.ids[at] || len(block.Payload) == 0 {
			t.Fatalf("out-of-order or wrong candidate at %d: %+v", at, block)
		}
	}
	if r := c.Poll(); r.Stage != p2p.NileSourceConsumer || r.Source != src ||
		r.Progress != (p2p.NileFetchProgress{AwaitingConsumer: true}) || before.Progress.BufferedBytes == 0 {
		t.Fatalf("did not transfer and release the historical payload: %+v -> %+v", before, r)
	}
	return got
}

func wantNileGuardPending(t *testing.T, c *p2p.NileSourceCoordinator, src p2p.NileSyncSource) {
	t.Helper()
	c.Resume()
	for i := 0; i < 3; i++ {
		if r := c.Poll(); r.Stage != p2p.NileSourceHistoryGuardReview || r.Choice != nil ||
			r.Progress != (p2p.NileFetchProgress{}) {
			t.Fatalf("unverified history handoff let Resume acquire work: %+v", r)
		}
	}
	wait, err := c.TakeGuardedHistoryBatch(src)
	wantNileSyncError(t, err, p2p.NileHistoryGuardPending, p2p.NileIgnoreSyncMessage)
	if wait != nil {
		t.Fatal("unresolved handoff leaked a batch")
	}
	wantNileSyncError(t, c.StartAnnouncements(), p2p.NileHistoryGuardPending, p2p.NileIgnoreSyncMessage)
	wantNileSyncError(t, c.StartAnnouncementsWithIdleRecheck(time.Second),
		p2p.NileHistoryGuardPending, p2p.NileIgnoreSyncMessage)
	req, err := c.Continue(src, p2p.NileFetchReceipt{})
	wantNileSyncError(t, err, p2p.NileHistoryGuardRequired, p2p.NileIgnoreSyncMessage)
	wantNileSyncError(t, c.RejectBatch(src, p2p.NileFetchReceipt{}),
		p2p.NileHistoryGuardRequired, p2p.NileIgnoreSyncMessage)
	old, err := c.TakeBatch(src)
	wantNileSyncError(t, err, p2p.NileHistoryGuardRequired, p2p.NileIgnoreSyncMessage)
	if req != nil || old != nil {
		t.Fatal("legacy capacity API bypassed the protection")
	}
}

func wantNileGuardReceiptRejected(t *testing.T, c *p2p.NileSourceCoordinator, old p2p.NileHistoryHandoffReceipt) {
	t.Helper()
	_, err := c.ReportGuardedHistoryResult(old, p2p.NileHistoryReportedNotSubmitted)
	wantNileSyncError(t, err, p2p.NileHistoryGuardBadReceipt, p2p.NileIgnoreSyncMessage)
}

func TestNileHistoryGuardUnresolvedDoesNotReplay(t *testing.T) {
	for _, mode := range []string{"timeout", "disconnect", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileGuardedHistoryFixture(t, 2)
			c := x.coord
			local, index, bodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
			a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
			req := bufferNileHistoryGuardFixture(t, x, a, 2, 3)
			pre := c.Poll()
			legacy, err := c.TakeBatch(a)
			wantNileSyncError(t, err, p2p.NileHistoryGuardRequired, p2p.NileIgnoreSyncMessage)
			if legacy != nil || c.Poll() != pre {
				t.Fatal("legacy API handed a guarded batch over or consumed its slot")
			}
			candidate := takeNileGuardedHistoryFixture(t, x, a, 3, 3)
			wantNileKeepalivePong(t, c, a)
			interruptNileHistoryGuardFixture(t, x, mode, req)
			stop := c.Poll()
			want := p2p.NileStopConsumer
			if mode == "cancel" {
				want = p2p.NileStopCancelled
			}
			status, ok := c.GuardedHistoryStatus()
			if !ok || stop.Last.Kind != want || status.Status != p2p.NileHistoryNeedsRecheck ||
				status.Reported != "" || status.Source != a || status.Anchor != local.Head ||
				len(status.Points) != 1 || status.Points[0].ID != x.f.ids[3] {
				t.Fatalf("transport failure wiped the local handoff guard: %+v, %+v", stop, status)
			}
			x.f.now = x.f.now.Add(time.Hour)
			wantNileGuardPending(t, c, a)
			wantNileGuardReceiptRejected(t, c, candidate.Receipt)
			wantNileKeepaliveRejected(t, c, a, []byte{0x21}, p2p.NileSyncWrongSource)
			current, err := c.RecheckGuardedHistoryResult()
			if err != nil || current.Status != p2p.NileHistoryNeedsRecheck ||
				!current.ViewChecked || current.Local != local || current.Matched != 0 {
				t.Fatalf("an unchanged #2 view was treated as a definite non-submission: %+v, %v", current, err)
			}
			wantNileGuardPending(t, c, a)
			if x.acquired != 2 || x.current.local != local || !maps.Equal(x.current.history, index) ||
				!maps.Equal(x.current.bodies, bodies) {
				t.Fatal("old callbacks or polling ran another exchange or wrote to canonical data")
			}
			t.Logf("guarded %s: former=%s requests=1 handoffs=1 rechecks=1 buffered=%d→0 replay=0; unchanged %s",
				mode, stop.Last.Kind, pre.Progress.BufferedBytes, nileViewSummary(local))
		})
	}
}

func TestNileHistoryGuardUnhandedCanReopen(t *testing.T) {
	x := newNileGuardedHistoryFixture(t, 2)
	c, f := x.coord, x.f
	a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
	req := bufferNileHistoryGuardFixture(t, x, a, 2, 3)
	pre := c.Poll()
	interruptNileHistoryGuardFixture(t, x, "disconnect", req)
	if _, ok := c.GuardedHistoryStatus(); ok || c.Poll().Progress.BufferedBytes != 0 {
		t.Fatal("disconnect treated a not-yet-handed body as a consumer obligation")
	}
	c.Resume()
	b := x.attach(t, x.choose(t, a.Peer), 32).Source
	bufferNileHistoryGuardFixture(t, x, b, 2, 3)
	out := takeNileGuardedHistoryFixture(t, x, b, 3, 3)
	if out.Batch.Blocks[0].ID != f.ids[3] || out.Batch.Source != b || x.current.local.Head.Number != 2 {
		t.Fatalf("fresh attempt did not safely deliver the first candidate: %+v", out)
	}
	t.Logf("unhanded: requests=2 prior_handoffs=0 fresh_handoffs=1 rechecks=0 retired_bytes=%d→0",
		pre.Progress.BufferedBytes)
}

func TestNileHistoryGuardNotSubmittedAndOldReceipt(t *testing.T) {
	x := newNileGuardedHistoryFixture(t, 2)
	c, local := x.coord, x.current.local
	a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
	req := bufferNileHistoryGuardFixture(t, x, a, 2, 3)
	x.f.now = req.Deadline.Add(-time.Nanosecond)
	first := takeNileGuardedHistoryFixture(t, x, a, 3, 3)
	interruptNileHistoryGuardFixture(t, x, "timeout", req)
	if !first.ResultDue.After(req.Deadline) {
		t.Fatal("consumer had no independent result interval")
	}
	wantNileGuardReceiptRejected(t, c, p2p.NileHistoryHandoffReceipt{})
	_, err := c.ReportGuardedHistoryResult(first.Receipt, p2p.NileHistoryConsumerResult("retry"))
	wantNileSyncError(t, err, p2p.NileHistoryGuardBadResult, p2p.NileIgnoreSyncMessage)
	result, err := c.ReportGuardedHistoryResult(first.Receipt, p2p.NileHistoryReportedNotSubmitted)
	if err != nil || result.Status != p2p.NileHistoryNotSubmitted || result.Local != local ||
		!result.ViewChecked || result.Matched != 0 || result.Next != p2p.NileVerifyAncestor {
		t.Fatalf("definitive no-submission plus intact anchor did not permit a new history check: %+v, %v", result, err)
	}
	wantNileGuardReceiptRejected(t, c, first.Receipt)
	wantNileSyncError(t, c.StartAnnouncements(), p2p.NileHistoryGuardPending, p2p.NileIgnoreSyncMessage)
	c.Resume()
	b := x.attach(t, x.choose(t, a.Peer), 32).Source
	bufferNileHistoryGuardFixture(t, x, b, 2, 3)
	second := takeNileGuardedHistoryFixture(t, x, b, 3, 3)
	wantNileGuardReceiptRejected(t, c, first.Receipt) // valid old token, different batch
	if status, ok := c.GuardedHistoryStatus(); !ok || status.Source != b ||
		status.Status != p2p.NileHistoryAwaitingResult || status.Reported != "" ||
		second.Receipt == first.Receipt || x.current.local != local || x.acquired != 3 {
		t.Fatalf("old receipt changed the new decision or read the view: %+v", status)
	}
	x.f.now = second.ResultDue
	_, err = c.ReportGuardedHistoryResult(second.Receipt, p2p.NileHistoryReportedNotSubmitted)
	wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileIgnoreSyncMessage)
	wantNileGuardPending(t, c, b)
	t.Logf("verified no-submit: rechecks=1 same-id fresh handoff allowed only after definitive decision; "+
		"requests=2 handoffs=2 distinct receipts; expired result rejected; unchanged %s", nileViewSummary(local))
}

func freshNileHistoryGuardView(x *sourceFixture, revision uint64, lowest, solid, head int64) *localHelloViewFixture {
	v := newLocalHelloView(x.f.ids, lowest, solid, head)
	v.local.Revision, v.current = revision, revision
	return v
}

func TestNileHistoryGuardWholeBatchProofAndFreshHello(t *testing.T) {
	x := newNileGuardedHistoryFixture(t, 1)
	c, f := x.coord, x.f
	initial := x.current
	local, ids, bodies := initial.local, maps.Clone(initial.history), maps.Clone(initial.bodies)
	a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
	req := bufferNileHistoryGuardFixture(t, x, a, 1, 3) // #3 arrived before #2
	before := c.Poll()
	h := takeNileGuardedHistoryFixture(t, x, a, 2, 3)
	want := []p2p.NileChainPoint{{Number: 2, ID: f.ids[2]}, {Number: 3, ID: f.ids[3]}}
	// Inputs handed to the consumer and status projections are its copies.
	h.Batch.Blocks[0].ID[31] ^= 1
	h.Batch.Blocks[1].Number++
	p, _ := c.GuardedHistoryStatus()
	p.Points[1].ID[31] ^= 1
	x.current = freshNileHistoryGuardView(x, 42, 0, 1, 2)
	part, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
	if err != nil || part.Status != p2p.NileHistoryPartial || part.Matched != 1 ||
		!part.ViewChecked || part.Local != x.current.local || part.FromRevision != local.Revision ||
		part.Source != a || part.BatchNumber != req.BatchNumber || part.Anchor != local.Head ||
		!slices.Equal(part.Points, want) {
		t.Fatalf("claimed commit or partial prefix was promoted: %+v, %v", part, err)
	}
	partialReads := slices.Clone(x.current.reads)
	wantNileGuardPending(t, c, a)
	wantNileGuardReceiptRejected(t, c, h.Receipt)

	x.current = freshNileHistoryGuardView(x, 43, 0, 1, 3)
	full, err := c.RecheckGuardedHistoryResult()
	fullReads := []string{"snapshot", "canonical:1@43", "canonical:2@43", "canonical:3@43", "revision:43"}
	if err != nil || full.Status != p2p.NileHistoryIncluded || full.Matched != 2 ||
		!full.ViewChecked || full.Local != x.current.local || full.Next != p2p.NileVerifyAncestor ||
		!slices.Equal(full.Points, want) || !slices.Equal(x.current.reads, fullReads) ||
		initial.local != local || !maps.Equal(initial.history, ids) || !maps.Equal(initial.bodies, bodies) {
		t.Fatalf("whole-batch proof was not based on one fresh read-only view: %+v, %v; reads=%v", full, err, x.current.reads)
	}
	if r := c.Poll(); r.Stage != p2p.NileSourcePaused || r.Last.Kind != p2p.NileStopHistoryGuardVerified || r.Choice != nil {
		t.Fatalf("proof emitted an unrequested connection: %+v", r)
	}

	c.Resume()
	choice := x.choose(t, a.Peer)
	// Between proof and attach the operator changes the trusted revision.
	x.current = freshNileHistoryGuardView(x, 44, 1, 1, 3)
	stale, err := c.Attach(choice, p2p.NileSyncSource{Peer: a.Peer, Connection: 51},
		localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
	if stale != nil {
		t.Fatal("returned a HELLO for a view different from the approved recovery proof")
	}
	wantNileGuardPending(t, c, a)
	full, err = c.RecheckGuardedHistoryResult()
	if err != nil || full.Status != p2p.NileHistoryIncluded || full.Local != x.current.local || full.Matched != 2 {
		t.Fatalf("did not establish a replacement proof on the new revision: %+v, %v", full, err)
	}
	c.Resume()
	b := x.attach(t, x.choose(t, a.Peer), 56)
	requireLocalHelloWire(t, b.Message, localHelloFixtureEndpoint(), f.ids, 1, 1, 3)
	// The only extra payload is a synthetic successor to the fixed #0–3 sample.
	raw4, point4 := nileConsumerNextBlock(t, f.ids)
	var ahead core.HelloMessage
	if err := proto.Unmarshal(sourcePeerHello(t).Message[1:], &ahead); err != nil {
		t.Fatal(err)
	}
	ahead.HeadBlockId = &core.HelloMessage_BlockId{Number: 4, Hash: point4.ID[:]}
	summary, err := c.ReceiveWithKeepalive(b.Source, helloBytes(t, &ahead))
	if err != nil || summary.Summary == nil || summary.Fetch != nil || summary.Summary.Source != b.Source ||
		summary.Summary.ViewRevision != 44 ||
		!slices.Equal(decodeNileSummary(t, summary.Summary.Message), []p2p.NileChainPoint{x.current.local.Solid, x.current.local.Head}) {
		t.Fatalf("did not run a genuinely new P02/P03 exchange on the checked #3: %+v,%v", summary, err)
	}
	inv := nileInventoryBytes([]nileWirePoint{{number: 3, hash: f.ids[3][:]}, {number: 4, hash: point4.ID[:]}}, 0)
	out, err := c.ReceiveWithKeepalive(b.Source, inv)
	if err != nil || out.Fetch == nil || !slices.Equal(decodeNileFetchRequest(t, out.Fetch.Message), [][32]byte{point4.ID}) {
		t.Fatalf("new history did not request only #4: %+v, %v", out, err)
	}
	if _, err := c.ReceiveWithKeepalive(b.Source, raw4); err != nil {
		t.Fatal(err)
	}
	next, err := c.TakeGuardedHistoryBatch(b.Source)
	if err != nil || next == nil || next.Batch == nil || len(next.Batch.Blocks) != 1 ||
		next.Batch.Blocks[0].ID != point4.ID || next.Batch.Anchor.ID != f.ids[3] ||
		next.Receipt == h.Receipt || c.Poll().Progress.BufferedBytes != 0 || x.current.local.Head.Number != 3 {
		t.Fatalf("new batch repeated an already visible candidate or lost its guard: %+v, %v", next, err)
	}
	wantNileGuardReceiptRejected(t, c, h.Receipt)
	t.Logf("partial→complete, stale Attach blocked: original IDs=%x/%x bytes=%d→0 partial_reads=%v full_reads=%v "+
		"new_rev=%d summary=%x request=%x new_id=%x; requests=2 handoffs=2 rechecks=3 unchanged %s",
		want[0].ID, want[1].ID, before.Progress.BufferedBytes, partialReads, fullReads, x.current.local.Revision,
		summary.Summary.Message, out.Fetch.Message, point4.ID, nileViewSummary(x.current.local))
}

func TestNileHistoryGuardProofFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		report  p2p.NileHistoryConsumerResult
		status  p2p.NileHistoryHandoffStatus
		reason  p2p.NileAdmissionReason
		matched int
	}{
		{"claimed_commit_no_ids", p2p.NileHistoryReportedCommitted, p2p.NileHistoryNeedsRecheck, "", 0},
		{"not_submitted_but_prefix_visible", p2p.NileHistoryReportedNotSubmitted, p2p.NileHistoryPartial, "", 1},
		{"unfinalized_other_id", p2p.NileHistoryReportedCommitted, p2p.NileHistoryFork, "", 1},
		{"solid_other_id", p2p.NileHistoryReportedCommitted, p2p.NileHistorySolidConflict, p2p.NileSolidConflict, 1},
		{"missing_candidate_row", p2p.NileHistoryReportedUnknown, p2p.NileHistoryMissing, p2p.NileMissingHistory, 1},
		{"pruned_prior_solid", p2p.NileHistoryReportedCommitted, p2p.NileHistoryMissing, p2p.NileMissingHistory, 0},
		{"revision_reused", p2p.NileHistoryReportedCommitted, p2p.NileHistoryViewUnverified, p2p.NileInvalidLocalView, 0},
		{"revision_changes_after_reads", p2p.NileHistoryReportedCommitted, p2p.NileHistoryViewUnverified, p2p.NileStaleLocalView, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newNileGuardedHistoryFixture(t, 1)
			c := x.coord
			a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
			bufferNileHistoryGuardFixture(t, x, a, 1, 3)
			batch := takeNileGuardedHistoryFixture(t, x, a, 2, 3)
			v := freshNileHistoryGuardView(x, 42, 0, 1, 3)
			switch tc.name {
			case "claimed_commit_no_ids":
				v = x.current
			case "not_submitted_but_prefix_visible":
				v = freshNileHistoryGuardView(x, 42, 0, 1, 2)
			case "unfinalized_other_id", "solid_other_id":
				v.local.Head.ID[31] ^= 1
				v.history[3] = v.local.Head.ID
				if tc.name == "solid_other_id" {
					v.local.Solid = v.local.Head
				}
			case "missing_candidate_row":
				delete(v.history, 3)
			case "pruned_prior_solid":
				v = freshNileHistoryGuardView(x, 42, 2, 2, 3)
			case "revision_reused":
				v.local.Revision, v.current = x.current.local.Revision, x.current.local.Revision
			case "revision_changes_after_reads":
				v.beforeCheck = func() { v.current++ }
			}
			x.current = v
			local, index, bodies := v.local, maps.Clone(v.history), maps.Clone(v.bodies)
			r, err := c.ReportGuardedHistoryResult(batch.Receipt, tc.report)
			if tc.reason == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				action := p2p.NileInspectLocalView
				if tc.reason == p2p.NileStaleLocalView {
					action = p2p.NileRefreshLocalView
				}
				wantNileViewError(t, err, tc.reason, action)
			}
			checked := tc.status != p2p.NileHistoryViewUnverified
			if r.Status != tc.status || r.Matched != tc.matched || r.ViewChecked != checked ||
				(checked && r.Local != local) || r.Next == p2p.NileVerifyAncestor {
				t.Fatalf("unverified absence or prefix became an authorization: %+v", r)
			}
			wantNileGuardPending(t, c, a)
			if v.local != local || !maps.Equal(v.history, index) || !maps.Equal(v.bodies, bodies) {
				t.Fatal("failed proof changed trusted local state")
			}
			t.Logf("proof %s: status=%s matched=%d requests=1 handoffs=1 rechecks=1 recovery=0 reads=%v unchanged %s",
				tc.name, r.Status, r.Matched, v.reads, nileViewSummary(local))
		})
	}
}

func TestNileHistoryGuardDoesNotReplayAnOlderAnchor(t *testing.T) {
	x := newNileGuardedHistoryFixture(t, 2)
	c := x.coord
	a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
	summary, err := c.ReceiveWithKeepalive(a, sourcePeerHello(t).Message)
	if err != nil || summary.Summary == nil {
		t.Fatalf("no actual initial history summary: %+v, %v", summary, err)
	}
	out, err := c.ReceiveWithKeepalive(a, x.f.reply(1, 3))
	wantNileSyncError(t, err, p2p.NileHistoryGuardAnchor, p2p.NileVerifyAncestor)
	if out != (p2p.NileSessionMessages{}) {
		t.Fatalf("guarded history fetched a batch that starts below the trusted head: %+v", out)
	}
	_, pending := c.GuardedHistoryStatus()
	if r := c.Poll(); r.Stage != p2p.NileSourcePaused || r.Last.Kind != p2p.NileStopLocal ||
		pending || r.Progress != (p2p.NileFetchProgress{}) || x.current.local.Head.Number != 2 {
		t.Fatalf("earlier anchor was committed, stored or punished as a peer failure: %+v", r)
	}
	t.Log("guarded earlier anchor: summaries=1 fetches=0 handoffs=0, no matching-head proof")
}

func TestNileHistoryGuardStaleViewDuringRecoveryAttach(t *testing.T) {
	x := newNileGuardedHistoryFixture(t, 2)
	c := x.coord
	a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
	bufferNileHistoryGuardFixture(t, x, a, 2, 3)
	takeNileGuardedHistoryFixture(t, x, a, 3, 3)
	x.current = freshNileHistoryGuardView(x, 42, 0, 1, 3)
	r, err := c.RecheckGuardedHistoryResult()
	if err != nil || r.Status != p2p.NileHistoryIncluded {
		t.Fatalf("fixture did not prove the original handoff: %+v, %v", r, err)
	}
	c.Resume()
	ticket := x.choose(t, a.Peer)
	x.current.current++ // the acquired reader no longer serves its snapshot revision
	hello, err := c.Attach(ticket, p2p.NileSyncSource{Peer: a.Peer, Connection: 41},
		localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
	status, ok := c.GuardedHistoryStatus()
	if !ok || hello != nil || status.Status != p2p.NileHistoryViewUnverified || status.ViewChecked ||
		status.Anchor != r.Anchor || !slices.Equal(status.Points, r.Points) {
		t.Fatalf("stale recovery reader kept permission or lost the original guard: %+v, %+v", hello, status)
	}
	wantNileGuardPending(t, c, a)
	t.Log("stale acquired reader: original handoff=1 recheck=1 recovery HELLOs=0; previous proof permission withdrawn")
}

func TestNileHistoryGuardLeavesLivePoliciesIndependent(t *testing.T) {
	t.Run("P15_before_history", func(t *testing.T) {
		x := newNileGuardedHistoryFixture(t, 2)
		c := x.coord
		due := startNileIdleRecheck(t, x, x.opts.Sync.Timeout)
		x.f.now = due
		wantNileIdleRecheck(t, c.Poll(), x.current.local, due, p2p.NileIdleNeverAttached)
		c.Resume()
		a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
		bufferNileHistoryGuardFixture(t, x, a, 2, 3)
		takeNileGuardedHistoryFixture(t, x, a, 3, 3)
		t.Log("P15 remained idle-first without a duplicate selection; fresh history is still guarded")
	})
	t.Run("P12_consumer", func(t *testing.T) {
		x := newNileGuardedHistoryFixture(t, 2)
		c := x.coord
		beginNileAnnouncements(t, x)
		a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
		attachNileAnnouncer(t, x, a)
		admitNileKeepaliveAnnouncer(t, x, a)
		p := p2p.NileChainPoint{Number: 3, ID: x.f.ids[3]}
		fetchNileAnnouncement(t, x, a, nileAnnouncementWire(1, p.ID[:]), p.ID)
		h := takeNileAnnouncementForConsumer(t, x, a, nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3]), p)
		batch, err := c.TakeGuardedHistoryBatch(a)
		wantNileSyncError(t, err, p2p.NileHistoryGuardRequired, p2p.NileIgnoreSyncMessage)
		x.f.now = h.ResultDue
		if r := c.Poll(); batch != nil || r.Stage != p2p.NileSourceAnnouncementReview ||
			r.Last.Kind != p2p.NileStopConsumer || r.Choice != nil {
			t.Fatalf("guarded history disturbed P12's decision on timeout: %+v", r)
		}
		if _, pending := c.GuardedHistoryStatus(); pending {
			t.Fatal("a live P12 handoff created a historical guard")
		}
		wantNileConsumerBlocked(t, c)
		t.Log("P12 in a guarded coordinator: live handoffs=1, history handoffs=0, unresolved pause preserved")
	})
}
