package p2p_test

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func wantNileDeparture(t *testing.T, c *p2p.NileSourceCoordinator, source p2p.NileSyncSource,
	wire []byte, stage p2p.NileSourceStage, reason core.ReasonCode, present, known bool) *p2p.NilePeerDeparture {
	t.Helper()
	out, err := c.ReceiveWithKeepalive(source, wire)
	want := p2p.NilePeerDeparture{Source: source, Stage: stage, Reason: reason, HasReason: present, KnownReason: known}
	if err != nil || out.Departure == nil || *out.Departure != want ||
		out.NileSourceMessages != (p2p.NileSourceMessages{}) || out.Pong != nil {
		t.Fatalf("departure %x: got %+v, %v; want only %+v", wire, out, err, want)
	}
	t.Logf("wire=%x departed=%s/%d stage=%s reason=%d present=%t known=%t",
		wire, source.Peer, source.Connection, stage, reason, present, known)
	return out.Departure
}

func wantNileDepartureCause(t *testing.T, r p2p.NileSourceReport, d p2p.NilePeerDeparture) {
	t.Helper()
	var cause p2p.NilePeerDeparture
	if r.Last.Kind != p2p.NileStopSourceDisconnected || r.Last.Source != d.Source ||
		!errors.As(r.Last.Err, &cause) || cause != d {
		t.Fatalf("departure diagnostic was not bound to the retired connection: %+v; want %+v", r.Last, d)
	}
}

func TestNileDepartureLiveRetiresCurrentSource(t *testing.T) {
	x := newNileAnnouncementRetryFixture(t)
	c, f := x.coord, x.f
	local, index, bodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
	x.announceBackup(t) // exactly once, before A leaves
	before := c.Poll()
	wantNileKeepalivePong(t, c, x.a)
	f.now = f.now.Add(x.opts.Sync.Timeout / 3)
	wire := []byte{0x21, 0x08, 0x08}
	d := wantNileDeparture(t, c, x.a, wire, p2p.NileSourceBlocks, 8, true, true)
	after := c.Poll()
	if before.Source != x.a || before.Progress != (p2p.NileFetchProgress{Requested: 1}) ||
		!before.Until.Equal(x.first.Deadline) ||
		after.Stage != p2p.NileSourceAnnouncementRetry || after.Source != x.b || after.Progress.Requested != 0 ||
		!after.Until.Equal(x.first.Deadline.Add(x.opts.Sync.Timeout)) {
		t.Fatalf("leaving A did not retire its request and expose the saved B: %+v -> %+v", before, after)
	}
	previous := *d
	d.Reason = core.ReasonCode_BAD_PROTOCOL // caller-owned report is not the cause in Last
	wantNileDepartureCause(t, after, previous)
	wantNileKeepaliveRejected(t, c, x.a, wire, p2p.NileSyncWrongSource)
	wantNileSyncError(t, c.Disconnect(x.a), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	if r := c.Poll(); r != after {
		t.Fatalf("duplicate notice or bottom-level callback disturbed the ready backup: %+v", r)
	}
	b := x.claimB(t, f.now.Add(x.opts.Sync.Timeout))
	wantNileKeepalivePong(t, c, x.b)
	wantNileKeepaliveRejected(t, c, x.a, wire, p2p.NileSyncWrongSource)
	wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
	if got, err := c.ReceiveWithKeepalive(x.b, raw); err != nil || got != (p2p.NileSessionMessages{}) {
		t.Fatalf("B block through the same session entry: %+v, %v", got, err)
	}
	buffered := c.Poll().Progress.BufferedBytes
	batch := requireAnnouncedHandoff(t, x.sourceFixture, x.b, raw)
	if buffered != len(raw) || c.Poll().Progress.BufferedBytes != 0 || x.current.local != local ||
		!maps.Equal(x.current.history, index) || !maps.Equal(x.current.bodies, bodies) {
		t.Fatal("remote departure or handoff changed the canonical view or retained bytes")
	}
	t.Logf("live: A fetched=1 deadline=%s retired before expiry; B announcements=1 fetched=1 deadline=%s, "+
		"handoffs=1 anchor=%x candidate=%x buffered=%d→0; unchanged %s",
		x.first.Deadline.UTC(), b.Deadline.UTC(), batch.Anchor.ID, batch.Blocks[0].ID, buffered, nileViewSummary(local))
}

func TestNileDepartureProto3ReasonPolicy(t *testing.T) {
	for _, item := range []struct {
		reason core.ReasonCode
		wire   []byte
	}{
		{core.ReasonCode_REQUESTED, nil},
		{core.ReasonCode_PEER_QUITING, []byte{0x08, 0x08}},
		{core.ReasonCode_UNKNOWN, []byte{0x08, 0xff, 0x01}},
	} {
		got, err := proto.Marshal(&core.DisconnectMessage{Reason: item.reason})
		if err != nil || !bytes.Equal(got, item.wire) {
			t.Fatalf("vendored proto3 serialized reason %d as %x (want %x): %v", item.reason, got, item.wire, err)
		}
	}

	for _, tc := range []struct {
		name       string
		wire       []byte
		code       core.ReasonCode
		has, known bool
	}{
		{"omitted_default", []byte{0x21}, 0, false, true},
		{"explicit_default", []byte{0x21, 0x08, 0}, 0, true, true},
		{"defined_unknown", []byte{0x21, 0x08, 0xff, 0x01}, 255, true, true},
		{"undefined_enum", []byte{0x21, 0x08, 0x80, 0x02}, 256, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			beginNileAnnouncements(t, x)
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
			attachNileAnnouncer(t, x, a)
			admitNileKeepaliveAnnouncer(t, x, a)
			local := x.current.local
			d := wantNileDeparture(t, x.coord, a, tc.wire, p2p.NileSourceAnnouncements, tc.code, tc.has, tc.known)
			r := x.coord.Poll()
			wantNileDepartureCause(t, r, *d)
			if r.Stage != p2p.NileSourceAnnouncements || !r.Until.IsZero() || r.Choice != nil ||
				r.Progress != (p2p.NileFetchProgress{}) || x.current.local != local {
				t.Fatalf("advisory enum affected more than the named connection: %+v", r)
			}
		})
	}
}

func TestNileDepartureMalformedDoesNotRetire(t *testing.T) {
	x := newNileAnnouncementRetryFixture(t)
	c := x.coord
	x.announceBackup(t)
	before := c.Poll()
	for _, wire := range [][]byte{
		{0x21, 0x08},                               // reason not finished
		{0x21, 0x0a, 0x01, 0x08},                   // reason has the wrong wire type
		{0x21, 0x08, 0x08, 0x08, 0x08},             // duplicate field
		{0x21, 0x08, 0x08, 0x10, 0x01},             // unknown trailing field
		{0x21, 0x08, 0x88, 0x00},                   // noncanonical reason encoding
		{0x21, 0x08, 0x88, 0x80, 0x80, 0x80, 0x10}, // large integer must not truncate to 8
		{0x21, 0x08, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01},
	} {
		wantNileKeepaliveRejected(t, c, x.a, wire, p2p.NileSyncInvalidDeparture)
	}
	wantNileKeepaliveRejected(t, c, x.a, nil, p2p.NileSyncNoRequest)
	wantNileKeepaliveRejected(t, c, p2p.NileSyncSource{Peer: x.a.Peer, Connection: x.a.Connection - 1},
		[]byte{0x21, 0x08, 0x08}, p2p.NileSyncWrongSource)
	wantNileKeepalivePong(t, c, x.a)
	wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	if r := c.Poll(); r != before || r.Stage != p2p.NileSourceBlocks || r.Progress.Requested != 1 ||
		!r.Until.Equal(x.first.Deadline) {
		t.Fatalf("malformed or mismatched notice retired the original request: %+v", r)
	}
	t.Log("malformed/empty/old generation: dispositions=0, outgoing sync=0, A pending=1 unchanged")
}

func TestNileDepartureHistoryUsesFreshAnchor(t *testing.T) {
	for _, stage := range []p2p.NileSourceStage{p2p.NileSourceHello, p2p.NileSourceInventory, p2p.NileSourceBlocks} {
		t.Run(string(stage), func(t *testing.T) {
			x := newSourceFixture(t, 1)
			c, f := x.coord, x.f
			local, index, bodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
			wire := []byte{0x21, 0x08, 0x02} // a diagnostic BAD_PROTOCOL, not a trust verdict
			ticket := x.choose(t, "fixture-A")
			wantNileKeepaliveRejected(t, c, p2p.NileSyncSource{Peer: ticket.Peer, Connection: 17},
				wire, p2p.NileSyncWrongSource) // a selection is not an attached connection
			a := x.attach(t, ticket, 17)
			peer := sourcePeerHello(t).Message
			checkSummary := func(src p2p.NileSyncSource) {
				t.Helper()
				r, err := c.ReceiveWithKeepalive(src, peer)
				if err != nil || r.Summary == nil || r.Fetch != nil || r.Pong != nil || r.Departure != nil ||
					r.Summary.Source != src ||
					!slices.Equal(decodeNileSummary(t, r.Summary.Message), []p2p.NileChainPoint{local.Head}) {
					t.Fatalf("did not request a checked summary from the trusted #1: %+v, %v", r, err)
				}
			}
			blocks := nileFetchFixtureBlocks(t)
			raw2, raw3 := nileFetchWireBlock(t, blocks[2]), nileFetchWireBlock(t, blocks[3])
			if stage != p2p.NileSourceHello {
				checkSummary(a.Source)
			}
			wantBytes := 0
			if stage == p2p.NileSourceBlocks {
				requireSourceFetch(t, c, a.Source, f.reply(1, 3), f.ids[2:])
				if r, err := c.ReceiveWithKeepalive(a.Source, raw3); r != (p2p.NileSessionMessages{}) || err != nil {
					t.Fatalf("did not buffer A's partial block: %+v, %v", r, err)
				}
				wantBytes = len(raw3)
			}
			pre := c.Poll()
			if pre.Stage != stage || !pre.Until.Equal(a.Deadline) || pre.Progress.BufferedBytes != wantBytes {
				t.Fatalf("did not reach %s with the expected buffer: %+v", stage, pre)
			}
			f.now = a.Deadline.Add(-time.Nanosecond)
			notice := wantNileDeparture(t, c, a.Source, wire, stage, 2, true, true)
			r := c.Poll()
			wantNileDepartureCause(t, r, *notice)
			if r.Choice == nil || r.Choice.Peer != "fixture-B" || r.Last.Stage != stage ||
				r.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("history did not release A and its partial buffer: %+v", r)
			}
			wantNileSyncError(t, c.Disconnect(a.Source), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			b := x.attach(t, *r.Choice, 31)
			checkSummary(b.Source)
			wantNileKeepalivePong(t, c, b.Source)
			waiting := c.Poll()
			wantNileKeepaliveRejected(t, c, a.Source, wire, p2p.NileSyncWrongSource)
			if after := c.Poll(); after != waiting || after.Stage != p2p.NileSourceInventory ||
				!after.Until.Equal(b.Deadline) {
				t.Fatalf("late A departure changed B's anchored summary: %+v", after)
			}
			bFetches, handoffs := 0, 0
			if stage == p2p.NileSourceBlocks {
				requireSourceFetch(t, c, b.Source, f.reply(1, 3), f.ids[2:])
				if r := c.Poll(); r.Progress != (p2p.NileFetchProgress{Requested: 2}) {
					t.Fatalf("B inherited data from the retired source: %+v", r)
				}
				bFetches++
				for _, block := range [][]byte{raw2, raw3} {
					if _, err := c.ReceiveWithKeepalive(b.Source, block); err != nil {
						t.Fatal(err)
					}
				}
				batch, err := c.TakeBatch(b.Source)
				if err != nil || batch == nil || batch.Source != b.Source || batch.Anchor != local.Head ||
					len(batch.Blocks) != 2 || batch.Blocks[0].ID != f.ids[2] || batch.Blocks[1].ID != f.ids[3] {
					t.Fatalf("B did not hand off one ordered batch from the trusted anchor: %+v, %v", batch, err)
				}
				handoffs++
				again, err := c.TakeBatch(b.Source)
				wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
				if again != nil {
					t.Fatal("B handoff repeated")
				}
			}
			if x.current.local != local || !maps.Equal(x.current.history, index) || !maps.Equal(x.current.bodies, bodies) {
				t.Fatal("reason code or new source changed local canonical state")
			}
			t.Logf("history %s: A buffered=%d→0 A original deadline=%s; B summary=1 fetches=%d handoffs=%d "+
				"anchor=%x; unchanged %s", stage, wantBytes, a.Deadline.UTC(), bFetches, handoffs, local.Head.ID, nileViewSummary(local))
		})
	}
}

func TestNileDepartureReasonDoesNotChangeBackoff(t *testing.T) {
	x := newSourceFixture(t, 2)
	c, f := x.coord, x.f
	a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
	early := f.now.Add(x.opts.Cooldown)
	wantNileDeparture(t, c, a, []byte{0x21, 0x08, 0x19}, p2p.NileSourceHello, 25, true, true)
	b := x.attach(t, x.choose(t, "fixture-B"), 29).Source
	f.now = f.now.Add(x.opts.Sync.Timeout / 2)
	wantNileDeparture(t, c, b, []byte{0x21}, p2p.NileSourceHello, 0, false, true)
	f.now = early.Add(-time.Nanosecond)
	if r := c.Poll(); r.Stage != p2p.NileSourceCooling || r.Choice != nil || !r.Until.Equal(early) {
		t.Fatalf("distinct peer reasons changed the ordinary backoff schedule: %+v", r)
	}
	f.now = early
	fresh := x.attach(t, x.choose(t, a.Peer), 42)
	wantNileKeepaliveRejected(t, c, a, []byte{0x21, 0x08, 0x19}, p2p.NileSyncWrongSource)
	wantNileSyncError(t, c.Disconnect(a), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	if r := c.Poll(); r.Stage != p2p.NileSourceHello || r.Source != fresh.Source ||
		!r.Until.Equal(fresh.Deadline) || r.Choice != nil {
		t.Fatalf("finite cooldown or new generation was disturbed: %+v", r)
	}
	t.Logf("reason 25 vs 0: ordinary finite cooldown, one fresh A at %s; old A callback ignored", early.UTC())
}

func TestNileDepartureLiveBeforeAdmission(t *testing.T) {
	x := newSourceFixture(t, 2)
	c := x.coord
	beginNileAnnouncements(t, x)
	a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
	attachNileAnnouncer(t, x, a)
	wantNileKeepaliveRejected(t, c, a, []byte{0x22, 0xc0}, p2p.NileSyncNoRequest)
	d := wantNileDeparture(t, c, a, []byte{0x21}, p2p.NileSourceHello, 0, false, true)
	wantNileDepartureCause(t, c.Poll(), *d)
	wantNileKeepaliveRejected(t, c, a, nileAnnouncerHello(t, 2), p2p.NileSyncWrongSource)
	fresh := p2p.NileSyncSource{Peer: a.Peer, Connection: 29}
	attachNileAnnouncer(t, x, fresh)
	admitNileKeepaliveAnnouncer(t, x, fresh)
	wantNileKeepalivePong(t, c, fresh)
	if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncements || r.Progress.Requested != 0 {
		t.Fatalf("departure prior to HELLO either admitted the old peer or started work: %+v", r)
	}
}

func TestNileDepartureBackupCannotLeaveEvidenceForReplacement(t *testing.T) {
	x := newNileAnnouncementRetryFixture(t)
	c := x.coord
	x.announceBackup(t)
	before := c.Poll()
	wire := []byte{0x21, 0x08, 0x08}
	d := wantNileDeparture(t, c, x.b, wire, p2p.NileSourceAnnouncements, 8, true, true)
	after := c.Poll()
	wantNileDepartureCause(t, after, *d)
	if after.Stage != p2p.NileSourceBlocks || after.Source != x.a ||
		!after.Until.Equal(before.Until) || after.Progress != before.Progress {
		t.Fatalf("a backup's departure disturbed the active request: %+v -> %+v", before, after)
	}
	replacement := p2p.NileSyncSource{Peer: x.b.Peer, Connection: 39}
	attachNileAnnouncer(t, x.sourceFixture, replacement)
	admitNileKeepaliveAnnouncer(t, x.sourceFixture, replacement)
	x.f.now = x.first.Deadline
	wantNileKeepaliveRejected(t, c, x.a, wire, p2p.NileSyncTimedOut)
	if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncements || r.Last.Kind != p2p.NileStopSourceTimeout ||
		r.Last.Source != x.a || r.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("deadline was relabeled as departure or revived B's old offer: %+v", r)
	}
	wantNileAnnouncementNoRetry(t, c, p2p.NileAnnouncementRetryNoEvidence, p2p.NileWaitForFreshAnnouncement)
	wantNileKeepaliveRejected(t, c, x.b, wire, p2p.NileSyncWrongSource)
	output, err := c.ReceiveWithKeepalive(replacement, x.packet)
	if err != nil || output.Fetch == nil || output.Pong != nil || output.Departure != nil ||
		output.Fetch.Source != replacement || !slices.Equal(decodeNileFetchRequest(t, output.Fetch.Message), x.f.ids[3:]) {
		t.Fatalf("a separately admitted generation with a real new announcement could not fetch: %+v, %v", output, err)
	}
	t.Log("B departed while A awaited #3: A deadline still exact; backup requests=0 until a fresh matching B generation announced")
}

func TestNileDepartureAtHistoryDeadlineKeepsTimeout(t *testing.T) {
	x := newSourceFixture(t, 1)
	c := x.coord
	a := x.attach(t, x.choose(t, "fixture-A"), 17)
	if r, err := c.ReceiveWithKeepalive(a.Source, sourcePeerHello(t).Message); err != nil || r.Summary == nil {
		t.Fatalf("history did not establish its deadline: %+v, %v", r, err)
	}
	x.f.now = a.Deadline
	wantNileKeepaliveRejected(t, c, a.Source, []byte{0x21, 0x08, 0x08}, p2p.NileSyncTimedOut)
	r := c.Poll()
	if r.Last.Kind != p2p.NileStopSourceTimeout || r.Last.Source != a.Source || r.Last.Stage != p2p.NileSourceInventory ||
		r.Choice == nil || r.Choice.Peer != "fixture-B" {
		t.Fatalf("late departure won over the historical request deadline: %+v", r)
	}
	t.Logf("history notice at %s did not emit a departure; original timeout with B selection remained", a.Deadline.UTC())
}

func TestNileDepartureCannotSettleHandedCandidate(t *testing.T) {
	for _, mode := range []string{"report_after_departure", "original_deadline"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileAnnouncementRetryFixture(t)
			c, local := x.coord, x.current.local
			h := handoffNileConsumerFixture(t, x, false)
			consumer := c.Poll()
			wire := []byte{0x21, 0x08, 0x08}
			wantNileDeparture(t, c, x.a, wire, p2p.NileSourceConsumer, 8, true, true)
			wantNileKeepaliveRejected(t, c, x.a, wire, p2p.NileSyncWrongSource)
			wantNileSyncError(t, c.Disconnect(x.a), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if r := c.Poll(); r != consumer || !r.Until.Equal(h.ResultDue) ||
				r.Progress != (p2p.NileFetchProgress{AwaitingConsumer: true}) {
				t.Fatalf("departure changed local consumer state or deadline: %+v", r)
			}
			wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			again, err := c.TakeBatch(x.a)
			wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if again != nil {
				t.Fatal("the departed source received a second handoff")
			}
			var result p2p.NileAnnouncementResolution
			if mode == "report_after_departure" {
				result, err = c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedUnknown)
			} else {
				x.f.now = h.ResultDue
				wantNileKeepaliveRejected(t, c, x.b, wire, p2p.NileSyncTimedOut)
				if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncementReview || r.Last.Kind != p2p.NileStopConsumer {
					t.Fatalf("late backup departure changed the consumer timeout: %+v", r)
				}
				result, err = c.RecheckAnnouncementResult()
			}
			if err != nil || result.Status != p2p.NileAnnouncementUncertain || result.Local != local ||
				x.current.local != local {
				t.Fatalf("departure was accepted as evidence of execution or non-submission: %+v, %v", result, err)
			}
			wantNileConsumerBlocked(t, c)
			t.Logf("P12 %s: requests=1 handoffs=1 after_departure_retries=0 pending_bytes=0 original due=%s; unchanged %s",
				mode, h.ResultDue.UTC(), nileViewSummary(local))
		})
	}
}

func TestNileDepartureDoesNotRenewAnObsoleteView(t *testing.T) {
	x := newNileAnnouncementRetryFixture(t)
	x.announceBackup(t)
	local := x.current.local
	x.current.current++
	wantNileDeparture(t, x.coord, x.a, []byte{0x21}, p2p.NileSourceBlocks, 0, false, true)
	next, err := x.coord.TakeAnnouncementRetry()
	wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
	if r := x.coord.Poll(); next != nil || r.Stage != p2p.NileSourcePaused || r.Last.Kind != p2p.NileStopLocal ||
		r.Progress != (p2p.NileFetchProgress{}) || x.current.local != local {
		t.Fatalf("departure resurrected a stale local view or issued a retry: %+v, %+v", next, r)
	}
}
