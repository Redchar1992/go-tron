package p2p_test

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

type nileAnnouncementRetryFixture struct {
	*sourceFixture
	a, b   p2p.NileSyncSource
	packet []byte
	first  *p2p.NileFetchRequest
}

func newNileAnnouncementRetryFixture(t *testing.T) *nileAnnouncementRetryFixture {
	t.Helper()
	x := newSourceFixture(t, 2)
	a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 19}
	b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 25}
	beginNileAnnouncements(t, x)
	for _, src := range []p2p.NileSyncSource{a, b} {
		attachNileAnnouncer(t, x, src)
		admitNileAnnouncer(t, x, src)
	}
	packet := nileAnnouncementWire(1, x.f.ids[3][:])
	return &nileAnnouncementRetryFixture{x, a, b, packet, fetchNileAnnouncement(t, x, a, packet, x.f.ids[3])}
}

func (x *nileAnnouncementRetryFixture) announceBackup(t *testing.T) {
	t.Helper()
	if out, err := x.coord.Receive(x.b, x.packet); err != nil || out != (p2p.NileSourceMessages{}) {
		t.Fatalf("the backup announcement was not a pure observation: %+v, %v", out, err)
	}
}

func (x *nileAnnouncementRetryFixture) claimB(t *testing.T, deadline time.Time) *p2p.NileFetchRequest {
	t.Helper()
	req, err := x.coord.TakeAnnouncementRetry()
	if err != nil || req == nil || req.Source != x.b || req.ViewRevision != x.current.local.Revision ||
		req.Requested != 1 || req.DeferredIDs != 0 || req.InventoryRemaining != 0 ||
		!req.Deadline.Equal(deadline) ||
		!slices.Equal(decodeNileFetchRequest(t, req.Message), [][32]byte{x.f.ids[3]}) {
		t.Fatalf("retry did not bind B, the view, deadline and exact ID: %+v, %v", req, err)
	}
	return req
}

func wantNileAnnouncementNoRetry(t *testing.T, c *p2p.NileSourceCoordinator, reason p2p.NileSyncReason,
	next p2p.NileAdmissionAction) {
	t.Helper()
	req, err := c.TakeAnnouncementRetry()
	wantNileSyncError(t, err, reason, next)
	if req != nil {
		t.Fatalf("unexpected retry on %s: %+v", reason, req)
	}
}

func TestNileAnnouncementRetryFromStoredEvidence(t *testing.T) {
	for _, mode := range []string{"timeout", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileAnnouncementRetryFixture(t)
			c, f := x.coord, x.f
			view, index, bodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
			x.announceBackup(t) // B's only advertisement in the entire test
			f.now = x.first.Deadline.Add(-time.Nanosecond)
			wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			if r := c.Poll(); r.Source != x.a || r.Progress.Requested != 1 || !r.Until.Equal(x.first.Deadline) {
				t.Fatalf("A lost or extended its original request: %+v", r)
			}
			cause := p2p.NileStopSourceDisconnected
			if mode == "timeout" {
				f.now = x.first.Deadline
				cause = p2p.NileStopSourceTimeout
			} else if err := c.Disconnect(x.a); err != nil {
				t.Fatal(err)
			}
			cutoff := x.first.Deadline.Add(x.opts.Sync.Timeout)
			// No incoming packet, including no second announcement from B.
			for i := 0; i < 3; i++ {
				r := c.Poll()
				t.Logf("%s poll=%d pending=%d source=%s untilZero=%t choice=%t last=%s",
					mode, i, r.Progress.Requested, r.Source.Peer, r.Until.IsZero(), r.Choice != nil, r.Last.Kind)
				if r.Stage != p2p.NileSourceAnnouncementRetry || r.Source != x.b || !r.Until.Equal(cutoff) ||
					r.Progress != (p2p.NileFetchProgress{}) || r.Choice != nil || r.Last.Source != x.a || r.Last.Kind != cause {
					t.Fatalf("stored evidence should make B available without an inbound packet: %+v", r)
				}
			}
			req := x.claimB(t, f.now.Add(x.opts.Sync.Timeout))
			raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
			wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			late, err := c.Receive(x.a, raw)
			wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if r := c.Poll(); late != (p2p.NileSourceMessages{}) || r.Stage != p2p.NileSourceBlocks ||
				r.Source != x.b || !r.Until.Equal(req.Deadline) || r.Progress != (p2p.NileFetchProgress{Requested: 1}) {
				t.Fatalf("retired A filled the retry slot: %+v, %+v", late, r)
			}
			if out, err := c.Receive(x.b, raw); err != nil || out != (p2p.NileSourceMessages{}) {
				t.Fatalf("B's block did not complete its request: %+v, %v", out, err)
			}
			if r := c.Poll(); r.Progress != (p2p.NileFetchProgress{Requested: 1, Received: 1, BufferedBytes: len(raw)}) {
				t.Fatalf("wrong peak occupancy: %+v", r)
			}
			batch := requireAnnouncedHandoff(t, x.sourceFixture, x.b, raw)
			wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			if r := c.Poll(); r.Progress != (p2p.NileFetchProgress{AwaitingConsumer: true}) || x.acquired != 1 ||
				x.current.local != view || !maps.Equal(x.current.history, index) || !maps.Equal(x.current.bodies, bodies) {
				t.Fatalf("retry changed canonical state or retained a body: %+v, views=%d", r, x.acquired)
			}
			t.Logf("%s: B announcements=1 A_requests=1 B_requests=1 handoffs=1 history=0 peak=1/%dB→0B "+
				"A_deadline=%s B_deadline=%s B_fetch=%x exact_candidate=%x; unchanged %s",
				mode, len(raw), x.first.Deadline.UTC(), req.Deadline.UTC(), req.Message, batch.Blocks[0].ID, nileViewSummary(view))
		})
	}
}

func TestNileAnnouncementRetryRequiresCurrentExactEvidence(t *testing.T) {
	for _, mode := range []string{"known_height_only", "duplicate_within_packet", "backup_disconnected", "backup_replaced"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileAnnouncementRetryFixture(t)
			c := x.coord
			replacement := p2p.NileSyncSource{Peer: x.b.Peer, Connection: 33}
			switch mode {
			case "known_height_only":
				if out, err := c.Receive(x.b, nileAnnouncementWire(1, x.f.ids[2][:])); err != nil || out != (p2p.NileSourceMessages{}) {
					t.Fatalf("canonical ID should not become backup evidence: %+v, %v", out, err)
				}
			case "duplicate_within_packet":
				out, err := c.Receive(x.b, nileAnnouncementWire(1, x.f.ids[3][:], x.f.ids[3][:]))
				wantNileSyncError(t, err, p2p.NileAnnouncementPacketDup, p2p.NileIgnoreSyncMessage)
				if out != (p2p.NileSourceMessages{}) {
					t.Fatalf("bad packet posted a request: %+v", out)
				}
			default:
				x.announceBackup(t)
				if err := c.Disconnect(x.b); err != nil {
					t.Fatal(err)
				}
				if mode == "backup_replaced" {
					attachNileAnnouncer(t, x.sourceFixture, replacement)
					admitNileAnnouncer(t, x.sourceFixture, replacement)
				}
			}
			x.f.now = x.first.Deadline
			for i := 0; i < 2; i++ {
				if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncements || r.Source.Connection != 0 ||
					r.Progress != (p2p.NileFetchProgress{}) || !r.Until.IsZero() || r.Choice != nil {
					t.Fatalf("automatically fetched without current evidence: %+v", r)
				}
				wantNileAnnouncementNoRetry(t, c, p2p.NileAnnouncementRetryNoEvidence, p2p.NileWaitForFreshAnnouncement)
			}
			fresh := 0
			if mode == "backup_replaced" {
				out, err := c.Receive(x.b, x.packet)
				wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
				if out != (p2p.NileSourceMessages{}) {
					t.Fatal("old generation refreshed its evidence")
				}
				fetchNileAnnouncement(t, x.sourceFixture, replacement, x.packet, x.f.ids[3])
				fresh = 1
			}
			t.Logf("%s: A_requests=1 saved_retries=0 fresh_requests=%d handoffs=0 peak=1/0B", mode, fresh)
		})
	}
}

func TestNileAnnouncementRetryCutoffAndExhaustion(t *testing.T) {
	t.Run("direct_claim_deadline_capped", func(t *testing.T) {
		x := newNileAnnouncementRetryFixture(t)
		x.announceBackup(t)
		cutoff := x.first.Deadline.Add(x.opts.Sync.Timeout)
		x.f.now = x.first.Deadline.Add(x.opts.Sync.Timeout / 2)
		// No intervening Poll, disconnect or packet drives the timer.
		second := x.claimB(t, cutoff)
		x.f.now = cutoff
		wantNileAnnouncementNoRetry(t, x.coord, p2p.NileAnnouncementRetryExpired, p2p.NileVerifyAncestor)
		if r := x.coord.Poll(); r.Stage != p2p.NileSourceAnnouncements || r.Progress.Requested != 0 ||
			r.Last.Source != x.b || r.Last.Kind != p2p.NileStopSourceTimeout {
			t.Fatalf("round deadline did not clear B: %+v", r)
		}
		t.Logf("direct claim: A_requests=1 B_requests=1 handoffs=0 B_deadline=%s fixed_cutoff=%s",
			second.Deadline.UTC(), cutoff.UTC())
	})
	t.Run("unclaimed_offer_expires_at_cutoff", func(t *testing.T) {
		x := newNileAnnouncementRetryFixture(t)
		c := x.coord
		x.announceBackup(t)
		cutoff := x.first.Deadline.Add(x.opts.Sync.Timeout)
		x.f.now = cutoff.Add(-time.Nanosecond)
		if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncementRetry || r.Source != x.b || !r.Until.Equal(cutoff) {
			t.Fatalf("saved evidence expired prematurely: %+v", r)
		}
		x.announceBackup(t) // a duplicate cannot claim or refresh the ready retry
		block := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
		out, err := c.Receive(x.b, block)
		wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
		if r := c.Poll(); out != (p2p.NileSourceMessages{}) || r.Progress.Requested != 0 || !r.Until.Equal(cutoff) {
			t.Fatalf("unclaimed retry extended its cutoff or accepted a block: %+v, %+v", out, r)
		}
		x.f.now = cutoff
		for i := 0; i < 2; i++ {
			wantNileAnnouncementNoRetry(t, c, p2p.NileAnnouncementRetryExpired, p2p.NileVerifyAncestor)
			if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncements || r.Choice != nil || r.Source.Connection != 0 {
				t.Fatalf("expired evidence was still published: %+v", r)
			}
		}
		// A new valid message can start a new round; the saved one could not.
		fresh := fetchNileAnnouncement(t, x.sourceFixture, x.b, x.packet, x.f.ids[3])
		if !fresh.Deadline.Equal(cutoff.Add(x.opts.Sync.Timeout)) {
			t.Fatalf("fresh announcement reused the expired round: %+v", fresh)
		}
		t.Log("unclaimed cutoff: A_requests=1 saved_retries=0; checked fresh B packet then requests=1 handoffs=0")
	})
	t.Run("source_label_not_retried_in_same_round", func(t *testing.T) {
		x := newNileAnnouncementRetryFixture(t)
		c := x.coord
		x.announceBackup(t)
		x.f.now = x.first.Deadline.Add(-x.opts.Sync.Timeout / 2)
		if err := c.Disconnect(x.a); err != nil {
			t.Fatal(err)
		}
		x.claimB(t, x.f.now.Add(x.opts.Sync.Timeout))
		newA := p2p.NileSyncSource{Peer: x.a.Peer, Connection: 37}
		attachNileAnnouncer(t, x.sourceFixture, newA)
		admitNileAnnouncer(t, x.sourceFixture, newA)
		if out, err := c.Receive(newA, x.packet); err != nil || out != (p2p.NileSourceMessages{}) {
			t.Fatalf("used peer competed for B's active request: %+v, %v", out, err)
		}
		if err := c.Disconnect(x.b); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 3; i++ {
			wantNileAnnouncementNoRetry(t, c, p2p.NileAnnouncementRetryExhausted, p2p.NileVerifyAncestor)
			if out, err := c.Receive(newA, x.packet); err != nil || out != (p2p.NileSourceMessages{}) {
				t.Fatalf("reconnected used peer reopened the same round: %+v, %v", out, err)
			}
			if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncements || r.Progress.Requested != 0 || r.Choice != nil {
				t.Fatalf("spent round produced a third request: %+v", r)
			}
		}
		t.Log("sources exhausted before cutoff: A_requests=1 B_requests=1 A_new_generation_requests=0 handoffs=0")
	})
}

func TestNileAnnouncementRetryDoesNotTreatLocalStopAsSourceFailure(t *testing.T) {
	for _, mode := range []string{"success", "consumer_timeout", "consumer_disconnect", "cancel", "explicit_stop"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileAnnouncementRetryFixture(t)
			c := x.coord
			x.announceBackup(t)
			handoffs := 0
			var want p2p.NileSourceStop
			switch mode {
			case "cancel":
				if err := c.Cancel(x.a); err != nil {
					t.Fatal(err)
				}
				want = p2p.NileStopCancelled
			case "explicit_stop":
				if err := c.Disconnect(x.a); err != nil {
					t.Fatal(err)
				}
				if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncementRetry {
					t.Fatalf("expected an eligible action before manual stop: %+v", r)
				}
				c.StopAnnouncements()
				want = p2p.NileStopCancelled
			default:
				raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
				if _, err := c.Receive(x.a, raw); err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "success":
					requireAnnouncedHandoff(t, x.sourceFixture, x.a, raw)
					handoffs++
				case "consumer_timeout":
					x.f.now = x.first.Deadline
					want = p2p.NileStopConsumer
				case "consumer_disconnect":
					if err := c.Disconnect(x.a); err != nil {
						t.Fatal(err)
					}
					want = p2p.NileStopConsumer
				}
			}
			for i := 0; i < 2; i++ {
				wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
				if r := c.Poll(); r.Stage == p2p.NileSourceAnnouncementRetry || r.Progress.Requested != 0 ||
					r.Progress.BufferedBytes != 0 || r.Last.Kind != want {
					t.Fatalf("local stop or completed fetch triggered an unwanted retry: %+v", r)
				}
			}
			t.Logf("%s: A_requests=1 B_requests=0 handoffs=%d stop=%s", mode, handoffs, want)
		})
	}
}

func TestNileAnnouncementRetryRevokedByViewOrHistory(t *testing.T) {
	t.Run("stale_before_claim", func(t *testing.T) {
		x := newNileAnnouncementRetryFixture(t)
		c := x.coord
		x.announceBackup(t)
		if err := c.Disconnect(x.a); err != nil {
			t.Fatal(err)
		}
		if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncementRetry || r.Source != x.b {
			t.Fatalf("missing saved offer before the view changes: %+v", r)
		}
		x.current.current++
		retry, err := c.TakeAnnouncementRetry()
		wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
		if r := c.Poll(); retry != nil || r.Stage != p2p.NileSourcePaused || r.Last.Kind != p2p.NileStopLocal ||
			r.Progress != (p2p.NileFetchProgress{}) {
			t.Fatalf("retry escaped an expired view: %+v, %+v", retry, r)
		}
		wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
		t.Log("stale before claim: A_requests=1 B_requests=0 handoffs=0")
	})
	t.Run("competing_id_retires_saved_retry", func(t *testing.T) {
		x := newNileAnnouncementRetryFixture(t)
		c := x.coord
		x.announceBackup(t)
		if err := c.Disconnect(x.a); err != nil {
			t.Fatal(err)
		}
		other := x.f.ids[3]
		other[31] ^= 1
		out, err := c.Receive(x.b, nileAnnouncementWire(1, other[:]))
		wantNileAnnouncementHistory(t, x.sourceFixture, out, err, x.b,
			p2p.NileChainPoint{Number: 3, ID: other}, p2p.NileAnnouncementConflict)
		wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)

		c.Resume()
		newB := x.attach(t, x.choose(t, x.b.Peer), 44).Source
		summary, err := c.Receive(newB, sourcePeerHello(t).Message)
		if err != nil || summary.Summary == nil || summary.Fetch != nil || summary.History != nil ||
			!slices.Equal(decodeNileSummary(t, summary.Summary.Message),
				[]p2p.NileChainPoint{x.current.local.Solid, x.current.local.Head}) {
			t.Fatalf("history failed to reopen from the trusted view: %+v, %v", summary, err)
		}
		wait := c.Poll()
		wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
		if r := c.Poll(); wait.Stage != p2p.NileSourceInventory || r != wait {
			t.Fatalf("announcement retry disturbed history: %+v -> %+v", wait, r)
		}
		t.Log("same-height fork: A_requests=1 B_requests=0 handoffs=0 history_transition=1 summary=1")
	})
}
