package p2p_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func TestNileHeadMatchKeepaliveEightCases(t *testing.T) {
	for _, mode := range []string{"pre_hello", "matched_ping", "matched_pong", "last_ns", "expired", "stale", "departed", "fresh_live"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileGuardedHistoryFixture(t, 2)
			c, f := x.coord, x.f
			assertNileTransitionViewUnchanged(t, x.current)
			a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
			wire := []byte{0x22, 0xc0}
			if mode == "pre_hello" {
				wantNileKeepaliveRejected(t, c, a, wire, p2p.NileSyncNoRequest)
				return
			}
			match := wantNileHeadMatch(t, x, a, nileAnnouncerHello(t, 2))
			before := c.Poll()
			if before.Stage != p2p.NileSourceHeadMatched || !before.Until.Equal(match.Deadline) {
				t.Fatalf("fixture has no pending same-head choice: %+v", before)
			}
			switch mode {
			case "last_ns":
				f.now = match.Deadline.Add(-time.Nanosecond)
			case "expired":
				f.now = match.Deadline
			case "stale":
				x.current.current++
			case "departed":
				if err := c.Disconnect(a); err != nil {
					t.Fatal(err)
				}
			case "fresh_live":
				if err := c.StartAnnouncementsFromHeadMatch(*match, time.Minute); err != nil {
					t.Fatal(err)
				}
				fresh := p2p.NileSyncSource{Peer: a.Peer, Connection: 37}
				attachNileAnnouncer(t, x, fresh)
				wantNileKeepaliveRejected(t, c, fresh, wire, p2p.NileSyncNoRequest)
				admitNileKeepaliveAnnouncer(t, x, fresh)
				wantNileKeepalivePong(t, c, fresh)
				wantNileKeepaliveRejected(t, c, a, wire, p2p.NileSyncWrongSource)
				return
			case "matched_pong":
				wire[0] = 0x23
			}
			out, err := c.ReceiveWithKeepalive(a, wire)
			var reply []byte
			if out.Pong != nil {
				reply = out.Pong.Message
			}
			t.Logf("%s local=%s source=%+v stage_before=%s observed=%s due=%s control=%x reply=%x error=%v",
				mode, nileViewSummary(x.current.local), a, before.Stage, f.now.UTC(), match.Deadline.UTC(), wire, reply, err)
			switch mode {
			case "expired", "stale", "departed":
				if err == nil || out != (p2p.NileSessionMessages{}) {
					t.Fatalf("ineligible connection received output: %+v, %v", out, err)
				}
				return
			}
			if err != nil || out.Departure != nil || out.NileSourceMessages != (p2p.NileSourceMessages{}) {
				t.Errorf("valid control frame was not passive on the matched connection: %+v, %v", out, err)
			}
			if mode == "matched_pong" {
				if out.Pong != nil {
					t.Errorf("reflected PONG: %+v", out.Pong)
				}
			} else if out.Pong == nil || out.Pong.Source != a || !bytes.Equal(out.Pong.Message, []byte{0x23, 0xc0}) {
				t.Errorf("no source-bound 23c0 while awaiting mode choice: %+v", out.Pong)
			}
			if after := c.Poll(); after != before {
				t.Fatalf("control changed the original phase, source, deadline or work: %+v -> %+v", before, after)
			}
			if err := c.StartAnnouncementsFromHeadMatch(*match, time.Minute); err != nil {
				t.Fatalf("control consumed the explicit mode choice: %v", err)
			}
		})
	}
}

func newNileHeadMatchKeepaliveFixture(t *testing.T) (*sourceFixture, p2p.NileSyncSource, *p2p.NileHeadMatch) {
	t.Helper()
	x := newNileGuardedHistoryFixture(t, 2)
	assertNileTransitionViewUnchanged(t, x.current)
	source := x.attach(t, x.choose(t, "fixture-A"), 9).Source
	// Compare the complete head and even a higher peer solid in our
	// unfinalized tail; the latter does not promote our own solid.
	match := wantNileHeadMatch(t, x, source, helloBytes(t, nileTransitionPeer(t, x, 2, 2)))
	return x, source, match
}

func TestNileHeadMatchKeepaliveCopiesAndIngress(t *testing.T) {
	x, a, match := newNileHeadMatchKeepaliveFixture(t)
	c := x.coord
	before, acquisitions := c.Poll(), x.acquired
	first := wantNileKeepalivePong(t, c, a)
	second := wantNileKeepalivePong(t, c, a)
	// The fixture helper has already cleared both input buffers separately.
	first.Message[0], first.Message[1], first.Source.Connection = 0, 0, 48
	if second.Source != a || !bytes.Equal(second.Message, []byte{0x23, 0xc0}) {
		t.Fatalf("one reply changed an independently returned reply: %+v", second)
	}
	wantNileKeepalivePong(t, c, a)
	wantNilePongIgnored(t, c, a)
	for _, payload := range [][]byte{{0x22}, {0x22, 0}, {0x22, 0xc0, 0}, {0x23}, {0x23, 0}, {0x23, 0xc0, 0}} {
		wantNileKeepaliveRejected(t, c, a, payload, p2p.NileSyncInvalidKeepalive)
	}
	for _, wrong := range []p2p.NileSyncSource{{Peer: a.Peer, Connection: 8}, {Peer: "fixture-B", Connection: a.Connection}} {
		wantNileKeepaliveRejected(t, c, wrong, []byte{0x22, 0xc0}, p2p.NileSyncWrongSource)
		wantNileKeepaliveRejected(t, c, wrong, []byte{0x23, 0xc0}, p2p.NileSyncWrongSource)
	}
	for _, wire := range [][]byte{{0x22, 0xc0}, {0x23, 0xc0}} {
		r, err := c.Receive(a, wire)
		wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
		if r != (p2p.NileSourceMessages{}) {
			t.Fatalf("ordinary Receive accepted a control frame as work: %+v", r)
		}
	}
	if p := c.Poll(); p != before || x.acquired != acquisitions || !p.Until.Equal(match.Deadline) || p.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("passive control changed the choice or reacquired the local view: %+v -> %+v", before, p)
	}
	t.Logf("source=%+v phase=%s due=%s 22c0→23c0 copies=3 unsolicited_pong_replies=0 malformed=6 wrong_source=4 ordinary_control_replies=0 requests=0 handoffs=0 unchanged=%s",
		a, before.Stage, before.Until.UTC(), nileViewSummary(x.current.local))
}

func TestNileHeadMatchKeepaliveRejectedOrDeparted(t *testing.T) {
	for _, mode := range []string{"ordinary_same_head", "same_height_fork", "different_solid", "departed"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileGuardedHistoryFixture(t, 2)
			c := x.coord
			assertNileTransitionViewUnchanged(t, x.current)
			src := x.attach(t, x.choose(t, "fixture-A"), 9).Source
			switch mode {
			case "ordinary_same_head":
				out, err := c.Receive(src, nileAnnouncerHello(t, 2))
				wantNileViewError(t, err, p2p.NilePeerNotAhead, p2p.NileSelectAnotherPeer)
				if out != (p2p.NileSourceMessages{}) {
					t.Fatalf("ordinary history-only Receive opened a same-head choice: %+v", out)
				}
			case "departed":
				m := wantNileHeadMatch(t, x, src, nileAnnouncerHello(t, 2))
				wantNileKeepalivePong(t, c, src)
				d := wantNileDeparture(t, c, src, []byte{0x21, 0x08, 0x08}, p2p.NileSourceHeadMatched, 8, true, true)
				wantNileSyncError(t, c.StartAnnouncementsFromHeadMatch(*m, time.Minute), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
				wantNileDepartureCause(t, c.Poll(), *d)
			default:
				peer := nileTransitionPeer(t, x, 1, 2)
				reason := p2p.NilePeerNotAhead
				if mode == "same_height_fork" {
					peer.HeadBlockId.Hash[31] ^= 1
				} else {
					peer.SolidBlockId.Hash[31] ^= 1
					reason = p2p.NileSolidConflict
				}
				out, err := c.ReceiveHistoryHelloForTransition(src, helloBytes(t, peer))
				wantNileViewError(t, err, reason, p2p.NileSelectAnotherPeer)
				if out != (p2p.NileHistoryHelloResult{}) {
					t.Fatalf("unmatched chain produced a mode choice or summary: %+v", out)
				}
			}
			wantNileKeepaliveRejected(t, c, src, []byte{0x22, 0xc0}, p2p.NileSyncWrongSource)
			wantNileKeepaliveRejected(t, c, src, []byte{0x23, 0xc0}, p2p.NileSyncWrongSource)
			t.Logf("%s source=%+v reports no PING/PONG work after retirement; local=%s", mode, src, nileViewSummary(x.current.local))
		})
	}
}

func TestNileHeadMatchKeepaliveDeadlineAndRevision(t *testing.T) {
	for _, mode := range []string{"at_deadline", "deadline_during_check", "stale_before", "stale_during_check", "revision_read_failed"} {
		t.Run(mode, func(t *testing.T) {
			x, a, match := newNileHeadMatchKeepaliveFixture(t)
			c, f := x.coord, x.f
			f.now = match.Deadline.Add(-time.Nanosecond)
			wantNileKeepalivePong(t, c, a)
			switch mode {
			case "at_deadline":
				f.now = match.Deadline
			case "deadline_during_check":
				x.current.beforeCheck = func() { f.now = match.Deadline }
			case "stale_before":
				x.current.current++
			case "stale_during_check":
				x.current.beforeCheck = func() { x.current.current++ }
			case "revision_read_failed":
				x.current.revisionErr = errors.New("fixture local revision unavailable")
			}

			wantRejection := func(err error) {
				t.Helper()
				switch mode {
				case "stale_before", "stale_during_check":
					wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
				case "revision_read_failed":
					wantNileViewError(t, err, p2p.NileLocalReadFailed, p2p.NileInspectLocalView)
				default:
					wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileIgnoreSyncMessage)
				}
			}
			for _, typ := range []byte{0x22, 0x23} {
				out, err := c.ReceiveWithKeepalive(a, []byte{typ, 0xc0})
				wantRejection(err) // still eligible for attribution until Poll retires it
				if out != (p2p.NileSessionMessages{}) {
					t.Fatalf("changed view or expired proof replied or started work: %+v", out)
				}
				x.current.beforeCheck = nil
			}
			p := c.Poll()
			if p.Stage != p2p.NileSourcePaused || p.Last.Kind != p2p.NileStopLocal ||
				p.Last.Stage != p2p.NileSourceHeadMatched || p.Last.Source != a ||
				p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) || !p.Until.IsZero() {
				t.Fatalf("Poll no longer makes the original local stop: %+v", p)
			}
			if mode == "at_deadline" || mode == "deadline_during_check" {
				wantNileSyncError(t, p.Last.Err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
			} else {
				wantRejection(p.Last.Err)
			}
			wantNileKeepaliveRejected(t, c, a, []byte{0x22, 0xc0}, p2p.NileSyncWrongSource)
			wantNileSyncError(t, c.StartAnnouncementsFromHeadMatch(*match, time.Minute), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			t.Logf("%s source=%+v old_due=%s observed=%s proof_revision=%d current=%d reply_before=23c0 invalid_replies=0 poll=%s cause=%s requests=0 handoffs=0",
				mode, a, match.Deadline.UTC(), f.now.UTC(), match.Local.Revision, x.current.current, p.Stage, p.Last.Kind)
		})
	}
}

func TestNileHeadMatchKeepaliveChoiceBranches(t *testing.T) {
	for _, mode := range []string{"resume_history", "switch_live", "only_heartbeats_until_timeout"} {
		t.Run(mode, func(t *testing.T) {
			x, a, match := newNileHeadMatchKeepaliveFixture(t)
			c, f := x.coord, x.f
			before := c.Poll()
			ping := []byte{0x22, 0xc0}
			for _, tick := range []time.Time{f.now.Add(x.opts.Sync.Timeout / 4), match.Deadline.Add(-time.Nanosecond)} {
				f.now = tick
				wantNileKeepalivePong(t, c, a)
				wantNilePongIgnored(t, c, a)
				if p := c.Poll(); p != before || p.Progress != (p2p.NileFetchProgress{}) || p.Choice != nil {
					t.Fatalf("heartbeat advanced the choice or extended its deadline: %+v -> %+v", before, p)
				}
			}

			if mode == "switch_live" {
				if err := c.StartAnnouncementsFromHeadMatch(*match, time.Minute); err != nil {
					t.Fatalf("heartbeat consumed the explicit mode choice: %v", err)
				}
				wantNileSyncError(t, c.StartAnnouncementsFromHeadMatch(*match, time.Minute), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
				wantNileKeepaliveRejected(t, c, a, ping, p2p.NileSyncWrongSource)
				got, err := c.AttachAnnouncer(a, localHelloFixtureEndpoint(), localHelloStartMillis)
				wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
				if got != nil {
					t.Fatalf("same-head connection was reused for the live window: %+v", got)
				}

				fresh := p2p.NileSyncSource{Peer: a.Peer, Connection: 37}
				attachNileAnnouncer(t, x, fresh)
				wantNileKeepaliveRejected(t, c, fresh, ping, p2p.NileSyncNoRequest)
				wantNileKeepaliveRejected(t, c, fresh, nileAnnouncementWire(1, f.ids[3][:]), p2p.NileSyncNoRequest)
				admitNileKeepaliveAnnouncer(t, x, fresh)
				wantNileKeepalivePong(t, c, fresh)
				h := handoffNileContinuationBlock(t, x, fresh, 3)
				t.Logf("%s old=%+v due=%s matched_replies=2 matched_requests=0; fresh=%+v revision=%d live_requests=1 handoffs=1 only=3/%x; unchanged %s",
					mode, a, match.Deadline.UTC(), fresh, h.Batch.ViewRevision, h.Batch.Blocks[0].ID, nileViewSummary(x.current.local))
				return
			}

			peer := "fixture-B"
			if mode == "only_heartbeats_until_timeout" {
				f.now = match.Deadline
				wantNileKeepaliveRejected(t, c, a, ping, p2p.NileSyncTimedOut)
				p := c.Poll()
				if p.Stage != p2p.NileSourcePaused || p.Last.Kind != p2p.NileStopLocal || p.Last.Stage != p2p.NileSourceHeadMatched ||
					p.Last.Source != a || p.Choice != nil || !p.Until.IsZero() {
					t.Fatalf("heartbeat-only connection suppressed local timeout recovery: %+v", p)
				}
				wantNileSyncError(t, p.Last.Err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
				peer = a.Peer // local choice expiry does not cool this source down
			}
			c.Resume()
			wantNileKeepaliveRejected(t, c, a, ping, p2p.NileSyncWrongSource)
			wantNileSyncError(t, c.StartAnnouncementsFromHeadMatch(*match, time.Minute), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			b := x.attach(t, x.choose(t, peer), 37).Source
			wantNileKeepaliveRejected(t, c, b, ping, p2p.NileSyncNoRequest)
			req := bufferNileHistoryGuardFixture(t, x, b, 2, 3)
			h := takeNileGuardedHistoryFixture(t, x, b, 3, 3)
			result, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
			if err != nil || result.Status != p2p.NileHistoryNeedsRecheck {
				t.Fatalf("history fallback bypassed independent inclusion evidence: %+v, %v", result, err)
			}
			wantNileGuardPending(t, c, b)
			t.Logf("%s old=%+v due=%s matched_replies=2 matched_requests=0; fresh=%+v revision=%d history_requests=%d handoffs=1 only=3/%x pending=%s unchanged=%s",
				mode, a, match.Deadline.UTC(), b, h.Batch.ViewRevision, req.Requested, h.Batch.Blocks[0].ID, result.Status, nileViewSummary(x.current.local))
		})
	}
}
