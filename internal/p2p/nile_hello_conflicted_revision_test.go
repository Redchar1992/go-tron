package p2p_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type nileTailRevisionFixture struct {
	*sourceFixture
	head, next     p2p.NileChainPoint
	inventory, raw []byte
}

func newNileTailRevisionFixture(t *testing.T) *nileTailRevisionFixture {
	t.Helper()
	x := &nileTailRevisionFixture{sourceFixture: newNileTailInventoryFixture(t, true, 5)}
	_, x.head = nileConsumerNextBlock(t, x.f.ids)
	block := &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
		Number: 5, ParentHash: x.head.ID[:], TxTrieRoot: make([]byte, 32),
	}}}
	x.next = p2p.NileChainPoint{Number: 5, ID: nileFetchComputedID(t, block)}
	x.raw = nileFetchWireBlock(t, block)
	x.inventory = nileInventoryBytes([]nileWirePoint{{4, x.head.ID[:]}, {5, x.next.ID[:]}}, 0)
	x.current = x.viewAt(41)
	return x
}

func (x *nileTailRevisionFixture) viewAt(revision uint64) *localHelloViewFixture {
	v := freshNileHistoryGuardView(x.sourceFixture, revision, 0, 1, 3)
	v.local.Head, v.history[4], v.bodies[4] = x.head, x.head.ID, true
	return v
}

func (x *nileTailRevisionFixture) peerHello(t *testing.T, claimXOR byte) *core.HelloMessage {
	t.Helper()
	peer := nileTailInventoryPeer(t, x.sourceFixture, 3, x.next)
	peer.SolidBlockId.Hash[31] ^= claimXOR
	return peer
}

func (x *nileTailRevisionFixture) begin(t *testing.T, source p2p.NileSyncSource, claimXOR byte, transition bool) {
	t.Helper()
	want := []p2p.NileChainPoint{x.current.local.Solid, {Number: 3, ID: x.f.ids[3]}, x.head}
	beginNileTailInventory(t, x.sourceFixture, source, x.peerHello(t, claimXOR), transition, want)
}

func (x *nileTailRevisionFixture) discredit(t *testing.T, source p2p.NileSyncSource) {
	t.Helper()
	v := x.current
	id := v.history[3]
	later := id
	later[31] ^= 1
	v.history[3] = later // synthetic: the revision token and the snapshot have not changed
	assertNileTransitionViewUnchanged(t, v)
	offset := len(v.reads)
	out, err := x.coord.ReceiveWithKeepalive(source, x.inventory)
	wantNileViewError(t, err, p2p.NileInvalidLocalView, p2p.NileInspectLocalView)
	reads := v.reads[offset:]
	wantNileTailInventoryReads(t, reads, 3, v.local.Revision, true)
	if out != (p2p.NileSessionMessages{}) || x.coord.Poll().Last.Source != source {
		t.Fatalf("P33 conflict did not stop the bound exchange: %+v, %v", out, err)
	}
	wantNileHelloContinuityPause(t, x.coord, err)
	t.Logf("P33 source=%+v revision=%d height=3 summary=%x reread=%x reads=%v fetches=0",
		source, v.local.Revision, id, later, reads)
}

func wantNileDiscreditedHelloPause(t *testing.T, x *nileTailRevisionFixture, err error, detail string) {
	t.Helper()
	wantNileViewError(t, err, p2p.NileInvalidLocalView, p2p.NileInspectLocalView)
	for _, part := range []string{"local HELLO blocked", "height 3", detail} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("missing prior evidence %q: %v", part, err)
		}
	}
	acquired, reads := x.acquired, len(x.current.reads)
	wantNileHelloContinuityPause(t, x.coord, err) // includes three polls without a selection or progress
	if _, handoff := x.coord.GuardedHistoryStatus(); handoff || !x.coord.Poll().Until.IsZero() ||
		x.acquired != acquired || len(x.current.reads) != reads {
		t.Fatalf("repeated Poll after refusing the HELLO started work: %+v", x.coord.Poll())
	}
}

func (x *nileTailRevisionFixture) rejectHistory(t *testing.T, connection uint64, detail string) {
	t.Helper()
	c := x.coord
	c.Resume()
	choice := x.choose(t, "fixture-A")
	source := p2p.NileSyncSource{Peer: choice.Peer, Connection: connection}
	hello, err := c.Attach(choice, source, localHelloFixtureEndpoint(), localHelloStartMillis)
	if hello != nil {
		t.Fatalf("history Attach handed out rejected view: %+v", hello)
	}
	wantNileDiscreditedHelloPause(t, x, err, detail)
	wantNileKeepaliveRejected(t, c, source, helloBytes(t, x.peerHello(t, 0)), p2p.NileSyncWrongSource)
	t.Logf("history connection=%d snapshot=%d hello=0 choices_after_pause=0 err=%v", connection, x.current.local.Revision, err)
}

func TestNileHelloContinuityRetainsDiscreditedRevisionAcrossModes(t *testing.T) {
	x := newNileTailRevisionFixture(t)
	c := x.coord
	a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
	x.begin(t, a, 1, true) // leading HELLO through the P21 entry point
	x.discredit(t, a)
	x.rejectHistory(t, 19, "revision 41") // still returns the later read

	// A new view object reproduces the original bytes, but names the same revision.
	x.current = x.viewAt(41)
	assertNileTransitionViewUnchanged(t, x.current)
	for _, start := range []func() error{c.StartAnnouncements, func() error { return c.StartAnnouncementsWithIdleRecheck(3 * time.Second) }} {
		wantNileDiscreditedHelloPause(t, x, start(), "revision 41")
		hello, err := c.AttachAnnouncer(p2p.NileSyncSource{Peer: a.Peer, Connection: 29}, localHelloFixtureEndpoint(), localHelloStartMillis)
		wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
		if hello != nil {
			t.Fatal("failed window start leaked an announcement HELLO")
		}
	}
	x.rejectHistory(t, 30, "revision 41")

	// A different revision identity need not be numerically larger.
	x.current = x.viewAt(7)
	assertNileTransitionViewUnchanged(t, x.current)
	if err := c.StartAnnouncementsWithIdleRecheck(3 * time.Second); err != nil {
		t.Fatal(err)
	}
	b := p2p.NileSyncSource{Peer: a.Peer, Connection: 37}
	live, err := c.AttachAnnouncer(b, localHelloFixtureEndpoint(), localHelloStartMillis)
	if err != nil || live == nil || live.Source != b || live.ViewRevision != 7 {
		t.Fatalf("independent lower-numbered revision was not allowed: %+v, %v", live, err)
	}
	c.StopAnnouncements()
	t.Log("fresh announcement rev=7 produced one HELLO; stopping it must not forget rev=41")

	x.current = x.viewAt(41)
	assertNileTransitionViewUnchanged(t, x.current)
	wantNileDiscreditedHelloPause(t, x, c.StartAnnouncements(), "revision 41")
	x.rejectHistory(t, 39, "revision 41")
	wantNileKeepaliveRejected(t, c, a, x.inventory, p2p.NileSyncWrongSource)

	// A new identity does not waive the existing last-advertised solid check.
	x.current = x.viewAt(42)
	otherSolid := x.current.local.Solid.ID
	otherSolid[31] ^= 1
	x.current.local.Solid.ID, x.current.history[1] = otherSolid, otherSolid
	assertNileTransitionViewUnchanged(t, x.current)
	wantNileViewError(t, c.StartAnnouncements(), p2p.NileSolidConflict, p2p.NileInspectLocalView)

	x.current = x.viewAt(43)
	assertNileTransitionViewUnchanged(t, x.current)
	c.Resume()
	fresh := x.attach(t, x.choose(t, "fixture-A"), 47).Source
	x.begin(t, fresh, 0, false) // independently decode the fresh [#1, #3, #4] summary
	for _, old := range []p2p.NileSyncSource{a, b, {Peer: a.Peer, Connection: 39}} {
		wantNileKeepaliveRejected(t, c, old, x.inventory, p2p.NileSyncWrongSource)
		wantNileKeepaliveRejected(t, c, old, x.raw, p2p.NileSyncWrongSource)
	}
	fetch := requireSourceFetch(t, c, fresh, x.inventory, [][32]byte{x.next.ID})
	if fetch.Requested != 1 || fetch.ViewRevision != 43 {
		t.Fatalf("unexpected fetch after independent recovery: %+v", fetch)
	}
	wantNileKeepaliveRejected(t, c, fresh, x.inventory, p2p.NileSyncNoRequest)
	takeNileTailInventoryCandidate(t, x.sourceFixture, fresh, x.raw, x.next)
	t.Logf("explicit history recovery source=%+v same_peer_no_cooldown=true revision=%d fetches=1 handoffs=1",
		fresh, fetch.ViewRevision)
}

func TestNileHelloContinuityChecksDiscreditedRevisionAtAnnouncementAttach(t *testing.T) {
	x := newNileTailRevisionFixture(t)
	c := x.coord
	a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
	x.begin(t, a, 0, false)
	x.discredit(t, a)

	x.current = x.viewAt(42)
	if err := c.StartAnnouncementsWithIdleRecheck(3 * time.Second); err != nil {
		t.Fatal(err)
	}
	// Simulate a provider reusing the discredited identity between opening a
	// window and handing out its first local HELLO.
	x.current.current, x.current.local.Revision = 41, 41
	assertNileTransitionViewUnchanged(t, x.current)
	b := p2p.NileSyncSource{Peer: "fixture-A", Connection: 31}
	hello, err := c.AttachAnnouncer(b, localHelloFixtureEndpoint(), localHelloStartMillis)
	if hello != nil {
		t.Fatalf("window handed out HELLO after view change: %+v", hello)
	}
	wantNileDiscreditedHelloPause(t, x, err, "revision 41")
	wantNileKeepaliveRejected(t, c, b, helloBytes(t, x.peerHello(t, 0)), p2p.NileSyncWrongSource)
}

func TestNileHelloContinuityDoesNotRememberUnconfirmedLocalTailFaults(t *testing.T) {
	for _, mode := range []string{"read_failed", "invalid_row", "stale_during_conflict", "stable_source_mismatch"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileTailRevisionFixture(t)
			c, v := x.coord, x.current
			a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
			mismatch := mode == "stable_source_mismatch"
			var claimXOR byte
			if mismatch {
				claimXOR = 1
			}
			x.begin(t, a, claimXOR, false)
			reason, action := p2p.NileInvalidLocalView, p2p.NileInspectLocalView
			switch mode {
			case "read_failed":
				v.lookupErr = errors.New("fixture tail reader interrupted")
				reason = p2p.NileLocalReadFailed
			case "invalid_row":
				v.history[3] = x.f.ids[2] // wrong height, no two valid IDs
			case "stale_during_conflict":
				id := v.history[3]
				id[31] ^= 1
				v.history[3], v.bumpOnRead = id, true
				reason, action = p2p.NileStaleLocalView, p2p.NileRefreshLocalView
			}
			assertNileTransitionViewUnchanged(t, v)
			out, err := c.ReceiveWithKeepalive(a, x.inventory)
			x.current = x.viewAt(41)
			assertNileTransitionViewUnchanged(t, x.current)
			var choice p2p.NileSourceChoice
			if mismatch {
				wantNileSyncError(t, err, p2p.NileSyncGuardedTailMismatch, p2p.NileSelectAnotherPeer)
				p := c.Poll()
				if p.Last.Kind != p2p.NileStopSourceUnsuitable || p.Choice == nil || p.Choice.Peer != "fixture-B" {
					t.Fatalf("true source mismatch lost the P32 path: %+v", p)
				}
				choice = *p.Choice
			} else {
				wantNileViewError(t, err, reason, action)
				wantNileHelloContinuityPause(t, c, err)
				c.Resume()
				choice = x.choose(t, a.Peer)
			}
			if out != (p2p.NileSessionMessages{}) {
				t.Fatalf("first failed inventory returned work: %+v", out)
			}
			fresh := x.attach(t, choice, 31).Source
			x.begin(t, fresh, 0, false)
			wantNileKeepaliveRejected(t, c, a, x.inventory, p2p.NileSyncWrongSource)
			req := requireSourceFetch(t, c, fresh, x.inventory, [][32]byte{x.next.ID})
			t.Logf("first=%s fresh=%+v revision=%d requested=%d no prior confirmed local conflict", mode, fresh, req.ViewRevision, req.Requested)
		})
	}
}

func TestNileHelloContinuityDiscreditedRevisionCapacityFailsClosed(t *testing.T) {
	x := newNileTailRevisionFixture(t)
	c := x.coord
	const limit = 16 // bounded confirmed-revision policy, independent of revision ordering
	for i := 0; i <= limit; i++ {
		x.current = x.viewAt(100 - uint64(i))
		c.Resume()
		source := x.attach(t, x.choose(t, "fixture-A"), uint64(i+1)).Source
		x.begin(t, source, 0, false)
		x.discredit(t, source)
	}
	x.current = x.viewAt(100)
	assertNileTransitionViewUnchanged(t, x.current)
	x.rejectHistory(t, 19, "revision 100") // the oldest recorded conflict was not evicted
	x.current = x.viewAt(83)
	assertNileTransitionViewUnchanged(t, x.current)
	err := c.StartAnnouncementsWithIdleRecheck(time.Second)
	wantNileDiscreditedHelloPause(t, x, err, "revision limit 16 reached")
	if !strings.Contains(err.Error(), "revision 84") {
		t.Fatalf("missing first overflow evidence: %v", err)
	}
	x.rejectHistory(t, 20, "revision limit 16 reached")
	t.Log("16 remembered conflicts plus one overflow witness: old and unknown identities remain blocked without peer cooldown")
}
