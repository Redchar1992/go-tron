package p2p_test

import (
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestNileAnnouncementsRequiresMatchingHeadAndCompatibleSolid(t *testing.T) {
	for _, name := range []string{"ahead", "same_height_other_id", "other_solid_id", "matching_higher_solid"} {
		t.Run(name, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c, f := x.coord, x.f
			beginNileAnnouncements(t, x)
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
			attachNileAnnouncer(t, x, a)
			var h core.HelloMessage
			if err := proto.Unmarshal(nileAnnouncerHello(t, 2)[1:], &h); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "ahead":
				h.HeadBlockId = &core.HelloMessage_BlockId{Number: 3, Hash: f.ids[3][:]}
			case "same_height_other_id":
				h.HeadBlockId.Hash[31] ^= 1
			case "other_solid_id":
				h.SolidBlockId.Hash[31] ^= 1
			case "matching_higher_solid":
				h.SolidBlockId = &core.HelloMessage_BlockId{Number: 2, Hash: f.ids[2][:]}
			}
			out, err := c.Receive(a, helloBytes(t, &h))
			if out != (p2p.NileSourceMessages{}) {
				t.Fatalf("live HELLO emitted network work: %+v", out)
			}
			msg := nileAnnouncementWire(1, f.ids[3][:])
			switch name {
			case "other_solid_id":
				wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileSelectAnotherPeer)
			case "matching_higher_solid":
				if err != nil {
					t.Fatal(err)
				}
				fetchNileAnnouncement(t, x, a, msg, f.ids[3])
				if x.current.local.Solid.Number != 1 || x.current.local.Solid.ID != f.ids[1] {
					t.Fatal("accepted solid claim promoted the local solid")
				}
				return
			default:
				wantNileSyncError(t, err, p2p.NileAnnouncementUnaligned, p2p.NileVerifyAncestor)
			}
			repeat, err := c.Receive(a, msg)
			wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if repeat != (p2p.NileSourceMessages{}) || c.Poll().Progress != (p2p.NileFetchProgress{}) {
				t.Fatal("failed live admission could still request a block")
			}
		})
	}
}

func TestNileAnnouncementsStaleViewDropsWork(t *testing.T) {
	t.Run("before_request", func(t *testing.T) {
		x := newSourceFixture(t, 2)
		c, f := x.coord, x.f
		beginNileAnnouncements(t, x)
		a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
		attachNileAnnouncer(t, x, a)
		admitNileAnnouncer(t, x, a)
		checks := 0
		x.current.beforeCheck = func() {
			checks++
			if checks == 2 {
				x.current.current++
			}
		}
		result, err := c.Receive(a, nileAnnouncementWire(1, f.ids[3][:]))
		wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
		if r := c.Poll(); result != (p2p.NileSourceMessages{}) || r.Stage != p2p.NileSourcePaused || r.Last.Kind != p2p.NileStopLocal {
			t.Fatalf("published work from an expired revision: %+v, %+v", result, r)
		}
		t.Log("stale during announcement decision: requests=0 handoffs=0")
	})
	t.Run("before_handoff", func(t *testing.T) {
		x := newSourceFixture(t, 2)
		c, f := x.coord, x.f
		beginNileAnnouncements(t, x)
		a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
		attachNileAnnouncer(t, x, a)
		admitNileAnnouncer(t, x, a)
		msg := nileAnnouncementWire(1, f.ids[3][:])
		fetchNileAnnouncement(t, x, a, msg, f.ids[3])
		raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
		if _, err := c.Receive(a, raw); err != nil {
			t.Fatal(err)
		}
		ready := c.Poll()
		x.current.current++
		batch, err := c.TakeBatch(a)
		wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
		r := c.Poll()
		if batch != nil || ready.Progress.BufferedBytes != len(raw) || r.Stage != p2p.NileSourcePaused ||
			r.Last.Kind != p2p.NileStopLocal || r.Choice != nil || r.Progress != (p2p.NileFetchProgress{}) {
			t.Fatalf("stale view held a body or delivered a candidate: before=%+v after=%+v", ready, r)
		}
		x.current.local.Revision = x.current.current
		beginNileAnnouncements(t, x)
		_, err = c.AttachAnnouncer(a, localHelloFixtureEndpoint(), localHelloStartMillis)
		wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
		fresh := p2p.NileSyncSource{Peer: a.Peer, Connection: a.Connection + 1}
		attachNileAnnouncer(t, x, fresh)
		admitNileAnnouncer(t, x, fresh)
		out, err := c.Receive(a, msg)
		wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
		if out != (p2p.NileSourceMessages{}) {
			t.Fatal("prior-view connection advertised after reopening")
		}
		fetchNileAnnouncement(t, x, fresh, msg, f.ids[3])
		t.Logf("stale before handoff: old requests=1 handoffs=0 bytes=%d→0; fresh requests=1 handoffs=0", len(raw))
	})
}

func TestNileAnnouncementsExpiresWithoutNewPackets(t *testing.T) {
	for _, name := range []string{"silent_peer", "waiting_for_consumer"} {
		t.Run(name, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c, f := x.coord, x.f
			beginNileAnnouncements(t, x)
			a, b := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}, p2p.NileSyncSource{Peer: "fixture-B", Connection: 29}
			for _, src := range []p2p.NileSyncSource{a, b} {
				attachNileAnnouncer(t, x, src)
				admitNileAnnouncer(t, x, src)
			}
			msg := nileAnnouncementWire(1, f.ids[3][:])
			req := fetchNileAnnouncement(t, x, a, msg, f.ids[3])
			raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
			want := p2p.NileStopSourceTimeout
			if name == "waiting_for_consumer" {
				if _, err := c.Receive(a, raw); err != nil {
					t.Fatal(err)
				}
				want = p2p.NileStopConsumer
			}
			f.now = req.Deadline.Add(-time.Nanosecond)
			if r := c.Poll(); r.Source != a || r.Progress.Requested != 1 || !r.Until.Equal(req.Deadline) {
				t.Fatalf("live request expired early: %+v", r)
			}
			f.now = req.Deadline
			if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncements || r.Last.Kind != want || r.Last.Source != a ||
				r.Progress != (p2p.NileFetchProgress{}) || r.Choice != nil {
				t.Fatalf("expired live work did not retire cleanly: %+v", r)
			}
			fetchNileAnnouncement(t, x, b, msg, f.ids[3])
			_, err := c.Receive(a, raw)
			wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if c.Poll().Progress.BufferedBytes != 0 {
				t.Fatal("late A block populated B's slot")
			}
			t.Logf("%s: A requests=1 handoffs=0 expired (%s), B requests=1 handoffs=0; pending<=1",
				name, want)
		})
	}
}
