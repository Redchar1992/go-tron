package p2p_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func newNileFollowUpFixture(t *testing.T) *nileAnnouncementRetryFixture {
	t.Helper()
	x := newNileGuardedHistoryFixture(t, 1)
	assertNileTransitionViewUnchanged(t, x.current)
	s := x.attach(t, x.choose(t, "fixture-A"), 9).Source
	m := wantNileHeadMatch(t, x, s, nileAnnouncerHello(t, 1))
	if err := x.coord.StartAnnouncementsFromHeadMatch(*m, time.Second); err != nil {
		t.Fatal(err)
	}
	a := p2p.NileSyncSource{Peer: s.Peer, Connection: 19}
	b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 25}
	for _, src := range []p2p.NileSyncSource{a, b} {
		attachNileAnnouncer(t, x, src)
		admitNileAnnouncer(t, x, src)
	}
	return &nileAnnouncementRetryFixture{sourceFixture: x, a: a, b: b, packet: nileAnnouncementWire(1, x.f.ids[2][:])}
}

func wantNileFollowUp(t *testing.T, x *nileAnnouncementRetryFixture, source p2p.NileSyncSource, id [32]byte,
	deadline time.Time) p2p.NileAnnouncementFollowUpHint {
	t.Helper()
	p := x.coord.Poll()
	var h p2p.NileAnnouncementFollowUpHint
	if p.Choice != nil || p.Source != x.a || !p.Until.Equal(deadline) || p.Progress.Requested != 1 ||
		p.Last.Kind != p2p.NileObserveAnnouncementFollowUp || !errors.As(p.Last.Err, &h) ||
		h.Source != source || h.ViewRevision != x.current.local.Revision || h.LocalHead != x.current.local.Head ||
		h.Pending != (p2p.NileChainPoint{Number: 2, ID: x.f.ids[2]}) ||
		h.Announced != (p2p.NileChainPoint{Number: 3, ID: id}) || !h.Deadline.Equal(deadline) {
		t.Fatalf("follow-up hint was not observational and bound to the original slot: %+v, %+v", p, h)
	}
	return h
}

func TestNileAnnouncementFollowUpPreservesDirectSuccessor(t *testing.T) {
	for _, mode := range []string{"clean", "gap_without_parent", "future_inflight", "future_buffered", "both_buffered", "duplicate_parent"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileFollowUpFixture(t)
			c, f := x.coord, x.f
			third := nileAnnouncementWire(1, f.ids[3][:])
			if mode == "gap_without_parent" {
				r, err := c.ReceiveWithKeepalive(x.b, third)
				if err != nil || r.Fetch != nil || r.History == nil || r.History.Reason != p2p.NileAnnouncementGap || r.History.Announced.ID != f.ids[3] {
					t.Fatalf("true gap did not request a historical recheck: %+v, %v", r, err)
				}
				return
			}
			req := fetchNileAnnouncement(t, x.sourceFixture, x.a, x.packet, f.ids[2])
			raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[2])
			collect := func() {
				r, err := c.ReceiveWithKeepalive(x.a, raw)
				if err != nil || r != (p2p.NileSessionMessages{}) {
					t.Errorf("direct successor did not enter the original fetch: %+v, %v", r, err)
				}
			}
			if mode != "future_inflight" {
				collect()
			}
			if mode != "clean" {
				switch mode {
				case "both_buffered":
					third = nileAnnouncementWire(1, f.ids[3][:], f.ids[2][:])
				case "duplicate_parent":
					third = x.packet
				}
				before := c.Poll()
				r, err := c.ReceiveWithKeepalive(x.b, third)
				p := c.Poll()
				t.Logf("%s anchor=%s requested=2/%x higher=3/%x stage=%s buffered=%d→%d deadline_same=%t history=%t second_fetch=%t",
					mode, nileViewSummary(x.current.local), f.ids[2], f.ids[3], p.Stage, before.Progress.BufferedBytes, p.Progress.BufferedBytes,
					p.Until.Equal(req.Deadline), r.History != nil, r.Fetch != nil)
				if err != nil || r != (p2p.NileSessionMessages{}) || p.Source != x.a || !p.Until.Equal(req.Deadline) || p.Progress != before.Progress {
					t.Errorf("the announcement interrupted or duplicated work: %+v, %v, %+v", r, err, p)
				}
				if mode == "duplicate_parent" {
					if p.Last.Kind == p2p.NileObserveAnnouncementFollowUp {
						t.Fatal("the original ID is not a future hint")
					}
				} else {
					wantNileFollowUp(t, x, x.b, f.ids[3], req.Deadline)
				}
			}
			if mode == "future_inflight" {
				collect()
			}
			h, err := c.TakeAnnouncedCandidate(x.a)
			if err != nil || h == nil || h.Batch == nil || len(h.Batch.Blocks) != 1 || h.Batch.Blocks[0].ID != f.ids[2] ||
				h.Batch.Anchor != x.current.local.Head || c.Poll().Progress.BufferedBytes != 0 {
				t.Errorf("lost the original, exact #2 candidate: %+v, %v", h, err)
			}
		})
	}
}

func TestNileAnnouncementFollowUpChecksWholePacket(t *testing.T) {
	for _, mode := range []string{"direct_then_hint", "hint_then_conflicting_direct", "conflicting_direct_then_hint", "hint_then_conflicting_canonical", "competing_hints_in_packet", "larger_gap", "duplicate_hint_in_packet"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileFollowUpFixture(t)
			c, f := x.coord, x.f
			req := fetchNileAnnouncement(t, x.sourceFixture, x.a, x.packet, f.ids[2])
			raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[2])
			if _, err := c.ReceiveWithKeepalive(x.a, raw); err != nil {
				t.Fatal(err)
			}
			before := c.Poll()
			other2, other1, other3 := f.ids[2], f.ids[1], f.ids[3]
			other2[31] ^= 1
			other1[31] ^= 1
			other3[31] ^= 1
			id4 := syntheticNileID(4)
			var packet [][]byte
			reason, badID := p2p.NileAnnouncementConflict, other2
			switch mode {
			case "direct_then_hint":
				packet = [][]byte{f.ids[2][:], f.ids[3][:]}
			case "hint_then_conflicting_direct":
				packet = [][]byte{f.ids[3][:], other2[:]}
			case "conflicting_direct_then_hint":
				packet = [][]byte{other2[:], f.ids[3][:]}
			case "hint_then_conflicting_canonical":
				packet, badID = [][]byte{f.ids[3][:], other1[:]}, other1
			case "competing_hints_in_packet":
				packet, badID = [][]byte{f.ids[3][:], other3[:]}, other3
			case "larger_gap":
				packet, reason, badID = [][]byte{f.ids[3][:], id4[:], f.ids[2][:]}, p2p.NileAnnouncementGap, id4
			case "duplicate_hint_in_packet":
				packet = [][]byte{f.ids[3][:], f.ids[3][:], f.ids[2][:]}
			}
			out, err := c.ReceiveWithKeepalive(x.b, nileAnnouncementWire(1, packet...))
			p := c.Poll()
			switch mode {
			case "direct_then_hint":
				if err != nil || out != (p2p.NileSessionMessages{}) || p.Progress != before.Progress {
					t.Fatalf("reverse packet order dropped the buffered block: %+v, %v, %+v", out, err, p)
				}
				wantNileFollowUp(t, x, x.b, f.ids[3], req.Deadline)
			case "duplicate_hint_in_packet":
				wantNileSyncError(t, err, p2p.NileAnnouncementPacketDup, p2p.NileIgnoreSyncMessage)
				if out != (p2p.NileSessionMessages{}) || p.Progress != before.Progress || p.Last.Kind == p2p.NileObserveAnnouncementFollowUp {
					t.Fatalf("duplicate inside a packet was partially consumed: %+v, %+v", out, p)
				}
			default:
				if err != nil || out.Fetch != nil || out.History == nil || out.History.Reason != reason ||
					out.History.Announced.ID != badID || p.Stage != p2p.NileSourcePaused || p.Choice != nil || p.Last.Kind != p2p.NileStopAnnouncementHistory {
					t.Fatalf("accepting a hint masked an actual conflict or larger gap: %+v, %v, %+v", out, err, p)
				}
			}
			t.Logf("%s local=%s original=2/%x input_IDs=%x last=%s buffered=%d→%d requests=1 handoffs=0",
				mode, nileViewSummary(x.current.local), f.ids[2], packet, p.Last.Kind, before.Progress.BufferedBytes, p.Progress.BufferedBytes)
		})
	}
}

func TestNileAnnouncementFollowUpOneSlotAndGenerationBound(t *testing.T) {
	x := newNileFollowUpFixture(t)
	c, f := x.coord, x.f
	req := fetchNileAnnouncement(t, x.sourceFixture, x.a, x.packet, f.ids[2])
	first := nileAnnouncementWire(1, f.ids[3][:])
	if out, err := c.ReceiveWithKeepalive(x.b, first); err != nil || out != (p2p.NileSessionMessages{}) {
		t.Fatalf("first hint made work: %+v, %v", out, err)
	}
	h := wantNileFollowUp(t, x, x.b, f.ids[3], req.Deadline)
	for i := 0; i < 256; i++ {
		varied := f.ids[3]
		varied[31] = byte(i)
		// Distinct unproven claims across packets are not local fork
		// evidence, nor an opportunity to grow or replace the slot.
		out, err := c.ReceiveWithKeepalive(x.b, nileAnnouncementWire(1, varied[:]))
		if err != nil || out != (p2p.NileSessionMessages{}) {
			t.Fatalf("unproved alternate follow-up drove work: %+v, %v", out, err)
		}
	}
	if wantNileFollowUp(t, x, x.b, f.ids[3], req.Deadline) != h || c.Poll().Progress.BufferedBytes != 0 {
		t.Fatal("follow-up observations accumulated, replaced the slot, or retained body bytes")
	}
	oversized := make([][]byte, 33)
	for i := range oversized {
		id := f.ids[3]
		id[31] = byte(i)
		oversized[i] = id[:]
	}
	if got, err := c.ReceiveWithKeepalive(x.b, nileAnnouncementWire(1, oversized...)); got != (p2p.NileSessionMessages{}) {
		t.Fatalf("oversize announcement produced work: %+v, %v", got, err)
	} else {
		wantNileSyncError(t, err, p2p.NileAnnouncementLimit, p2p.NileIgnoreSyncMessage)
	}
	wantNileFollowUp(t, x, x.b, f.ids[3], req.Deadline)
	if err := c.Disconnect(x.b); err != nil {
		t.Fatal(err)
	}
	if p := c.Poll(); p.Last.Kind == p2p.NileObserveAnnouncementFollowUp || p.Source != x.a || !p.Until.Equal(req.Deadline) {
		t.Fatalf("retired hint generation remained usable or interrupted A: %+v", p)
	}
	wantNileKeepaliveRejected(t, c, x.b, first, p2p.NileSyncWrongSource)
	fresh := p2p.NileSyncSource{Peer: x.b.Peer, Connection: 29}
	attachNileAnnouncer(t, x.sourceFixture, fresh)
	wantNileKeepaliveRejected(t, c, fresh, first, p2p.NileSyncNoRequest)
	admitNileAnnouncer(t, x.sourceFixture, fresh)
	newID := f.ids[3]
	newID[31] ^= 1
	if out, err := c.ReceiveWithKeepalive(fresh, nileAnnouncementWire(1, newID[:])); err != nil || out != (p2p.NileSessionMessages{}) {
		t.Fatalf("valid fresh hint did unrelated work: %+v, %v", out, err)
	}
	wantNileFollowUp(t, x, fresh, newID, req.Deadline)
	raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[2])
	takeNileAnnouncementForConsumer(t, x.sourceFixture, x.a, raw, p2p.NileChainPoint{Number: 2, ID: f.ids[2]})
	if p := c.Poll(); p.Stage != p2p.NileSourceConsumer || p.Last.Kind == p2p.NileObserveAnnouncementFollowUp || p.Progress.BufferedBytes != 0 {
		t.Fatalf("hint survived the exact candidate handoff: %+v", p)
	}
	t.Logf("256 claims + over-limit packet: first_slot=%x generation=%+v fresh_slot=%x generation=%+v; local=%s requests=1 handoffs=1 peak_body_bytes=%d",
		h.Announced.ID, h.Source, newID, fresh, nileViewSummary(x.current.local), len(raw))
}

func TestNileAnnouncementFollowUpDoesNotBecomeASavedRetry(t *testing.T) {
	for _, mode := range []string{"hint_only", "hint_with_exact_direct_offer"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileFollowUpFixture(t)
			c, f := x.coord, x.f
			x.first = fetchNileAnnouncement(t, x.sourceFixture, x.a, x.packet, f.ids[2])
			cutoff := x.first.Deadline.Add(x.opts.Sync.Timeout)
			points := [][]byte{f.ids[3][:]}
			if mode == "hint_with_exact_direct_offer" {
				points = append(points, f.ids[2][:])
			}
			packet := nileAnnouncementWire(1, points...)
			if out, err := c.ReceiveWithKeepalive(x.b, packet); err != nil || out != (p2p.NileSessionMessages{}) {
				t.Fatalf("hint changed in-flight work: %+v, %v", out, err)
			}
			wantNileFollowUp(t, x, x.b, f.ids[3], x.first.Deadline)
			f.now = x.first.Deadline
			p := c.Poll()
			if p.Last.Kind == p2p.NileObserveAnnouncementFollowUp || !p.Until.Equal(cutoff) || p.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("A's request timeout kept old metadata or moved the P22 deadline: %+v", p)
			}
			if mode == "hint_only" {
				wantNileBoundedEvidenceWait(t, p, cutoff)
				wantNileAnnouncementNoRetry(t, c, p2p.NileAnnouncementRetryNoEvidence, p2p.NileWaitForFreshAnnouncement)
				f.now = cutoff
				out, err := c.ReceiveWithKeepalive(x.b, packet)
				wantNileSyncError(t, err, p2p.NileAnnouncementRetryExpired, p2p.NileVerifyAncestor)
				stop := c.Poll()
				var reason p2p.NileAnnouncementRoundRecheck
				if out != (p2p.NileSessionMessages{}) || stop.Stage != p2p.NileSourcePaused || stop.Choice != nil ||
					!errors.As(stop.Last.Err, &reason) || reason.Reason != p2p.NileAnnouncementRetryExpired ||
					!reason.Cutoff.Equal(cutoff) || reason.Announced.ID != f.ids[2] {
					t.Fatalf("late hint restarted the round instead of preserving P22's local stop: %+v, %+v", out, stop)
				}
				t.Logf("only future=3/%x; cutoff=%s preserved prior requested=2/%x; requests=1 handoffs=0 local=%s",
					f.ids[3], cutoff.UTC(), f.ids[2], nileViewSummary(x.current.local))
				return
			}
			if p.Stage != p2p.NileSourceAnnouncementRetry || p.Source != x.b || p.Choice != nil {
				t.Fatalf("the exact #2 in the mixed packet did not remain an ordinary offer: %+v", p)
			}
			retry, err := c.TakeAnnouncementRetry()
			if err != nil || retry == nil || retry.Source != x.b || !retry.Deadline.Equal(cutoff) ||
				!slices.Equal(decodeNileFetchRequest(t, retry.Message), [][32]byte{f.ids[2]}) || c.Poll().Last.Kind == p2p.NileObserveAnnouncementFollowUp {
				t.Fatalf("retry borrowed the old slot's future hint: %+v, %v", retry, err)
			}
			raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[2])
			wantNileKeepaliveRejected(t, c, x.a, raw, p2p.NileSyncWrongSource)
			takeNileAnnouncementForConsumer(t, x.sourceFixture, x.b, raw, p2p.NileChainPoint{Number: 2, ID: f.ids[2]})
			t.Logf("same-ID evidence from B requested only #2 again; future=%x retry=%x requests=2 handoffs=1 local=%s",
				f.ids[3], retry.Message, nileViewSummary(x.current.local))
		})
	}
}

func TestNileAnnouncementFollowUpNeedsCanonicalParentAndFreshAdmission(t *testing.T) {
	x := newNileFollowUpFixture(t)
	c, f := x.coord, x.f
	start := x.current.local
	req := fetchNileAnnouncement(t, x.sourceFixture, x.a, x.packet, f.ids[2])
	third := nileAnnouncementWire(1, f.ids[3][:])
	if out, err := c.ReceiveWithKeepalive(x.b, third); err != nil || out != (p2p.NileSessionMessages{}) {
		t.Fatalf("an isolated future claim generated work: %+v, %v", out, err)
	}
	hint := wantNileFollowUp(t, x, x.b, f.ids[3], req.Deadline)
	raw2 := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[2])
	p2 := p2p.NileChainPoint{Number: 2, ID: f.ids[2]}
	h2 := takeNileAnnouncementForConsumer(t, x.sourceFixture, x.a, raw2, p2)
	claim, err := c.ReportAnnouncementResult(h2.Receipt, p2p.NileAnnouncementReportedUnknown)
	if err != nil || claim.Status != p2p.NileAnnouncementUncertain || claim.Local != start || claim.Candidate != p2 {
		t.Fatalf("unconfirmed #2 or #3 hint moved local progress: %+v, %v", claim, err)
	}
	f.now = h2.ResultDue.Add(time.Hour)
	wantNileConsumerBlocked(t, c)
	wantNileConsumerReportRejected(t, c, h2.Receipt)
	wantNileKeepaliveRejected(t, c, x.b, third, p2p.NileSyncWrongSource)
	x.current = freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 2)
	assertNileTransitionViewUnchanged(t, x.current)
	verified, err := c.RecheckAnnouncementResult()
	wantNileCanonicalInclusion(t, verified, err, x.a, start, x.current.local, p2)
	c.Resume()
	newHistory := x.attach(t, x.choose(t, x.b.Peer), 31).Source
	m := wantNileHeadMatch(t, x.sourceFixture, newHistory, nileAnnouncerHello(t, 2))
	if err := c.StartAnnouncementsFromHeadMatch(*m, time.Second); err != nil {
		t.Fatal(err)
	}
	b := p2p.NileSyncSource{Peer: x.b.Peer, Connection: 37}
	attachNileAnnouncer(t, x.sourceFixture, b)
	wantNileKeepaliveRejected(t, c, b, third, p2p.NileSyncNoRequest)
	admitNileAnnouncer(t, x.sourceFixture, b)
	wantNileKeepaliveRejected(t, c, x.b, third, p2p.NileSyncWrongSource)
	wantNileKeepaliveRejected(t, c, newHistory, third, p2p.NileSyncWrongSource)
	wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	if p := c.Poll(); p.Stage != p2p.NileSourceAnnouncements || p.Choice != nil || p.Last.Kind == p2p.NileObserveAnnouncementFollowUp ||
		p.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("the expired hint preloaded the new window: %+v", p)
	}
	fresh := fetchNileAnnouncement(t, x.sourceFixture, b, third, f.ids[3])
	raw3 := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
	h3 := takeNileAnnouncementForConsumer(t, x.sourceFixture, b, raw3, p2p.NileChainPoint{Number: 3, ID: f.ids[3]})
	if h3.Receipt == h2.Receipt || h3.Batch.Anchor != verified.Local.Head || h3.Batch.ViewRevision != 42 {
		t.Fatalf("the fresh #3 candidate inherited the old request: %+v", h3)
	}
	t.Logf("start=%s returned=2/%x hint=3/%x hint_source=%+v verified=%s new_source=%+v fresh_fetch=%x choices=2 HELLOs=5 requests=2 handoffs=2 body_peaks=%d/%d",
		nileViewSummary(start), f.ids[2], hint.Announced.ID, hint.Source, nileViewSummary(verified.Local), b, fresh.Message, len(raw2), len(raw3))
}

func TestNileAnnouncementFollowUpFailureResumesAtTrustedHead(t *testing.T) {
	for _, mode := range []string{"round_timeout", "stale_before_packet", "stale_after_packet_reads"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileFollowUpFixture(t)
			c, f := x.coord, x.f
			start := x.current.local
			req := fetchNileAnnouncement(t, x.sourceFixture, x.a, x.packet, f.ids[2])
			third := nileAnnouncementWire(1, f.ids[3][:])
			if msg, err := c.ReceiveWithKeepalive(x.b, third); err != nil || msg != (p2p.NileSessionMessages{}) {
				t.Fatalf("fixture did not defer #3: %+v, %v", msg, err)
			}
			wantNileFollowUp(t, x, x.b, f.ids[3], req.Deadline)
			if mode == "round_timeout" {
				cutoff := req.Deadline.Add(x.opts.Sync.Timeout)
				f.now = req.Deadline
				wantNileBoundedEvidenceWait(t, c.Poll(), cutoff)
				f.now = cutoff
				p := c.Poll()
				var note p2p.NileAnnouncementRoundRecheck
				if !errors.As(p.Last.Err, &note) || note.Announced.ID != f.ids[2] || note.Local != start ||
					!note.Cutoff.Equal(cutoff) || note.Reason != p2p.NileAnnouncementRetryExpired {
					t.Fatalf("hint replaced the failed round's canonical diagnosis: %+v, %+v", p, note)
				}
			} else {
				old := x.current
				checks, frame := 0, third
				if mode == "stale_before_packet" {
					old.current++
				} else {
					// Scan a real older canonical row after noticing #3. A
					// revision change at the final check must win over it.
					frame = nileAnnouncementWire(1, f.ids[3][:], f.ids[0][:], f.ids[2][:])
					old.beforeCheck = func() {
						checks++
						if checks == 2 {
							old.current++
						}
					}
				}
				out, err := c.ReceiveWithKeepalive(x.b, frame)
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
				if p := c.Poll(); out != (p2p.NileSessionMessages{}) || p.Last.Kind != p2p.NileStopLocal || p.Last.Err != err ||
					(mode == "stale_after_packet_reads" && (checks != 2 || !slices.Contains(old.reads, "canonical:0@41"))) {
					t.Fatalf("stale packet used an outdated hint/anchor: %+v, %+v checks=%d reads=%v", out, p, checks, old.reads)
				}
			}
			if p := c.Poll(); p.Stage != p2p.NileSourcePaused || p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) ||
				p.Last.Kind == p2p.NileObserveAnnouncementFollowUp {
				t.Fatalf("failed request silently kept deferred work: %+v", p)
			}
			wantNileKeepaliveRejected(t, c, x.b, third, p2p.NileSyncWrongSource)
			x.current = freshNileHistoryGuardView(x.sourceFixture, 43, 0, 1, 1)
			assertNileTransitionViewUnchanged(t, x.current)
			c.Resume()
			b := x.attach(t, x.choose(t, x.b.Peer), 31).Source
			r, err := c.ReceiveWithKeepalive(b, nileAnnouncerHello(t, 2))
			if err != nil || r.Summary == nil || r.Summary.Source != b || r.Summary.ViewRevision != 43 ||
				!slices.Equal(decodeNileSummary(t, r.Summary.Message), []p2p.NileChainPoint{start.Head}) {
				t.Fatalf("history did not restart at the still-trusted #1: %+v, %v", r, err)
			}
			out, err := c.ReceiveWithKeepalive(b, f.reply(1, 2))
			if err != nil || out.Fetch == nil || !slices.Equal(decodeNileFetchRequest(t, out.Fetch.Message), [][32]byte{f.ids[2]}) {
				t.Fatalf("history asked for the hinted #3 rather than the missing #2: %+v, %v", out, err)
			}
			raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[2])
			if got, err := c.ReceiveWithKeepalive(b, raw); err != nil || got != (p2p.NileSessionMessages{}) {
				t.Fatalf("recovery body did not match the new request: %+v, %v", got, err)
			}
			h := takeNileGuardedHistoryFixture(t, x.sourceFixture, b, 2, 2)
			claim, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
			if err != nil || claim.Status != p2p.NileHistoryNeedsRecheck || claim.Local != x.current.local {
				t.Fatalf("history fallback bypassed P16 reconciliation: %+v, %v", claim, err)
			}
			wantNileGuardPending(t, c, b)
			t.Logf("%s original=%s resume=%s requested=2/%x unused_hint=3/%x choices=2 HELLOs=4 summaries=1 live_requests=1 history_requests=1 handoffs=1 peak_body_bytes=%d",
				mode, nileViewSummary(start), nileViewSummary(x.current.local), f.ids[2], f.ids[3], len(raw))
		})
	}
}

func TestNileAnnouncementFollowUpDoesNotChangeLegacyGapPolicy(t *testing.T) {
	for _, mode := range []string{"legacy", "standalone_P15"} {
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 1)
			assertNileTransitionViewUnchanged(t, x.current)
			if mode == "standalone_P15" {
				startNileIdleRecheck(t, x, time.Second)
			} else {
				beginNileAnnouncements(t, x)
			}
			c, f := x.coord, x.f
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 19}
			b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 25}
			for _, peer := range []p2p.NileSyncSource{a, b} {
				attachNileAnnouncer(t, x, peer)
				admitNileAnnouncer(t, x, peer)
			}
			fetchNileAnnouncement(t, x, a, nileAnnouncementWire(1, f.ids[2][:]), f.ids[2])
			out, err := c.ReceiveWithKeepalive(b, nileAnnouncementWire(1, f.ids[3][:]))
			if err != nil || out.History == nil || out.History.Reason != p2p.NileAnnouncementGap || out.Fetch != nil ||
				c.Poll().Stage != p2p.NileSourcePaused {
				t.Fatalf("limited follow-up policy leaked into %s: %+v, %v", mode, out, err)
			}
		})
	}
}
