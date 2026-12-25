package p2p_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func wantNileUnhandedCandidateStop(t *testing.T, x *nileAnnouncementRetryFixture, req *p2p.NileFetchRequest,
	observed time.Time, bytes int, droppedHint bool, why p2p.NileAnnouncementCandidateReason) p2p.NileAnnouncementCandidateRecheck {
	t.Helper()
	p := x.coord.Poll()
	var d p2p.NileAnnouncementCandidateRecheck
	if p.Stage != p2p.NileSourcePaused || p.Choice != nil || !p.Until.IsZero() || p.Progress != (p2p.NileFetchProgress{}) ||
		p.Last.Kind != p2p.NileStopAnnouncementCandidateRecheck || p.Last.Source != (p2p.NileSyncSource{}) || p.Last.Stage != p2p.NileSourceBatch ||
		!errors.As(p.Last.Err, &d) || d.Reason != why || d.Local != x.current.local || d.Source != req.Source ||
		d.Candidate != (p2p.NileChainPoint{Number: 2, ID: x.f.ids[2]}) || d.Next != p2p.NileVerifyAncestor ||
		!d.Deadline.Equal(req.Deadline) || !d.ObservedAt.Equal(observed) || d.ReleasedBytes != bytes || d.DroppedFollowUp != droppedHint {
		t.Fatalf("expected explicit local recheck for the unhanded slot: report=%+v note=%+v", p, d)
	}
	if again := x.coord.Poll(); again != p {
		t.Fatalf("repeat poll reissued work or changed this local decision: %+v != %+v", again, p)
	}
	return d
}

func bufferNileLimitedCandidate(t *testing.T, x *nileAnnouncementRetryFixture) (*p2p.NileFetchRequest, []byte) {
	t.Helper()
	req := fetchNileAnnouncement(t, x.sourceFixture, x.a, x.packet, x.f.ids[2])
	raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[2])
	if got, err := x.coord.ReceiveWithKeepalive(x.a, raw); err != nil || got != (p2p.NileSessionMessages{}) {
		t.Fatalf("direct successor did not enter the buffer: %+v, %v", got, err)
	}
	if p := x.coord.Poll(); p.Stage != p2p.NileSourceBatch || p.Source != x.a || !p.Until.Equal(req.Deadline) ||
		p.Progress != (p2p.NileFetchProgress{Requested: 1, Received: 1, BufferedBytes: len(raw)}) {
		t.Fatalf("expected an unhanded candidate: %+v", p)
	}
	return req, raw
}

func TestNileLimitedCandidateRecheckSevenCases(t *testing.T) {
	for _, mode := range []string{"before", "handed", "expiry", "disconnect", "cancel", "late_take", "hint_expiry"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileFollowUpFixture(t)
			c, f := x.coord, x.f
			req, raw := bufferNileLimitedCandidate(t, x)
			if mode == "hint_expiry" {
				if out, err := c.ReceiveWithKeepalive(x.b, nileAnnouncementWire(1, f.ids[3][:])); err != nil || out != (p2p.NileSessionMessages{}) {
					t.Fatalf("unexpected work from the later hint: %+v, %v", out, err)
				}
				wantNileFollowUp(t, x, x.b, f.ids[3], req.Deadline)
			}
			f.now = req.Deadline.Add(-time.Nanosecond)
			if p := c.Poll(); p.Stage != p2p.NileSourceBatch || p.Progress.BufferedBytes != len(raw) {
				t.Fatalf("did not keep the candidate until the deadline: %+v", p)
			}
			switch mode {
			case "before", "handed":
				h, err := c.TakeAnnouncedCandidate(x.a)
				if err != nil || h == nil || h.Batch == nil || len(h.Batch.Blocks) != 1 || h.Batch.Blocks[0].ID != f.ids[2] || c.Poll().Progress.BufferedBytes != 0 {
					t.Fatalf("valid candidate did not leave the buffer once: %+v, %v", h, err)
				}
				if mode == "handed" {
					f.now = h.ResultDue.Add(time.Hour)
					if p := c.Poll(); p.Stage != p2p.NileSourceAnnouncementReview || p.Choice != nil {
						t.Fatalf("pending outcome was discarded as an unhanded candidate: %+v", p)
					}
				}
				t.Logf("%s requests=1 handoffs=1 former_bytes=%d local=%s id=%x stage=%s",
					mode, len(raw), nileViewSummary(x.current.local), f.ids[2], c.Poll().Stage)
				return
			case "disconnect":
				if err := c.Disconnect(x.a); err != nil {
					t.Fatal(err)
				}
			case "cancel":
				if err := c.Cancel(x.a); err != nil {
					t.Fatal(err)
				}
			case "late_take":
				f.now = req.Deadline
				if h, err := c.TakeAnnouncedCandidate(x.a); err == nil || h != nil {
					t.Fatalf("accepted late Take: %+v, %v", h, err)
				}
			default:
				f.now = req.Deadline
			}
			observed, reason := f.now, p2p.NileAnnouncementCandidateExpired
			if mode == "disconnect" {
				reason = p2p.NileAnnouncementCandidateDisconnected
			} else if mode == "cancel" {
				reason = p2p.NileAnnouncementCandidateCancelled
			}
			first := c.Poll()
			f.now = req.Deadline.Add(time.Hour)
			late := c.Poll()
			t.Logf("%s local=%s owner=%+v candidate=2/%x first=%s wake=%t late=%s reason=%s bytes=%d→%d requests=1 handoffs=0",
				mode, nileViewSummary(x.current.local), x.a, f.ids[2], first.Stage, !first.Until.IsZero(), late.Stage, late.Last.Kind, len(raw), late.Progress.BufferedBytes)
			if first.Stage != p2p.NileSourcePaused || late.Stage != p2p.NileSourcePaused || late.Progress != (p2p.NileFetchProgress{}) || late.Choice != nil {
				t.Fatalf("unhanded candidate disappeared without a local stop: first=%+v late=%+v", first, late)
			}
			wantNileUnhandedCandidateStop(t, x, req, observed, len(raw), mode == "hint_expiry", reason)
		})
	}
}

func TestNileLimitedCandidateDeadlinePollTakeAndLateBlock(t *testing.T) {
	for _, order := range []string{"poll_first", "take_first", "block_first"} {
		for _, offset := range []struct {
			name string
			by   time.Duration
		}{{"before", -time.Nanosecond}, {"at", 0}, {"after", time.Nanosecond}} {
			t.Run(order+"/"+offset.name, func(t *testing.T) {
				x := newNileFollowUpFixture(t)
				c, f := x.coord, x.f
				req, raw := bufferNileLimitedCandidate(t, x)
				f.now = req.Deadline.Add(offset.by)
				switch order {
				case "poll_first":
					if offset.by < 0 {
						if p := c.Poll(); p.Stage != p2p.NileSourceBatch || !p.Until.Equal(req.Deadline) || p.Progress.BufferedBytes != len(raw) {
							t.Fatalf("deadline was changed or the buffer lost early: %+v", p)
						}
					} else {
						wantNileUnhandedCandidateStop(t, x, req, f.now, len(raw), false, p2p.NileAnnouncementCandidateExpired)
					}
				case "block_first":
					out, err := c.ReceiveWithKeepalive(x.a, raw)
					if out != (p2p.NileSessionMessages{}) {
						t.Fatalf("a duplicate block made new work: %+v", out)
					}
					if offset.by < 0 {
						wantNileSyncError(t, err, p2p.NileFetchDuplicate, p2p.NileIgnoreSyncMessage)
					} else {
						wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
					}
				}
				h, err := c.TakeAnnouncedCandidate(x.a)
				if offset.by < 0 {
					if err != nil || h == nil || h.Batch == nil || len(h.Batch.Blocks) != 1 || h.Batch.Blocks[0].ID != f.ids[2] ||
						!h.ResultDue.Equal(f.now.Add(x.opts.Sync.Timeout)) {
						t.Fatalf("an unexpired candidate did not transfer once: %+v, %v", h, err)
					}
					f.now = req.Deadline // former buffer deadline no longer applies
					if p := c.Poll(); p.Stage != p2p.NileSourceConsumer || p.Choice != nil || !p.Until.Equal(h.ResultDue) ||
						p.Progress != (p2p.NileFetchProgress{AwaitingConsumer: true}) {
						t.Fatalf("a completed Take was treated as still buffered: %+v", p)
					}
				} else {
					if h != nil {
						t.Fatal("late Take received a candidate")
					}
					if order == "take_first" {
						wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
					} else {
						wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
					}
					wantNileUnhandedCandidateStop(t, x, req, f.now, len(raw), false, p2p.NileAnnouncementCandidateExpired)
					wantNileKeepaliveRejected(t, c, x.a, raw, p2p.NileSyncWrongSource)
				}
				duplicate, err := c.TakeAnnouncedCandidate(x.a)
				wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
				if duplicate != nil {
					t.Fatal("late or already handed candidate was transferred again")
				}
				t.Logf("%s/%s owner=%+v id=%x before_bytes=%d after=%+v acquired=%d requests=1 handoff=%t",
					order, offset.name, x.a, f.ids[2], len(raw), c.Poll().Progress, x.acquired, h != nil)
			})
		}
	}
}

func TestNileLimitedCandidateDepartureAndCancellation(t *testing.T) {
	for _, mode := range []string{"wire_departure", "wire_at_deadline", "operator_cancel_at_deadline", "window_stop", "unrelated_source_leaves"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileFollowUpFixture(t)
			c, f := x.coord, x.f
			req, raw := bufferNileLimitedCandidate(t, x)
			third := nileAnnouncementWire(1, f.ids[3][:])
			if out, err := c.ReceiveWithKeepalive(x.b, third); err != nil || out != (p2p.NileSessionMessages{}) {
				t.Fatalf("could not observe an untrusted follow-up hint: %+v, %v", out, err)
			}
			wantNileFollowUp(t, x, x.b, f.ids[3], req.Deadline)
			why := p2p.NileAnnouncementCandidateDisconnected
			const hasHint = true
			departure := []byte{0x21, 0x08, 0x08}
			switch mode {
			case "wire_departure":
				out, err := c.ReceiveWithKeepalive(x.a, departure)
				if err != nil || out.Departure == nil || out.Departure.Source != x.a || out.Departure.Stage != p2p.NileSourceBatch {
					t.Fatalf("owner departure did not use the actual buffered stage: %+v, %v", out, err)
				}
			case "wire_at_deadline":
				f.now = req.Deadline
				out, err := c.ReceiveWithKeepalive(x.a, departure)
				wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileIgnoreSyncMessage)
				if out != (p2p.NileSessionMessages{}) {
					t.Fatalf("late departure reclassified the expired candidate: %+v", out)
				}
				why = p2p.NileAnnouncementCandidateExpired
			case "operator_cancel_at_deadline":
				f.now = req.Deadline
				if err := c.Cancel(x.a); err != nil {
					t.Fatal(err)
				}
				why = p2p.NileAnnouncementCandidateCancelled
			case "window_stop":
				c.StopAnnouncements()
				c.StopAnnouncements() // cancellation remains a single stop
				why = p2p.NileAnnouncementCandidateCancelled
			case "unrelated_source_leaves":
				if err := c.Disconnect(x.b); err != nil {
					t.Fatal(err)
				}
				if p := c.Poll(); p.Stage != p2p.NileSourceBatch || p.Source != x.a || !p.Until.Equal(req.Deadline) ||
					p.Progress.BufferedBytes != len(raw) || p.Last.Kind == p2p.NileObserveAnnouncementFollowUp {
					t.Fatalf("loss of a hint source took ownership of A's candidate: %+v", p)
				}
				h, err := c.TakeAnnouncedCandidate(x.a)
				if err != nil || h == nil || h.Batch == nil || len(h.Batch.Blocks) != 1 || h.Batch.Blocks[0].ID != f.ids[2] {
					t.Fatalf("could not hand out the unchanged slot: %+v, %v", h, err)
				}
				return
			}
			wantNileUnhandedCandidateStop(t, x, req, f.now, len(raw), hasHint, why)
			wantNileKeepaliveRejected(t, c, x.a, departure, p2p.NileSyncWrongSource)
			wantNileKeepaliveRejected(t, c, x.b, third, p2p.NileSyncWrongSource)
			t.Logf("%s owner=%+v id=%x dropped_hint=%t bytes=%d reason=%s requests=1 handoffs=0",
				mode, x.a, f.ids[2], hasHint, len(raw), why)
		})
	}
}

func TestNileLimitedCandidateViewFailurePrecedesExpiry(t *testing.T) {
	for _, mode := range []string{"poll_stale", "take_stale_at_deadline", "take_view_read_failed"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileFollowUpFixture(t)
			c, f := x.coord, x.f
			req, raw := bufferNileLimitedCandidate(t, x)
			if out, err := c.ReceiveWithKeepalive(x.b, nileAnnouncementWire(1, f.ids[3][:])); err != nil || out != (p2p.NileSessionMessages{}) {
				t.Fatalf("fixture did not defer the follow-up: %+v, %v", out, err)
			}
			wantNileFollowUp(t, x, x.b, f.ids[3], req.Deadline)
			reason, next := p2p.NileStaleLocalView, p2p.NileRefreshLocalView
			switch mode {
			case "poll_stale":
				x.current.current++
			case "take_stale_at_deadline":
				f.now = req.Deadline
				x.current.current++
			case "take_view_read_failed":
				x.current.revisionErr = errors.New("fixture revision unavailable before take")
				reason, next = p2p.NileLocalReadFailed, p2p.NileInspectLocalView
			}
			if mode != "poll_stale" {
				h, err := c.TakeAnnouncedCandidate(x.a)
				wantNileViewError(t, err, reason, next)
				if h != nil {
					t.Fatalf("invalid view yielded an unverified handoff: %+v", h)
				}
			}
			note := wantNileUnhandedCandidateStop(t, x, req, f.now, len(raw), true, p2p.NileAnnouncementCandidateViewInvalid)
			wantNileViewError(t, note, reason, next)
			wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			t.Logf("%s local=%s owner=%+v id=%x dropped_hint=true bytes=%d requests=1 handoffs=0",
				mode, nileViewSummary(note.Local), note.Source, note.Candidate.ID, note.ReleasedBytes)
		})
	}
}

func TestNileLimitedCandidateDisconnectResumesInHistory(t *testing.T) {
	x := newNileFollowUpFixture(t)
	c, f := x.coord, x.f
	initial := x.current.local
	x.first = fetchNileAnnouncement(t, x.sourceFixture, x.a, x.packet, f.ids[2])
	x.announceBackup(t) // a same-ID offer existed before receiving A's block
	raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[2])
	if out, err := c.ReceiveWithKeepalive(x.a, raw); err != nil || out != (p2p.NileSessionMessages{}) {
		t.Fatalf("invalid fixture delivery: %+v, %v", out, err)
	}
	third := nileAnnouncementWire(1, f.ids[3][:])
	if out, err := c.ReceiveWithKeepalive(x.b, third); err != nil || out != (p2p.NileSessionMessages{}) {
		t.Fatalf("invalid fixture hint: %+v, %v", out, err)
	}
	wantNileFollowUp(t, x, x.b, f.ids[3], x.first.Deadline)
	if err := c.Disconnect(x.a); err != nil {
		t.Fatal(err)
	}
	note := wantNileUnhandedCandidateStop(t, x, x.first, f.now, len(raw), true, p2p.NileAnnouncementCandidateDisconnected)
	wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	wantNileKeepaliveRejected(t, c, x.a, raw, p2p.NileSyncWrongSource)
	wantNileKeepaliveRejected(t, c, x.b, x.packet, p2p.NileSyncWrongSource)
	wantNileKeepaliveRejected(t, c, x.b, third, p2p.NileSyncWrongSource)
	if p := c.Poll(); p.Choice != nil || p.Stage != p2p.NileSourcePaused {
		t.Fatalf("a backup silently re-fetched the lost candidate: %+v", p)
	}
	x.current = freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 1)
	assertNileTransitionViewUnchanged(t, x.current)
	c.Resume()
	choice := x.choose(t, x.b.Peer)
	old, err := c.Attach(choice, x.b, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
	if old != nil {
		t.Fatal("old backup connection was reused")
	}
	b := x.attach(t, choice, 31).Source
	r, err := c.ReceiveWithKeepalive(b, nileAnnouncerHello(t, 2))
	if err != nil || r.Summary == nil || r.Summary.Source != b || r.Summary.ViewRevision != 42 ||
		!slices.Equal(decodeNileSummary(t, r.Summary.Message), []p2p.NileChainPoint{initial.Head}) {
		t.Fatalf("the fresh history exchange did not prove the last trusted #1: %+v, %v", r, err)
	}
	out, err := c.ReceiveWithKeepalive(b, f.reply(1, 2))
	if err != nil || out.Fetch == nil || !slices.Equal(decodeNileFetchRequest(t, out.Fetch.Message), [][32]byte{f.ids[2]}) {
		t.Fatalf("the history request did not consist only of missing #2: %+v, %v", out, err)
	}
	if msg, err := c.ReceiveWithKeepalive(b, raw); err != nil || msg != (p2p.NileSessionMessages{}) {
		t.Fatalf("could not receive the actual #2 on the fresh history connection: %+v, %v", msg, err)
	}
	h := takeNileGuardedHistoryFixture(t, x.sourceFixture, b, 2, 2)
	claim, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
	if err != nil || claim.Status != p2p.NileHistoryNeedsRecheck || claim.Local != x.current.local || claim.Matched != 0 {
		t.Fatalf("recovery proceeded beyond the confirmed head without proof: %+v, %v", claim, err)
	}
	wantNileGuardPending(t, c, b)
	t.Logf("disconnect initial=%s released_owner=%+v released_id=%x bytes=%d fresh=%s new_source=%+v summary=%x fetch=%x choices=2 HELLOs=4 live_requests=1 historical_requests=1 live_handoffs=0 historical_handoffs=1",
		nileViewSummary(initial), note.Source, note.Candidate.ID, note.ReleasedBytes, nileViewSummary(claim.Local), b, r.Summary.Message, out.Fetch.Message)
}

func TestNileLimitedCandidateCompletedTakeRemainsUnresolved(t *testing.T) {
	for _, mode := range []string{"connection_lost", "operator_stop"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileFollowUpFixture(t)
			c, f := x.coord, x.f
			req, _ := bufferNileLimitedCandidate(t, x)
			f.now = req.Deadline.Add(-time.Nanosecond)
			h, err := c.TakeAnnouncedCandidate(x.a)
			if err != nil || h == nil || h.Batch == nil || len(h.Batch.Blocks) != 1 || h.Batch.Blocks[0].ID != f.ids[2] {
				t.Fatalf("did not transfer the candidate before expiry: %+v, %v", h, err)
			}
			f.now = req.Deadline
			if mode == "connection_lost" {
				if err := c.Disconnect(x.a); err != nil {
					t.Fatal(err)
				}
				if p := c.Poll(); p.Stage != p2p.NileSourceConsumer || !p.Until.Equal(h.ResultDue) ||
					p.Progress != (p2p.NileFetchProgress{AwaitingConsumer: true}) {
					t.Fatalf("the former buffer deadline still controlled the completed handoff: %+v", p)
				}
				f.now = h.ResultDue
			} else {
				c.StopAnnouncements()
			}
			p := c.Poll()
			if p.Stage != p2p.NileSourceAnnouncementReview || p.Choice != nil || p.Last.Kind == p2p.NileStopAnnouncementCandidateRecheck {
				t.Fatalf("a completed Take became retryable without knowing its result: %+v", p)
			}
			wantNileConsumerBlocked(t, c)
			wantNileConsumerReportRejected(t, c, h.Receipt)
			if again, err := c.TakeAnnouncedCandidate(x.a); again != nil || err == nil {
				t.Fatalf("the already delivered body could be delivered again: %+v, %v", again, err)
			}
			result, err := c.RecheckAnnouncementResult()
			if err != nil || result.Status != p2p.NileAnnouncementUncertain || result.Local != x.current.local || result.Candidate.ID != f.ids[2] {
				t.Fatalf("rehydrating the view forgot the outstanding consumer decision: %+v, %v", result, err)
			}
			wantNileConsumerBlocked(t, c)
			t.Logf("%s completed_take id=%x owner=%+v local=%s requests=1 handoffs=1 repeat=0 disposition=%s",
				mode, f.ids[2], x.a, nileViewSummary(result.Local), result.Status)
		})
	}
}

func TestNileLimitedCandidateRecheckDoesNotChangeLegacyBufferExpiry(t *testing.T) {
	for _, mode := range []string{"legacy", "standalone_P15"} {
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 1)
			assertNileTransitionViewUnchanged(t, x.current)
			if mode == "standalone_P15" {
				startNileIdleRecheck(t, x, time.Second)
			} else {
				beginNileAnnouncements(t, x)
			}
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 19}
			attachNileAnnouncer(t, x, a)
			admitNileAnnouncer(t, x, a)
			f := &nileAnnouncementRetryFixture{sourceFixture: x, a: a, packet: nileAnnouncementWire(1, x.f.ids[2][:])}
			req, _ := bufferNileLimitedCandidate(t, f)
			x.f.now = req.Deadline
			if p := x.coord.Poll(); p.Stage != p2p.NileSourceAnnouncements || !p.Until.IsZero() || p.Last.Kind != p2p.NileStopConsumer {
				t.Fatalf("limited candidate policy changed the original %s behavior: %+v", mode, p)
			}
		})
	}
}
