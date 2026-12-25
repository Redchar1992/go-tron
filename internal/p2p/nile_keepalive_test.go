package p2p_test

import (
	"bytes"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func TestNileKeepaliveLegacyReceiveBoundary(t *testing.T) {
	x := newNileAnnouncementRetryFixture(t)
	c := x.coord
	before := c.Poll()
	out, err := c.Receive(x.a, []byte{0x22, 0xc0})
	wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	after := c.Poll()
	if out != (p2p.NileSourceMessages{}) || before != after || after.Stage != p2p.NileSourceBlocks {
		t.Fatalf("legacy receive took an unsupported control frame as sync work: %+v, %+v -> %+v", out, before, after)
	}
	t.Logf("legacy 22c0: stage=%s -> %s sameDeadline=%t pending=%d buffered=%d replies=0",
		before.Stage, after.Stage, before.Until.Equal(after.Until), after.Progress.Requested, after.Progress.BufferedBytes)
}

func wantNileKeepalivePong(t *testing.T, c *p2p.NileSourceCoordinator, source p2p.NileSyncSource) *p2p.NileKeepaliveReply {
	t.Helper()
	wire := []byte{0x22, 0xc0}
	r, err := c.ReceiveWithKeepalive(source, wire)
	clear(wire) // no reply may alias the reader's input buffer
	if err != nil || r.NileSourceMessages != (p2p.NileSourceMessages{}) || r.Pong == nil ||
		r.Pong.Source != source || !bytes.Equal(r.Pong.Message, []byte{0x23, 0xc0}) {
		t.Fatalf("deframed 22c0 did not return one 23c0 for %+v: %+v, %v", source, r, err)
	}
	return r.Pong
}

func wantNileKeepaliveRejected(t *testing.T, c *p2p.NileSourceCoordinator, source p2p.NileSyncSource,
	wire []byte, reason p2p.NileSyncReason) {
	t.Helper()
	r, err := c.ReceiveWithKeepalive(source, wire)
	wantNileSyncError(t, err, reason, p2p.NileIgnoreSyncMessage)
	if r != (p2p.NileSessionMessages{}) {
		t.Fatalf("rejected frame %x produced work: %+v", wire, r)
	}
}

func wantNilePongIgnored(t *testing.T, c *p2p.NileSourceCoordinator, source p2p.NileSyncSource) {
	t.Helper()
	r, err := c.ReceiveWithKeepalive(source, []byte{0x23, 0xc0})
	if err != nil || r != (p2p.NileSessionMessages{}) {
		t.Fatalf("unsolicited PONG produced work or a reflection: %+v, %v", r, err)
	}
}

func admitNileKeepaliveAnnouncer(t *testing.T, x *sourceFixture, source p2p.NileSyncSource) {
	t.Helper()
	r, err := x.coord.ReceiveWithKeepalive(source, nileAnnouncerHello(t, x.current.local.Head.Number))
	if err != nil || r != (p2p.NileSessionMessages{}) {
		t.Fatalf("combined ingress did not pass HELLO through the live coordinator: %+v, %v", r, err)
	}
}

func TestNileKeepaliveHistoryDoesNotExtendDeadline(t *testing.T) {
	for _, mode := range []string{"await_inventory", "await_blocks"} {
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 1)
			c, f := x.coord, x.f
			local, index, bodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
			a := x.attach(t, x.choose(t, "fixture-A"), 17)
			ping := []byte{0x22, 0xc0}
			wantNileKeepaliveRejected(t, c, a.Source, ping, p2p.NileSyncNoRequest)
			peer := sourcePeerHello(t).Message
			checkSummary := func(source p2p.NileSyncSource) {
				t.Helper()
				out, err := c.ReceiveWithKeepalive(source, peer)
				if err != nil || out.Pong != nil || out.Summary == nil || out.Fetch != nil ||
					out.Summary.Source != source ||
					!slices.Equal(decodeNileSummary(t, out.Summary.Message), []p2p.NileChainPoint{local.Head}) {
					t.Fatalf("history HELLO was not routed through the existing summary path: %+v, %v", out, err)
				}
			}
			checkFetch := func(source p2p.NileSyncSource) {
				t.Helper()
				out, err := c.ReceiveWithKeepalive(source, f.reply(1, 3))
				if err != nil || out.Pong != nil || out.Summary != nil || out.Fetch == nil ||
					out.Fetch.Source != source || !slices.Equal(decodeNileFetchRequest(t, out.Fetch.Message), f.ids[2:]) {
					t.Fatalf("historical inventory was not routed to the original request: %+v, %v", out, err)
				}
			}
			checkBlock := func(source p2p.NileSyncSource, msg []byte) {
				t.Helper()
				r, err := c.ReceiveWithKeepalive(source, msg)
				if err != nil || r != (p2p.NileSessionMessages{}) {
					t.Fatalf("block through combined ingress: %+v, %v", r, err)
				}
			}
			checkSummary(a.Source)
			summaryState := c.Poll()
			wantNileKeepalivePong(t, c, a.Source)
			wantNilePongIgnored(t, c, a.Source)
			if r := c.Poll(); r != summaryState || r.Stage != p2p.NileSourceInventory {
				t.Fatalf("PING or PONG displaced the historical summary: %+v", r)
			}
			blocks := nileFetchFixtureBlocks(t)
			wire2, wire3 := nileFetchWireBlock(t, blocks[2]), nileFetchWireBlock(t, blocks[3])
			aFetches := 0
			if mode == "await_blocks" {
				checkFetch(a.Source)
				aFetches = 1
				checkBlock(a.Source, wire3) // A stalls with a single later block buffered
			}
			saved := c.Poll()
			f.now = a.Deadline.Add(-time.Nanosecond)
			wantNileKeepalivePong(t, c, a.Source)
			wantNileKeepalivePong(t, c, a.Source)
			if r := c.Poll(); r != saved || string(r.Stage) != mode || !r.Until.Equal(a.Deadline) {
				t.Fatalf("PONG changed the original historical deadline or buffered progress: before=%+v after=%+v", saved, r)
			}
			f.now = a.Deadline
			wantNileKeepaliveRejected(t, c, a.Source, ping, p2p.NileSyncTimedOut)
			selected := c.Poll()
			if selected.Choice == nil || selected.Choice.Peer != "fixture-B" ||
				selected.Last.Kind != p2p.NileStopSourceTimeout || selected.Last.Source != a.Source ||
				selected.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("heartbeats prevented bounded polling recovery: %+v", selected)
			}
			wantNileKeepaliveRejected(t, c, a.Source, ping, p2p.NileSyncWrongSource)
			b := x.attach(t, *selected.Choice, 31)
			checkSummary(b.Source)
			checkFetch(b.Source)
			if r := c.Poll(); r.Progress != (p2p.NileFetchProgress{Requested: 2}) {
				t.Fatalf("new source inherited A's untrusted block: %+v", r)
			}
			checkBlock(b.Source, wire2)
			checkBlock(b.Source, wire3)
			batch, err := c.TakeBatch(b.Source)
			if err != nil || batch == nil || batch.Source != b.Source || batch.Anchor != local.Head ||
				len(batch.Blocks) != 2 || batch.Blocks[0].ID != f.ids[2] || batch.Blocks[1].ID != f.ids[3] {
				t.Fatalf("replacement history did not deliver both required IDs in one candidate batch: %+v, %v", batch, err)
			}
			again, err := c.TakeBatch(b.Source)
			wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			if again != nil || x.current.local != local || !maps.Equal(x.current.history, index) ||
				!maps.Equal(x.current.bodies, bodies) {
				t.Fatal("history heartbeats caused duplicate handoff or a chain write")
			}
			t.Logf("history %s: ping=22c0 pong=23c0 replies=3, inbound PONG replies=0, "+
				"A summaries=1 fetches=%d buffered=%d→0, B summaries=1 fetches=1 handoffs=1; original due=%s; unchanged %s",
				mode, aFetches, saved.Progress.BufferedBytes, a.Deadline.UTC(), nileViewSummary(local))
		})
	}
}

func TestNileKeepaliveLiveAdmissionAndPayload(t *testing.T) {
	x := newSourceFixture(t, 2)
	c, f := x.coord, x.f
	before := x.current.local
	beginNileAnnouncements(t, x)
	a, b := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}, p2p.NileSyncSource{Peer: "fixture-B", Connection: 29}
	ping := []byte{0x22, 0xc0}
	wantNileKeepaliveRejected(t, c, a, ping, p2p.NileSyncWrongSource)
	attachNileAnnouncer(t, x, a)
	wantNileKeepaliveRejected(t, c, a, ping, p2p.NileSyncNoRequest)
	admitNileKeepaliveAnnouncer(t, x, a)
	attachNileAnnouncer(t, x, b)
	admitNileKeepaliveAnnouncer(t, x, b)

	local := c.Poll()
	first := wantNileKeepalivePong(t, c, a)
	first.Message[0] = 0x22 // caller owns this handoff, not later replies
	wantNileKeepalivePong(t, c, a)
	wantNileKeepalivePong(t, c, b)
	wantNilePongIgnored(t, c, b)
	for _, msg := range [][]byte{{0x22}, {0x22, 0}, {0x22, 0xc0, 0}, {0x23}, {0x23, 0}} {
		wantNileKeepaliveRejected(t, c, a, msg, p2p.NileSyncInvalidKeepalive)
	}
	wantNileKeepaliveRejected(t, c, a, nil, p2p.NileSyncNoRequest)
	wantNileKeepaliveRejected(t, c, a, []byte{0x7f, 0xc0}, p2p.NileSyncNoRequest)
	if r := c.Poll(); r != local || r.Stage != p2p.NileSourceAnnouncements || !r.Until.IsZero() {
		t.Fatalf("an otherwise idle live window gained deadlines or work: %+v", r)
	}

	if err := c.Disconnect(a); err != nil {
		t.Fatal(err)
	}
	wantNileKeepaliveRejected(t, c, a, ping, p2p.NileSyncWrongSource)
	replacement := p2p.NileSyncSource{Peer: a.Peer, Connection: 42}
	attachNileAnnouncer(t, x, replacement)
	wantNileKeepaliveRejected(t, c, replacement, ping, p2p.NileSyncNoRequest)
	admitNileKeepaliveAnnouncer(t, x, replacement)
	wantNileKeepaliveRejected(t, c, a, ping, p2p.NileSyncWrongSource)
	wantNileKeepalivePong(t, c, replacement)
	x.current.current++ // fixture invalidates the view; PING itself must not.
	out, err := c.ReceiveWithKeepalive(replacement, ping)
	wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
	if p := c.Poll(); out != (p2p.NileSessionMessages{}) || p.Last.Kind != p2p.NileStopLocal ||
		p.Choice != nil || x.current.local != before || before.Head.ID != f.ids[2] || before.Solid.ID != f.ids[1] {
		t.Fatalf("stale view produced a response or chain change: %+v, %+v", out, p)
	}
	t.Logf("idle: replies=4 (including one fresh admitted generation), invalid/unsolicited/old/stale=0 "+
		"requests=0 handoffs=0 buffered=0; unchanged %s", nileViewSummary(before))
}

func TestNileKeepaliveDoesNotMaskLiveSilence(t *testing.T) {
	x := newSourceFixture(t, 2)
	c, f := x.coord, x.f
	local, index, bodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
	beginNileAnnouncements(t, x)
	a, b := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}, p2p.NileSyncSource{Peer: "fixture-B", Connection: 29}
	for _, src := range []p2p.NileSyncSource{a, b} {
		attachNileAnnouncer(t, x, src)
		admitNileKeepaliveAnnouncer(t, x, src)
	}
	ann, ping := nileAnnouncementWire(1, f.ids[3][:]), []byte{0x22, 0xc0}
	out, err := c.ReceiveWithKeepalive(a, ann)
	if err != nil || out.Pong != nil || out.Fetch == nil || out.Summary != nil || out.History != nil ||
		out.Fetch.Source != a || !slices.Equal(decodeNileFetchRequest(t, out.Fetch.Message), f.ids[3:]) {
		t.Fatalf("live announcement did not use the existing single-block fetch: %+v, %v", out, err)
	}
	first := out.Fetch
	if out, err := c.ReceiveWithKeepalive(b, ann); err != nil || out != (p2p.NileSessionMessages{}) {
		t.Fatalf("B should announce once without starting parallel work: %+v, %v", out, err)
	}
	running := c.Poll()
	f.now = first.Deadline.Add(-time.Nanosecond)
	wantNileKeepalivePong(t, c, a)
	wantNileKeepalivePong(t, c, a) // A sends only heartbeats, never its block
	wantNilePongIgnored(t, c, a)
	if r := c.Poll(); r != running || r.Stage != p2p.NileSourceBlocks || !r.Until.Equal(first.Deadline) {
		t.Fatalf("A's heartbeat extended its #3 request: %+v", r)
	}

	f.now = first.Deadline
	wantNileKeepaliveRejected(t, c, a, ping, p2p.NileSyncTimedOut)
	ready := c.Poll()
	cutoff := first.Deadline.Add(x.opts.Sync.Timeout)
	if ready.Stage != p2p.NileSourceAnnouncementRetry || ready.Source != b || ready.Last.Source != a ||
		ready.Last.Kind != p2p.NileStopSourceTimeout || !ready.Until.Equal(cutoff) ||
		ready.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("heartbeats prevented normal timeout and saved backup selection: %+v", ready)
	}
	wantNileKeepalivePong(t, c, b) // B still has an admitted connection, not a sent request
	wantNileKeepaliveRejected(t, c, a, ping, p2p.NileSyncWrongSource)
	if r := c.Poll(); r != ready {
		t.Fatalf("heartbeat claimed B's saved request or renewed the round: %+v", r)
	}
	retry, err := c.TakeAnnouncementRetry()
	if err != nil || retry == nil || retry.Source != b || !retry.Deadline.Equal(cutoff) ||
		!slices.Equal(decodeNileFetchRequest(t, retry.Message), f.ids[3:]) {
		t.Fatalf("did not use B's existing announcement exactly once: %+v, %v", retry, err)
	}
	wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	f.now = retry.Deadline.Add(-time.Nanosecond)
	bRunning := c.Poll()
	wantNileKeepalivePong(t, c, b)
	if r := c.Poll(); r != bRunning || r.Progress != (p2p.NileFetchProgress{Requested: 1}) ||
		!r.Until.Equal(retry.Deadline) {
		t.Fatalf("B's heartbeat altered its request before the block arrived: %+v", r)
	}

	raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
	if late, err := c.ReceiveWithKeepalive(a, raw); late != (p2p.NileSessionMessages{}) || err == nil {
		t.Fatalf("late A block competed for B's slot: %+v, %v", late, err)
	}
	if out, err := c.ReceiveWithKeepalive(b, raw); err != nil || out != (p2p.NileSessionMessages{}) {
		t.Fatalf("valid B block did not go through the existing candidate path: %+v, %v", out, err)
	}
	buffered := c.Poll().Progress.BufferedBytes
	handoff := requireAnnouncedHandoff(t, x, b, raw)
	if buffered != len(raw) || c.Poll().Progress.BufferedBytes != 0 || x.current.local != local ||
		!maps.Equal(x.current.history, index) || !maps.Equal(x.current.bodies, bodies) || x.acquired != 1 {
		t.Fatal("live heartbeats changed the canonical view or candidate ownership")
	}
	t.Logf("P11: A replies=2 fetches=1 no block, B replies=2 announcements=1 fetches=1 handoffs=1; "+
		"fixed A due=%s B due=%s candidate=%x buffered=%d→0; unchanged %s",
		first.Deadline.UTC(), retry.Deadline.UTC(), handoff.Blocks[0].ID, buffered, nileViewSummary(local))
}

func TestNileKeepaliveDoesNotSettleConsumerReview(t *testing.T) {
	for _, mode := range []string{"deadline", "unknown_report"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileAnnouncementRetryFixture(t)
			c, local := x.coord, x.current.local
			h := handoffNileConsumerFixture(t, x, false)
			consumer := c.Poll()
			wantNileKeepalivePong(t, c, x.a)
			x.f.now = h.ResultDue.Add(-time.Nanosecond)
			wantNileKeepalivePong(t, c, x.a)
			wantNilePongIgnored(t, c, x.b)
			if r := c.Poll(); r != consumer || r.Stage != p2p.NileSourceConsumer || !r.Until.Equal(h.ResultDue) ||
				r.Progress != (p2p.NileFetchProgress{AwaitingConsumer: true}) || x.acquired != 1 {
				t.Fatalf("heartbeat affected local consumer timing, bytes or proof: %+v", r)
			}
			ping := []byte{0x22, 0xc0}
			if mode == "deadline" {
				x.f.now = h.ResultDue
				wantNileKeepaliveRejected(t, c, x.a, ping, p2p.NileSyncTimedOut)
			} else {
				r, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedUnknown)
				if err != nil || r.Status != p2p.NileAnnouncementUncertain {
					t.Fatalf("unknown consumer was mistaken for a confirmed candidate: %+v, %v", r, err)
				}
			}
			review := c.Poll()
			if review.Stage != p2p.NileSourceAnnouncementReview || review.Last.Kind != p2p.NileStopConsumer ||
				!review.Until.IsZero() || review.Choice != nil || review.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("P12 did not enter consumer review: %+v", review)
			}
			wantNileKeepaliveRejected(t, c, x.a, ping, p2p.NileSyncWrongSource)
			if r := c.Poll(); r != review {
				t.Fatalf("heartbeat reopened a retired consumer window: %+v", r)
			}
			result, err := c.RecheckAnnouncementResult()
			if err != nil || result.Status != p2p.NileAnnouncementUncertain || result.Local != local ||
				x.current.local != local {
				t.Fatalf("PONG acted as canonical evidence: %+v, %v", result, err)
			}
			wantNileConsumerBlocked(t, c)
			t.Logf("P12 %s: A replies=2 while admitted, expired/retired replies=0, requests=1 handoffs=1 "+
				"after_handoff_bytes=0 retries=0, original due=%s; unchanged %s",
				mode, h.ResultDue.UTC(), nileViewSummary(local))
		})
	}
}
