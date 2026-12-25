package p2p_test

import (
	"bytes"
	"encoding/binary"
	"maps"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

// Independent wire fixture from the cached MessageTypes and Tron.proto, not
// the Go announcement decoder or a historical ChainInventory.
func nileAnnouncementWire(typ uint64, ids ...[]byte) []byte {
	msg := []byte{0x06}
	if typ != 0 {
		msg = protowire.AppendVarint(protowire.AppendTag(msg, 1, protowire.VarintType), typ)
	}
	for _, id := range ids {
		msg = protowire.AppendBytes(protowire.AppendTag(msg, 2, protowire.BytesType), id)
	}
	return msg
}

func nileAnnouncerHello(t *testing.T, head int64) []byte {
	t.Helper()
	f := newNileInitialFixture(t)
	peer := newLocalHelloView(f.ids, 0, 1, head)
	end := p2p.NileHelloEndpoint{IPv4: "198.51.100.18", Port: 19888, NodeID: []byte("fixture-peer")}
	return takeFixtureLocalHello(t, f, peer, end).Message
}

func TestNileAnnouncementsHistoryKeepsItsOwnProtocol(t *testing.T) {
	t.Run("gossip_does_not_supply_history", func(t *testing.T) {
		x := newSourceFixture(t, 2)
		c, f := x.coord, x.f
		a := x.attach(t, x.choose(t, "fixture-A"), 19).Source
		before, err := c.Receive(a, sourcePeerHello(t).Message)
		if err != nil || before.Summary == nil || before.Fetch != nil {
			t.Fatalf("initial historical summary: %+v, %v", before, err)
		}
		wantNileSyncError(t, c.StartAnnouncements(), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
		s := c.Poll()
		out, err := c.Receive(a, nileAnnouncementWire(1, f.ids[3][:]))
		wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
		if out != (p2p.NileSourceMessages{}) || c.Poll() != s {
			t.Fatalf("0x06 changed the 0x09 historical request: %+v, %v", out, err)
		}
		request := requireSourceFetch(t, c, a, f.reply(2, 3), f.ids[3:])
		t.Logf("0x06 rejected while waiting for 0x09; history requests=1 fetch=%x", request.Message)
	})
	t.Run("same_head_is_not_catchup", func(t *testing.T) {
		x := newSourceFixture(t, 2)
		c := x.coord
		a := x.attach(t, x.choose(t, "fixture-A"), 19).Source
		msg, err := c.Receive(a, nileAnnouncerHello(t, 2))
		wantNileViewError(t, err, p2p.NilePeerNotAhead, p2p.NileSelectAnotherPeer)
		if msg != (p2p.NileSourceMessages{}) {
			t.Fatalf("same-head peer produced a catch-up request: %+v", msg)
		}
		t.Log("historical entry does not admit an equal head for catch-up; requests=0")
	})
}

func beginNileAnnouncements(t *testing.T, x *sourceFixture) {
	t.Helper()
	if err := x.coord.StartAnnouncements(); err != nil {
		t.Fatal(err)
	}
	if r := x.coord.Poll(); r.Stage != p2p.NileSourceAnnouncements || r.Choice != nil {
		t.Fatalf("announcement window mixed in historical selection: %+v", r)
	}
}

func attachNileAnnouncer(t *testing.T, x *sourceFixture, source p2p.NileSyncSource) *p2p.NileLocalHello {
	t.Helper()
	out, err := x.coord.AttachAnnouncer(source, localHelloFixtureEndpoint(), localHelloStartMillis)
	local := x.current.local
	if err != nil || out == nil || out.Source != source || out.ViewRevision != local.Revision {
		t.Fatalf("attach announcer: %+v, %v", out, err)
	}
	requireLocalHelloWire(t, out.Message, localHelloFixtureEndpoint(), x.f.ids, local.Lowest, local.Solid.Number, local.Head.Number)
	return out
}

func admitNileAnnouncer(t *testing.T, x *sourceFixture, source p2p.NileSyncSource) {
	t.Helper()
	out, err := x.coord.Receive(source, nileAnnouncerHello(t, x.current.local.Head.Number))
	if err != nil || out != (p2p.NileSourceMessages{}) {
		t.Fatalf("peer HELLO at our head did not enter the live mode: %+v, %v", out, err)
	}
}

func fetchNileAnnouncement(t *testing.T, x *sourceFixture, source p2p.NileSyncSource, msg []byte,
	want [32]byte) *p2p.NileFetchRequest {
	t.Helper()
	r, err := x.coord.Receive(source, msg)
	if err != nil || r.Summary != nil || r.History != nil || r.Fetch == nil ||
		r.Fetch.Source != source || r.Fetch.ViewRevision != x.current.local.Revision || r.Fetch.Requested != 1 ||
		r.Fetch.DeferredIDs != 0 || r.Fetch.InventoryRemaining != 0 ||
		!slices.Equal(decodeNileFetchRequest(t, r.Fetch.Message), [][32]byte{want}) {
		t.Fatalf("want a single live request for %x, got %+v, %v", want, r, err)
	}
	return r.Fetch
}

func requireAnnouncedHandoff(t *testing.T, x *sourceFixture, s p2p.NileSyncSource, raw []byte) *p2p.NileFetchedBatch {
	t.Helper()
	got, err := x.coord.TakeBatch(s)
	if err != nil || got == nil || got.Source != s || got.ViewRevision != x.current.local.Revision ||
		got.Anchor != x.current.local.Head || len(got.Blocks) != 1 || got.Blocks[0].Number != 3 ||
		got.Blocks[0].ID != x.f.ids[3] || !bytes.Equal(got.Blocks[0].Payload, raw[1:]) ||
		got.Receipt != (p2p.NileFetchReceipt{}) {
		t.Fatalf("bad live handoff: %+v, %v", got, err)
	}
	extra, err := x.coord.TakeBatch(s)
	wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	if extra != nil {
		t.Fatal("second live handoff")
	}
	return got
}

func TestNileAnnouncementsTwoSourcesOneExactHandoff(t *testing.T) {
	x := newSourceFixture(t, 2)
	c, f := x.coord, x.f
	view, index, bodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
	beginNileAnnouncements(t, x)
	a, b := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}, p2p.NileSyncSource{Peer: "fixture-B", Connection: 29}
	attachNileAnnouncer(t, x, a)
	attachNileAnnouncer(t, x, b)
	packet := nileAnnouncementWire(1, f.ids[3][:])
	ignore := func(src p2p.NileSyncSource, msg []byte, want p2p.NileSyncReason) {
		t.Helper()
		out, err := c.Receive(src, msg)
		wantNileSyncError(t, err, want, p2p.NileIgnoreSyncMessage)
		if out != (p2p.NileSourceMessages{}) {
			t.Fatalf("rejected packet emitted work: %+v", out)
		}
	}
	ignore(a, packet, p2p.NileSyncNoRequest) // local HELLO sent; peer not admitted
	ignore(p2p.NileSyncSource{Peer: a.Peer, Connection: a.Connection - 1}, packet, p2p.NileSyncWrongSource)
	admitNileAnnouncer(t, x, a)
	admitNileAnnouncer(t, x, b)
	ignore(a, f.reply(2, 3), p2p.NileSyncNoRequest) // 0x09, never a live announcement
	raw3 := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
	ignore(a, raw3, p2p.NileSyncNoRequest) // unsolicited block
	ignore(a, nileAnnouncementWire(1, f.ids[3][:], f.ids[3][:]), p2p.NileAnnouncementPacketDup)
	r, err := c.Receive(b, nileAnnouncementWire(1, f.ids[2][:]))
	if err != nil || r != (p2p.NileSourceMessages{}) {
		t.Fatalf("canonical ID requested again: %+v, %v", r, err)
	}
	// Order of IDs in the packet is not parent evidence; #2 is already known.
	fetch := fetchNileAnnouncement(t, x, a, nileAnnouncementWire(1, f.ids[3][:], f.ids[2][:]), f.ids[3])
	f.now = fetch.Deadline.Add(-time.Nanosecond)
	for _, src := range []p2p.NileSyncSource{b, a, b} {
		if r, err := c.Receive(src, packet); err != nil || r != (p2p.NileSourceMessages{}) {
			t.Fatalf("separate packet repeated a request: %+v, %v", r, err)
		}
	}
	ignore(b, raw3, p2p.NileSyncWrongSource)
	running := c.Poll()
	if running.Stage != p2p.NileSourceBlocks || running.Source != a || running.Until != fetch.Deadline ||
		running.Progress != (p2p.NileFetchProgress{Requested: 1}) {
		t.Fatalf("re-announcement changed fetch routing or deadline: %+v", running)
	}
	reused := bytes.Clone(raw3)
	if out, err := c.Receive(a, reused); err != nil || out != (p2p.NileSourceMessages{}) {
		t.Fatalf("receive requested block: %+v, %v", out, err)
	}
	clear(reused) // an ordinary transport may reuse its input buffer
	buffered := c.Poll()
	if buffered.Stage != p2p.NileSourceBatch ||
		buffered.Progress != (p2p.NileFetchProgress{Requested: 1, Received: 1, BufferedBytes: len(raw3)}) {
		t.Fatalf("buffer bound did not reflect one block: %+v", buffered)
	}
	ignore(a, raw3, p2p.NileFetchDuplicate)
	got := requireAnnouncedHandoff(t, x, a, raw3)
	if err := c.Disconnect(a); err != nil {
		t.Fatal(err)
	}
	if out, err := c.Receive(b, packet); err != nil || out != (p2p.NileSourceMessages{}) {
		t.Fatalf("disconnect after handoff allowed a repeated fetch: %+v, %v", out, err)
	}
	if r := c.Poll(); r.Stage != p2p.NileSourceConsumer ||
		r.Progress != (p2p.NileFetchProgress{AwaitingConsumer: true}) || r.Choice != nil || x.acquired != 1 {
		t.Fatalf("handoff retained a body or implied chain progress: %+v, views=%d", r, x.acquired)
	}
	if x.current.local != view || !maps.Equal(x.current.history, index) || !maps.Equal(x.current.bodies, bodies) {
		t.Fatal("live gossip or handoff changed the local chain")
	}
	t.Logf("A/B exact dedup: requests=1 handoffs=1 buffered=%d→0 fetch=%x anchor=#2/%x candidate=#3/%x; before/after %s",
		buffered.Progress.BufferedBytes, fetch.Message, got.Anchor.ID, got.Blocks[0].ID, nileViewSummary(view))
	c.StopAnnouncements()
	wantNileSyncError(t, c.StartAnnouncements(), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
}

func TestNileAnnouncementsMessageAndQueueBounds(t *testing.T) {
	x := newSourceFixture(t, 2)
	c, f := x.coord, x.f
	// 31 distinct old IDs below the retained range plus one eligible ID
	// exercise the exact packet cap without relying on fake high blocks.
	x.current = newLocalHelloView(f.ids, 2, 2, 2)
	beginNileAnnouncements(t, x)
	a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
	attachNileAnnouncer(t, x, a)
	peer := newLocalHelloView(f.ids, 2, 2, 2)
	out, err := c.Receive(a, takeFixtureLocalHello(t, f, peer, localHelloFixtureEndpoint()).Message)
	if err != nil || out != (p2p.NileSourceMessages{}) {
		t.Fatalf("pruned aligned announcer: %+v, %v", out, err)
	}

	old := make([][]byte, 31)
	for i := range old {
		id := f.ids[1]
		id[31] = byte(i)
		old[i] = id[:]
	}
	exact := append(old, f.ids[3][:])
	overCount := append(exact, f.ids[2][:])
	overBytes := make([]byte, 2049)
	overBytes[0] = 0x06
	tooHigh := f.ids[3]
	binary.BigEndian.PutUint64(tooHigh[:8], 4)
	badHeight := f.ids[3]
	badHeight[0] = 0x80
	for _, tc := range []struct {
		name string
		wire []byte
		want p2p.NileSyncReason
	}{
		{"ids", nileAnnouncementWire(1, overCount...), p2p.NileAnnouncementLimit},
		{"bytes", overBytes, p2p.NileAnnouncementLimit},
		{"bad_id_after_valid_id", nileAnnouncementWire(1, f.ids[3][:], f.ids[2][:31]), p2p.NileAnnouncementInvalid},
		{"unknown_type", nileAnnouncementWire(23, f.ids[3][:]), p2p.NileAnnouncementInvalid},
		{"trx", nileAnnouncementWire(0, f.ids[3][:]), p2p.NileSyncNoRequest},
		{"above_policy", nileAnnouncementWire(1, f.ids[3][:], tooHigh[:]), p2p.NileSyncHeightLimit},
		{"negative_height", nileAnnouncementWire(1, badHeight[:]), p2p.NileAnnouncementInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := c.Receive(a, tc.wire)
			wantNileSyncError(t, err, tc.want, p2p.NileIgnoreSyncMessage)
			if r != (p2p.NileSourceMessages{}) || c.Poll().Stage != p2p.NileSourceAnnouncements {
				t.Fatalf("invalid or unsupported frame allocated persistent work: %+v, %v", r, err)
			}
		})
	}
	// None of the old IDs were read below the retained floor.
	readAt := len(x.current.reads)
	fetchNileAnnouncement(t, x, a, nileAnnouncementWire(1, exact...), f.ids[3])
	for _, read := range x.current.reads[readAt:] {
		if read == "canonical:1@41" {
			t.Fatalf("old advertisement caused a read below retained floor: %v", x.current.reads[readAt:])
		}
	}
	if r := c.Poll(); r.Progress != (p2p.NileFetchProgress{Requested: 1}) {
		t.Fatalf("admitting 32 IDs did not leave exactly one fetch slot: %+v", r)
	}
	t.Logf("32 IDs accepted, 33 and >2048 bytes rejected; requests=1 handoffs=0 pending=1 buffered=0 reads=%v",
		x.current.reads[readAt:])
}

func wantNileAnnouncementHistory(t *testing.T, x *sourceFixture, out p2p.NileSourceMessages, err error,
	src p2p.NileSyncSource, point p2p.NileChainPoint, reason p2p.NileSyncReason) {
	t.Helper()
	want := p2p.NileAnnouncementRecovery{Source: src, ViewRevision: x.current.local.Revision,
		LocalHead: x.current.local.Head, Announced: point, Reason: reason}
	if err != nil || out.Summary != nil || out.Fetch != nil || out.History == nil || *out.History != want {
		t.Fatalf("want one recovery instead of a live request: %+v, %v; want=%+v", out, err, want)
	}
	r := x.coord.Poll()
	if r.Stage != p2p.NileSourcePaused || r.Choice != nil || r.Last.Kind != p2p.NileStopAnnouncementHistory ||
		r.Last.Source != src || r.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("live window not retired after recovery: %+v", r)
	}
	wantNileSyncError(t, r.Last.Err, reason, p2p.NileVerifyAncestor)
}

func TestNileAnnouncementsGapReturnsToHistoryThenReopens(t *testing.T) {
	x := newSourceFixture(t, 1)
	c, f := x.coord, x.f
	initial := x.current
	view1, index1, bodies1 := initial.local, maps.Clone(initial.history), maps.Clone(initial.bodies)
	beginNileAnnouncements(t, x)
	a, b := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}, p2p.NileSyncSource{Peer: "fixture-B", Connection: 29}
	attachNileAnnouncer(t, x, a)
	attachNileAnnouncer(t, x, b)
	admitNileAnnouncer(t, x, a)
	admitNileAnnouncer(t, x, b)
	msg := nileAnnouncementWire(1, f.ids[3][:])
	p3 := p2p.NileChainPoint{Number: 3, ID: f.ids[3]}
	out, err := c.Receive(a, msg)
	wantNileAnnouncementHistory(t, x, out, err, a, p3, p2p.NileAnnouncementGap)
	for _, src := range []p2p.NileSyncSource{b, a} {
		r, err := c.Receive(src, msg)
		wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
		if r != (p2p.NileSourceMessages{}) {
			t.Fatalf("retired live source emitted another recovery: %+v", r)
		}
	}

	// Real history state machine, not an announcement-to-summary conversion.
	c.Resume()
	choice := x.choose(t, a.Peer)
	_, err = c.Attach(choice, a, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
	history := x.attach(t, choice, 36).Source
	summary, err := c.Receive(history, sourcePeerHello(t).Message)
	if err != nil || summary.Summary == nil || summary.History != nil || summary.Fetch != nil ||
		!slices.Equal(decodeNileSummary(t, summary.Summary.Message), []p2p.NileChainPoint{view1.Head}) {
		t.Fatalf("history did not use the current local #1 summary: %+v, %v", summary, err)
	}
	req := requireSourceFetch(t, c, history, f.reply(1, 3), f.ids[2:])
	blocks := nileFetchFixtureBlocks(t)
	wire2, wire3 := nileFetchWireBlock(t, blocks[2]), nileFetchWireBlock(t, blocks[3])
	// The history path is allowed to assemble the checked list out of
	// arrival order. The old live source cannot fill any slot.
	_, err = c.Receive(a, wire3)
	wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	if _, err := c.Receive(history, wire3); err != nil {
		t.Fatal(err)
	}
	missing, err := c.TakeBatch(history)
	wantNileSyncError(t, err, p2p.NileFetchIncomplete, p2p.NileWaitForBlocks)
	if missing != nil || c.Poll().Progress.Received != 1 {
		t.Fatal("missing historical parent leaked a candidate")
	}
	if _, err := c.Receive(history, wire2); err != nil {
		t.Fatal(err)
	}
	batch, err := c.TakeBatch(history)
	if err != nil || batch == nil || batch.Anchor != view1.Head || batch.Source != history ||
		len(batch.Blocks) != 2 || batch.Blocks[0].ID != f.ids[2] || batch.Blocks[1].ID != p3.ID {
		t.Fatalf("historical gap recovery: %+v, %v", batch, err)
	}
	more, err := c.Continue(history, batch.Receipt)
	wantNileSyncError(t, err, p2p.NileFetchInventoryExhausted, p2p.NileNeedCheckedInventory)
	if more != nil || c.Poll().Stage != p2p.NileSourcePaused {
		t.Fatal("history exhaustion produced an implicit readiness or retry")
	}
	if initial.local != view1 || !maps.Equal(initial.history, index1) || !maps.Equal(initial.bodies, bodies1) {
		t.Fatal("historical candidates rewrote the view")
	}

	// Only the external fixture operator supplies a newly trusted #2 head;
	// the previous candidate handoff did not advance the view.
	x.current = newLocalHelloView(f.ids, 0, 1, 2)
	x.current.local.Revision, x.current.current = 42, 42
	view2, index2, bodies2 := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
	beginNileAnnouncements(t, x)
	newB := p2p.NileSyncSource{Peer: b.Peer, Connection: 47}
	attachNileAnnouncer(t, x, newB)
	admitNileAnnouncer(t, x, newB)
	liveReq := fetchNileAnnouncement(t, x, newB, msg, p3.ID)
	if _, err := c.Receive(newB, wire3); err != nil {
		t.Fatal(err)
	}
	requireAnnouncedHandoff(t, x, newB, wire3)
	if x.current.local != view2 || !maps.Equal(x.current.history, index2) || !maps.Equal(x.current.bodies, bodies2) || x.acquired != 3 {
		t.Fatal("reopening changed the trusted view or reused the old view")
	}
	t.Logf("gap: live requests=0 handoffs=0 recovery=1; history summaries=1 fetches=1 handoffs=1 fetch=%x; "+
		"external #2 view reopened: requests=1 handoffs=1 fetch=%x; before/after %s then %s; reads of views=%d",
		req.Message, liveReq.Message, nileViewSummary(view1), nileViewSummary(view2), x.acquired)
}

func TestNileAnnouncementsIDMismatchAllowsOnlyNewBoundRequest(t *testing.T) {
	x := newSourceFixture(t, 2)
	c, f := x.coord, x.f
	beginNileAnnouncements(t, x)
	a, b := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}, p2p.NileSyncSource{Peer: "fixture-B", Connection: 29}
	for _, src := range []p2p.NileSyncSource{a, b} {
		attachNileAnnouncer(t, x, src)
		admitNileAnnouncer(t, x, src)
	}
	claim := f.ids[3]
	claim[31] ^= 1
	wire := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
	badReq := fetchNileAnnouncement(t, x, a, nileAnnouncementWire(1, claim[:]), claim)
	out, err := c.Receive(a, wire)
	wantNileSyncError(t, err, p2p.NileFetchUnrequested, p2p.NileSelectAnotherPeer)
	if r := c.Poll(); out != (p2p.NileSourceMessages{}) || r.Stage != p2p.NileSourceAnnouncements ||
		r.Progress != (p2p.NileFetchProgress{}) || r.Last.Kind != p2p.NileStopSourceRejected {
		t.Fatalf("full ID mismatch retained a candidate: %+v, %+v", out, r)
	}
	goodReq := fetchNileAnnouncement(t, x, b, nileAnnouncementWire(1, f.ids[3][:]), f.ids[3])
	if got, err := c.Receive(a, wire); got != (p2p.NileSourceMessages{}) || err == nil {
		t.Fatal("superseded connection filled the new live request")
	}
	if _, err := c.Receive(b, wire); err != nil {
		t.Fatal(err)
	}
	requireAnnouncedHandoff(t, x, b, wire)
	t.Logf("mismatched announcement: A requests=1 handoffs=0 fetch=%x; B requests=1 handoffs=1 fetch=%x",
		badReq.Message, goodReq.Message)
}

func TestNileAnnouncementsConflictingIDOrParentNeedsHistory(t *testing.T) {
	for _, tc := range []struct {
		name string
		want p2p.NileSyncReason
	}{
		{"same_height", p2p.NileAnnouncementConflict},
		{"competing_next_ids", p2p.NileAnnouncementConflict},
		{"wrong_parent", p2p.NileFetchWrongParent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c, f := x.coord, x.f
			beginNileAnnouncements(t, x)
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
			attachNileAnnouncer(t, x, a)
			admitNileAnnouncer(t, x, a)
			claims := p2p.NileChainPoint{Number: 2, ID: f.ids[2]}
			requests := 0
			src := a
			var message []byte
			switch tc.name {
			case "same_height":
				claims.ID[31] ^= 1
				message = nileAnnouncementWire(1, claims.ID[:])
			case "competing_next_ids":
				fetchNileAnnouncement(t, x, a, nileAnnouncementWire(1, f.ids[3][:]), f.ids[3])
				src = p2p.NileSyncSource{Peer: "fixture-B", Connection: 29}
				attachNileAnnouncer(t, x, src)
				admitNileAnnouncer(t, x, src)
				claims = p2p.NileChainPoint{Number: 3, ID: f.ids[3]}
				claims.ID[31] ^= 1
				message = nileAnnouncementWire(1, claims.ID[:])
				requests = 1
			case "wrong_parent":
				blk := nileFetchFixtureBlocks(t)[3]
				blk.BlockHeader.RawData.ParentHash[31] ^= 1
				claims = p2p.NileChainPoint{Number: 3, ID: nileFetchComputedID(t, blk)}
				fetchNileAnnouncement(t, x, a, nileAnnouncementWire(1, claims.ID[:]), claims.ID)
				message = nileFetchWireBlock(t, blk)
				requests = 1
			}
			out, err := c.Receive(src, message)
			wantNileAnnouncementHistory(t, x, out, err, src, claims, tc.want)
			late, err := c.TakeBatch(a)
			wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if late != nil || x.current.local.Head.ID != f.ids[2] || x.current.local.Solid.ID != f.ids[1] {
				t.Fatal("a conflicting ID or parent changed the anchor or released a block")
			}
			t.Logf("%s: requests=%d handoffs=0 recovery=1; head and solid unchanged", tc.name, requests)
		})
	}
}
