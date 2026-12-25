package p2p_test

import (
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func startNileIdleRecheck(t *testing.T, x *sourceFixture, wait time.Duration) time.Time {
	t.Helper()
	due := x.f.now.Add(wait)
	if err := x.coord.StartAnnouncementsWithIdleRecheck(wait); err != nil {
		t.Fatal(err)
	}
	if r := x.coord.Poll(); r.Stage != p2p.NileSourceAnnouncements || r.Choice != nil || !r.Until.Equal(due) {
		t.Fatalf("opt-in did not report the first check time: %+v", r)
	}
	return due
}

func wantNileIdleRecheck(t *testing.T, r p2p.NileSourceReport, local p2p.NileChainSnapshot,
	due time.Time, reason p2p.NileAnnouncementIdleReason) p2p.NileAnnouncementIdleRecheck {
	t.Helper()
	var check p2p.NileAnnouncementIdleRecheck
	if r.Stage != p2p.NileSourcePaused || r.Last.Kind != p2p.NileStopAnnouncementIdleRecheck ||
		r.Last.Stage != p2p.NileSourceAnnouncements || r.Last.Source != (p2p.NileSyncSource{}) ||
		r.Choice != nil || !r.Until.IsZero() || r.Progress != (p2p.NileFetchProgress{}) ||
		!errors.As(r.Last.Err, &check) || check.Reason != reason || check.Local != local ||
		!check.CheckAt.Equal(due) || !check.ObservedAt.Equal(due) || check.Next != p2p.NileVerifyAncestor {
		t.Fatalf("expected a local, bounded recheck without peer attribution, got %+v diagnostic=%+v", r, check)
	}
	return check
}

func TestNileIdleRecheckNoSuccessor(t *testing.T) {
	for _, tc := range []struct {
		mode              string
		fact              p2p.NileAnnouncementIdleReason
		admitted, waiting int
	}{
		{"quiet", p2p.NileIdleNoSuccessor, 1, 0},
		{"pings", p2p.NileIdlePingOnly, 1, 0},
		{"left", p2p.NileIdleAllRetired, 0, 0},
		{"never_attached", p2p.NileIdleNeverAttached, 0, 0},
		{"awaiting_hello", p2p.NileIdleWaitingHello, 0, 1},
		{"hello_times_out_first", p2p.NileIdleAllRetired, 0, 0},
		{"old_inventory", p2p.NileIdleNoSuccessor, 1, 0},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c := x.coord
			local, index, bodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
			started, wait := x.f.now, 4*x.opts.Sync.Timeout
			due := startNileIdleRecheck(t, x, wait)
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
			pongs := 0
			switch tc.mode {
			case "never_attached":
			case "awaiting_hello":
				x.f.now = due.Add(-x.opts.Sync.Timeout / 2)
				attachNileAnnouncer(t, x, a)
			case "hello_times_out_first":
				hello := attachNileAnnouncer(t, x, a)
				if r := c.Poll(); !r.Until.Equal(hello.Deadline) {
					t.Fatalf("idle observation hid the existing HELLO deadline: %+v", r)
				}
				x.f.now = hello.Deadline
				if r := c.Poll(); r.Last.Kind != p2p.NileStopSourceTimeout || r.Last.Source != a ||
					r.Stage != p2p.NileSourceAnnouncements || !r.Until.Equal(due) {
					t.Fatalf("existing HELLO timeout was preempted or moved the recheck: %+v", r)
				}
			default:
				attachNileAnnouncer(t, x, a)
				admitNileKeepaliveAnnouncer(t, x, a)
				switch tc.mode {
				case "pings":
					for _, tick := range []time.Time{started.Add(time.Second), due.Add(-time.Nanosecond)} {
						x.f.now = tick
						wantNileKeepalivePong(t, c, a)
						pongs++
					}
				case "old_inventory":
					for _, tick := range []time.Time{started.Add(time.Second), due.Add(-time.Nanosecond)} {
						x.f.now = tick
						msg := nileAnnouncementWire(1, x.f.ids[2][:], x.f.ids[1][:])
						if r, err := c.ReceiveWithKeepalive(a, msg); err != nil || r != (p2p.NileSessionMessages{}) {
							t.Fatalf("old canonical inventory emitted work: %+v, %v", r, err)
						}
					}
				case "left":
					x.f.now = started.Add(wait / 2)
					wantNileDeparture(t, c, a, []byte{0x21, 0x08, 0x08}, p2p.NileSourceAnnouncements, 8, true, true)
				}
			}
			x.f.now = due.Add(-time.Nanosecond)
			if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncements || r.Choice != nil || !r.Until.Equal(due) ||
				r.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("deadline early or postponed before cutoff: %+v", r)
			}
			x.f.now = due
			outcome := c.Poll()
			d := wantNileIdleRecheck(t, outcome, local, due, tc.fact)
			if d.Admitted != tc.admitted || d.AwaitingHello != tc.waiting || !d.StartedAt.Equal(started) ||
				d.PingSeen != (tc.mode == "pings") || d.OldInventorySeen != (tc.mode == "old_inventory") {
				t.Fatalf("wrong observation facts: %+v", d)
			}
			for i := 0; i < 3; i++ {
				if r := c.Poll(); r != outcome {
					t.Fatalf("repeated Poll launched work or emitted another transition: %+v", r)
				}
			}
			if x.current.local != local || !maps.Equal(x.current.history, index) ||
				!maps.Equal(x.current.bodies, bodies) || x.acquired != 1 {
				t.Fatal("idle timing changed the view or opened a new one without caller action")
			}
			t.Logf("mode=%s fact=%s admitted=%d pending_hello=%d pongs=%d old_inventory=%t requests=0 bytes=0 handoffs=0 "+
				"recheck=1 due=%s next=%s unchanged %s", tc.mode, d.Reason, d.Admitted, d.AwaitingHello, pongs,
				d.OldInventorySeen, due.UTC(), d.Next, nileViewSummary(local))
		})
	}
}

func TestNileIdleRecheckIsOptInAndRejectsLateSuccessor(t *testing.T) {
	x := newSourceFixture(t, 2)
	c := x.coord
	for _, bad := range []time.Duration{0, -time.Nanosecond} {
		wantNileSyncError(t, c.StartAnnouncementsWithIdleRecheck(bad), p2p.NileSyncInvalidPolicy, p2p.NileInspectLocalView)
	}
	beginNileAnnouncements(t, x)
	x.f.now = x.f.now.Add(time.Hour)
	if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncements || !r.Until.IsZero() {
		t.Fatalf("legacy caller implicitly opted in: %+v", r)
	}
	c.StopAnnouncements()
	due := startNileIdleRecheck(t, x, x.opts.Sync.Timeout)
	a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
	attachNileAnnouncer(t, x, a)
	admitNileKeepaliveAnnouncer(t, x, a)
	wantNileSyncError(t, c.StartAnnouncementsWithIdleRecheck(2*time.Hour), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	x.f.now = due
	wire := nileAnnouncementWire(1, x.f.ids[3][:])
	wantNileKeepaliveRejected(t, c, a, wire, p2p.NileAnnouncementIdleDue)
	wantNileKeepaliveRejected(t, c, a, []byte{0x22, 0xc0}, p2p.NileAnnouncementIdleDue)
	late, err := c.AttachAnnouncer(p2p.NileSyncSource{Peer: "fixture-B", Connection: 29},
		localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileAnnouncementIdleDue, p2p.NileIgnoreSyncMessage)
	if late != nil {
		t.Fatal("a new connection was attached after the window cutoff")
	}
	wantNileIdleRecheck(t, c.Poll(), x.current.local, due, p2p.NileIdleNoSuccessor)
	wantNileKeepaliveRejected(t, c, a, wire, p2p.NileSyncWrongSource)
	t.Log("legacy timer off; cutoff successor/ping/HELLO yielded no wire work; exactly one local recheck")
}

func TestNileIdleRecheckResumesFromCheckedHistory(t *testing.T) {
	x := newSourceFixture(t, 2)
	c, f := x.coord, x.f
	local, index, bodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
	due := startNileIdleRecheck(t, x, x.opts.Sync.Timeout)
	old := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
	attachNileAnnouncer(t, x, old)
	admitNileKeepaliveAnnouncer(t, x, old)
	f.now = due
	wantNileIdleRecheck(t, c.Poll(), local, due, p2p.NileIdleNoSuccessor)

	c.Resume()
	ticket := x.choose(t, old.Peer) // no penalty or cooldown for the silent announcer
	hello, err := c.Attach(ticket, old, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
	if hello != nil {
		t.Fatal("idle recheck reused the old live connection")
	}
	a := x.attach(t, ticket, 39)
	requireLocalHelloWire(t, a.Message, localHelloFixtureEndpoint(), f.ids, 0, 1, 2)
	wantNileKeepaliveRejected(t, c, old, nileAnnouncementWire(1, f.ids[3][:]), p2p.NileSyncWrongSource)
	same, err := c.ReceiveWithKeepalive(a.Source, nileAnnouncerHello(t, 2))
	wantNileViewError(t, err, p2p.NilePeerNotAhead, p2p.NileSelectAnotherPeer)
	if same != (p2p.NileSessionMessages{}) {
		t.Fatalf("a same-height peer was taken as progress or a download source: %+v", same)
	}
	replacement := c.Poll()
	if replacement.Choice == nil || replacement.Choice.Peer != "fixture-B" ||
		replacement.Last.Kind != p2p.NileStopSourceUnsuitable || replacement.Last.Source != a.Source {
		t.Fatalf("existing admission did not choose a fresh alternative after no evidence: %+v", replacement)
	}
	b := x.attach(t, *replacement.Choice, 56)
	next, err := c.ReceiveWithKeepalive(b.Source, sourcePeerHello(t).Message)
	if err != nil || next.Summary == nil || next.Pong != nil || next.Fetch != nil ||
		next.Summary.Source != b.Source || next.Summary.ViewRevision != local.Revision ||
		!slices.Equal(decodeNileSummary(t, next.Summary.Message), []p2p.NileChainPoint{local.Solid, local.Head}) {
		t.Fatalf("ahead peer did not get real summary bytes from the trusted view: %+v, %v", next, err)
	}
	r, err := c.ReceiveWithKeepalive(b.Source, f.reply(1, 3))
	if err != nil || r.Fetch == nil || r.Summary != nil || r.Pong != nil ||
		r.Fetch.Source != b.Source || !slices.Equal(decodeNileFetchRequest(t, r.Fetch.Message), f.ids[2:]) {
		t.Fatalf("history did not request the checked IDs and order: %+v, %v", r, err)
	}
	blocks := nileFetchFixtureBlocks(t)
	raw2, raw3 := nileFetchWireBlock(t, blocks[2]), nileFetchWireBlock(t, blocks[3])
	if out, err := c.ReceiveWithKeepalive(b.Source, raw3); out != (p2p.NileSessionMessages{}) || err != nil {
		t.Fatalf("failed to buffer the later block: %+v, %v", out, err)
	}
	incomplete, err := c.TakeBatch(b.Source)
	wantNileSyncError(t, err, p2p.NileFetchIncomplete, p2p.NileWaitForBlocks)
	if incomplete != nil || c.Poll().Progress.BufferedBytes != len(raw3) {
		t.Fatal("receiving the successor out of order bypassed its parent")
	}
	if _, err := c.ReceiveWithKeepalive(b.Source, raw2); err != nil {
		t.Fatal(err)
	}
	peak := c.Poll().Progress.BufferedBytes
	batch, err := c.TakeBatch(b.Source)
	if err != nil || batch == nil || batch.Anchor != local.Solid || batch.Source != b.Source ||
		len(batch.Blocks) != 2 || batch.Blocks[0].ID != f.ids[2] || batch.Blocks[1].ID != f.ids[3] {
		t.Fatalf("historical recovery did not hand off one ordered batch: %+v, %v", batch, err)
	}
	again, err := c.TakeBatch(b.Source)
	wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	if again != nil || peak != len(raw2)+len(raw3) || c.Poll().Progress.BufferedBytes != 0 ||
		x.current.local != local || !maps.Equal(x.current.history, index) || !maps.Equal(x.current.bodies, bodies) {
		t.Fatal("history consumed a duplicate or changed trusted chain state")
	}
	t.Logf("idle recovery: local requests=0; A same-height summaries=0 fetches=0; "+
		"B summary=%x fetch=%x, summaries=1 fetches=1 handoffs=1 order=#2/#3 peak=%d→0 "+
		"canonical anchor=%x; unchanged %s", next.Summary.Message, r.Fetch.Message,
		peak, batch.Anchor.ID, nileViewSummary(local))
}

func TestNileIdleRecheckKeepsHistoryBackoffAndSolidChecks(t *testing.T) {
	for _, badSolid := range []bool{false, true} {
		mode := map[bool]string{false: "same_height", true: "solid_conflict"}[badSolid]
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c, err := p2p.NewNileSourceCoordinator([]string{"fixture-A"}, x.opts,
				func() time.Time { return x.f.now },
				func() (p2p.NileHelloChainView, error) {
					x.acquired++
					return x.current, nil
				})
			if err != nil {
				t.Fatal(err)
			}
			x.coord = c
			due := startNileIdleRecheck(t, x, x.opts.Sync.Timeout)
			x.f.now = due
			wantNileIdleRecheck(t, c.Poll(), x.current.local, due, p2p.NileIdleNeverAttached)
			c.Resume()
			a := x.attach(t, x.choose(t, "fixture-A"), 17)
			msg := nileAnnouncerHello(t, 2)
			reason := p2p.NilePeerNotAhead
			if badSolid {
				var h core.HelloMessage
				if err := proto.Unmarshal(msg[1:], &h); err != nil {
					t.Fatal(err)
				}
				h.SolidBlockId.Hash[31] ^= 1
				msg = helloBytes(t, &h)
				reason = p2p.NileSolidConflict
			}
			out, err := c.ReceiveWithKeepalive(a.Source, msg)
			wantNileViewError(t, err, reason, p2p.NileSelectAnotherPeer)
			if out != (p2p.NileSessionMessages{}) {
				t.Fatalf("idle recovery bypassed the ordinary history validation: %+v", out)
			}
			next := x.f.now.Add(x.opts.Cooldown)
			x.f.now = next.Add(-time.Nanosecond)
			for i := 0; i < 3; i++ {
				if r := c.Poll(); r.Stage != p2p.NileSourceCooling || r.Choice != nil || !r.Until.Equal(next) ||
					r.Progress != (p2p.NileFetchProgress{}) {
					t.Fatalf("busy loop or history bypass while cooling: %+v", r)
				}
			}
			x.f.now = next
			x.choose(t, a.Source.Peer)
			t.Logf("%s: recheck=1 summary=0 fetches=0 handoffs=0 cooling until %s; equality allowed one new choice",
				mode, next.UTC())
		})
	}
}

func TestNileIdleRecheckYieldsToInFlightWork(t *testing.T) {
	for _, mode := range []string{"saved_backup", "ready_candidate_then_unknown"} {
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c, f := x.coord, x.f
			local, index, bodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
			due := startNileIdleRecheck(t, x, x.opts.Sync.Timeout/2)
			a, b := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}, p2p.NileSyncSource{Peer: "fixture-B", Connection: 29}
			for _, src := range []p2p.NileSyncSource{a, b} {
				attachNileAnnouncer(t, x, src)
				admitNileKeepaliveAnnouncer(t, x, src)
			}
			f.now = due.Add(-time.Nanosecond)
			packet := nileAnnouncementWire(1, f.ids[3][:])
			first := fetchNileAnnouncement(t, x, a, packet, f.ids[3])
			if !first.Deadline.After(due) || !c.Poll().Until.Equal(first.Deadline) {
				t.Fatalf("timely request inherited the idle deadline: %+v", first)
			}
			raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
			switch mode {
			case "saved_backup":
				if r, err := c.ReceiveWithKeepalive(b, packet); r != (p2p.NileSessionMessages{}) || err != nil {
					t.Fatalf("same pending block should only save a B offer: %+v, %v", r, err)
				}
				f.now = due
				if r := c.Poll(); r.Stage != p2p.NileSourceBlocks || r.Source != a ||
					r.Progress.Requested != 1 || !r.Until.Equal(first.Deadline) {
					t.Fatalf("watchdog preempted the active live fetch: %+v", r)
				}
				f.now = first.Deadline
				cutoff := first.Deadline.Add(x.opts.Sync.Timeout)
				if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncementRetry || r.Source != b ||
					r.Last.Kind != p2p.NileStopSourceTimeout || r.Last.Source != a || !r.Until.Equal(cutoff) {
					t.Fatalf("idle observation overrode P11's real timeout and saved backup: %+v", r)
				}
				req, err := c.TakeAnnouncementRetry()
				if err != nil || req == nil || req.Source != b ||
					!slices.Equal(decodeNileFetchRequest(t, req.Message), f.ids[3:]) || !req.Deadline.Equal(cutoff) {
					t.Fatalf("backup did not reuse its independent request deadline and saved ID: %+v, %v", req, err)
				}
				if _, err := c.ReceiveWithKeepalive(b, raw); err != nil {
					t.Fatal(err)
				}
				requireAnnouncedHandoff(t, x, b, raw)
				t.Logf("P11 preserved: idle cutoff=%s/request due=%s; requests=2 handoffs=1 idle_rechecks=0",
					due.UTC(), first.Deadline.UTC())
			case "ready_candidate_then_unknown":
				if _, err := c.ReceiveWithKeepalive(a, raw); err != nil {
					t.Fatal(err)
				}
				f.now = due
				if r := c.Poll(); r.Stage != p2p.NileSourceBatch || r.Source != a ||
					r.Progress.BufferedBytes != len(raw) || !r.Until.Equal(first.Deadline) {
					t.Fatalf("watchdog discarded a completed candidate: %+v", r)
				}
				h, err := c.TakeAnnouncedCandidate(a)
				if err != nil || h == nil || h.Batch == nil || len(h.Batch.Blocks) != 1 ||
					h.Batch.Blocks[0].ID != f.ids[3] || !h.ResultDue.Equal(f.now.Add(x.opts.Sync.Timeout)) {
					t.Fatalf("handoff did not preserve its own slot and deadline: %+v, %v", h, err)
				}
				out, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedUnknown)
				if err != nil || out.Status != p2p.NileAnnouncementUncertain {
					t.Fatalf("unexpected local consumer outcome: %+v, %v", out, err)
				}
				f.now = h.ResultDue.Add(time.Hour)
				if r := c.Poll(); r.Stage != p2p.NileSourceAnnouncementReview ||
					r.Last.Kind != p2p.NileStopConsumer || r.Choice != nil || r.Progress != (p2p.NileFetchProgress{}) {
					t.Fatalf("idle recheck bypassed the P12 decision: %+v", r)
				}
				wantNileConsumerBlocked(t, c)
				t.Logf("P12 preserved: requests=1 handoffs=1 buffered=%d→0 unknown held, idle_rechecks=0",
					len(raw))
			}
			if x.current.local != local || !maps.Equal(x.current.history, index) || !maps.Equal(x.current.bodies, bodies) ||
				c.Poll().Progress.BufferedBytes != 0 {
				t.Fatal("no-progress policy changed the view or retained a transferred candidate")
			}
		})
	}
}

func TestNileIdleRecheckDoesNotReplaceLocalOrExplicitFailure(t *testing.T) {
	for _, mode := range []string{"stale_view_at_cutoff", "explicit_conflict"} {
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c, f := x.coord, x.f
			local := x.current.local
			due := startNileIdleRecheck(t, x, x.opts.Sync.Timeout)
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
			attachNileAnnouncer(t, x, a)
			admitNileKeepaliveAnnouncer(t, x, a)
			var want p2p.NileSourceStop
			switch mode {
			case "stale_view_at_cutoff":
				x.current.current++
				want = p2p.NileStopLocal
			case "explicit_conflict":
				f.now = due.Add(-time.Nanosecond)
				alternate := f.ids[2]
				alternate[31] ^= 1
				out, err := c.ReceiveWithKeepalive(a, nileAnnouncementWire(1, alternate[:]))
				if err != nil || out.History == nil || out.History.Reason != p2p.NileAnnouncementConflict ||
					out.History.Announced.ID != alternate || out.History.LocalHead != local.Head ||
					out.Fetch != nil || out.Summary != nil {
					t.Fatalf("idle observation ignored explicit evidence of conflicting IDs: %+v, %v", out, err)
				}
				want = p2p.NileStopAnnouncementHistory
			}
			f.now = due
			if r := c.Poll(); r.Stage != p2p.NileSourcePaused || r.Last.Kind != want ||
				r.Progress != (p2p.NileFetchProgress{}) || r.Choice != nil || x.current.local != local {
				t.Fatalf("watchdog bypassed the primary decision: %+v", r)
			}
			t.Logf("%s preserved: result=%s idle_rechecks=0 requests=0 handoffs=0 unchanged %s",
				mode, want, nileViewSummary(local))
		})
	}
}
