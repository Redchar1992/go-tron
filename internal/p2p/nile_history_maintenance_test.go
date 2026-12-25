package p2p_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func pauseNileHistoryForMaintenance(t *testing.T, x *nileHistoryAlternateFixture,
	stage p2p.NileSourceStage, source p2p.NileSyncSource) p2p.NileSourceObservation {
	t.Helper()
	c := x.coord
	prior, calls := c.Observe(), x.calls
	if err := c.PauseForMaintenance(); err != nil {
		t.Fatal(err)
	}
	paused := c.Observe()
	if err := c.PauseForMaintenance(); err != nil || c.Observe() != paused || x.calls != calls {
		t.Fatalf("repeated maintenance pause changed state or consulted clock/view: %+v, %v, calls=%+v", c.Observe(), err, x.calls)
	}
	want := p2p.NileSourceObservation{Stage: p2p.NileSourcePaused,
		Last:         p2p.NileObservedSourceOutcome{Kind: p2p.NileStopMaintenance, Source: source, Stage: stage},
		RetryRecords: prior.RetryRecords, EarliestRecordedRetry: prior.EarliestRecordedRetry}
	if paused != want {
		t.Fatalf("pause did not release only the old exchange and preserve retry records: got %+v, want %+v", paused, want)
	}
	return paused
}

func wantNileMaintenanceHeld(t *testing.T, x *nileHistoryAlternateFixture, paused p2p.NileSourceObservation) {
	t.Helper()
	c := x.coord
	calls := x.calls
	for range 3 {
		p := c.Poll()
		if p.Stage != p2p.NileSourcePaused || p.Choice != nil || p.Peer != "" || p.Source != (p2p.NileSyncSource{}) ||
			!p.Until.IsZero() || p.Progress != (p2p.NileFetchProgress{}) || p.Last.Kind != paused.Last.Kind ||
			p.Last.Source != paused.Last.Source || p.Last.Stage != paused.Last.Stage || p.Last.Err != nil {
			t.Fatalf("maintenance Poll handed out work or changed the stop: %+v", p)
		}
	}
	calls.clock = x.calls.clock // Poll, unlike the maintenance action, may consult the clock.
	if obs := c.Observe(); obs != paused || x.calls != calls {
		t.Fatalf("paused polls changed observation or consulted the local view: %+v, calls=%+v", obs, x.calls)
	}
}

func TestNileMaintenanceRevokesUnusedSelection(t *testing.T) {
	for _, mode := range []string{"not_dispatched", "waiting_before_cutoff", "waiting_at_cutoff"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileHistoryAlternateFixture(t)
			c := x.coord
			assertNileTransitionViewUnchanged(t, x.current)
			old := p2p.NileSourceReport{}
			stage, source := p2p.NileSourceUnscheduled, p2p.NileSyncSource{}
			if mode != "not_dispatched" {
				old = c.Poll()
				if old.Stage != p2p.NileSourceConnecting || old.Choice == nil || old.Choice.Peer != "fixture-A" {
					t.Fatalf("no initial unused selection: %+v", old)
				}
				stage, source.Peer = old.Stage, old.Peer
				if mode == "waiting_at_cutoff" {
					x.f.now = old.Until // maintenance, not the deadline driver, runs first
				}
			}
			paused := pauseNileHistoryForMaintenance(t, x, stage, source)
			wantNileMaintenanceHeld(t, x, paused)
			x.f.now = x.f.now.Add(x.opts.Sync.Timeout + x.opts.Cooldown)
			calls := x.calls
			wantNileSyncError(t, c.StartAnnouncements(), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			wantNileSyncError(t, c.StartAnnouncementsWithIdleRecheck(time.Second), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			wantNileSyncError(t, c.ResumeHistoryWithAlternate(), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			if old.Choice != nil {
				wantNileSyncError(t, c.ReportConnectionResult(*old.Choice, p2p.NileConnectionResult{Peer: old.Peer,
					Kind: p2p.NileConnectionSourceFailed}), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
				hello, err := c.Attach(*old.Choice, p2p.NileSyncSource{Peer: old.Peer, Connection: 17}, localHelloFixtureEndpoint(), localHelloStartMillis)
				wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
				if hello != nil {
					t.Fatal("revoked selection yielded a local HELLO")
				}
			}
			if x.calls != calls || c.Observe() != paused {
				t.Fatal("late selection or an alternate mode had side effects during pause")
			}
			wantNileMaintenanceHeld(t, x, paused)
			calls = x.calls
			c.Resume()
			if c.Observe().Stage != p2p.NileSourceUnscheduled || x.calls != calls {
				t.Fatal("Resume should allow, not issue, the next selection")
			}
			fresh := x.choose(t, "fixture-A")
			if old.Choice != nil {
				wantNileSyncError(t, c.ReportConnectionResult(*old.Choice, p2p.NileConnectionResult{Peer: fresh.Peer,
					Kind: p2p.NileConnectionCancelled}), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			}
			h := x.attach(t, fresh, 29)
			x.summary(h.Source)
			t.Logf("%s: %s -> %s beyond cutoff; retry=0 during_pause_choices=0 held_view_reads=0; one fresh HELLO generation=%d rev=%d",
				mode, stage, paused.Stage, h.Source.Connection, h.ViewRevision)
		})
	}
}

func TestNileMaintenancePreservesCooldown(t *testing.T) {
	for _, mode := range []string{"resume_before_retry", "resume_after_both_retries"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileHistoryAlternateFixture(t)
			c := x.coord
			assertNileTransitionViewUnchanged(t, x.current)
			firstRetry := x.f.now.Add(x.opts.Cooldown)
			for _, peer := range []string{"fixture-A", "fixture-B"} {
				ch := x.choose(t, peer)
				if err := c.ReportConnectionResult(ch, p2p.NileConnectionResult{Peer: peer, Kind: p2p.NileConnectionSourceFailed}); err != nil {
					t.Fatal(err)
				}
				x.f.now = x.f.now.Add(time.Second)
			}
			p := c.Poll()
			if p.Stage != p2p.NileSourceCooling || !p.Until.Equal(firstRetry) || p.Choice != nil {
				t.Fatalf("expected both source cooldowns: %+v", p)
			}
			paused := pauseNileHistoryForMaintenance(t, x, p2p.NileSourceUnscheduled, p2p.NileSyncSource{})
			x.f.now = firstRetry.Add(-time.Nanosecond)
			wantNileMaintenanceHeld(t, x, paused)
			if mode == "resume_before_retry" {
				c.Resume()
				p = c.Poll()
				if p.Stage != p2p.NileSourceCooling || p.Choice != nil || !p.Until.Equal(firstRetry) {
					t.Fatalf("resume before expiry lost the original cooldown: %+v", p)
				}
				x.f.now = firstRetry
			} else {
				x.f.now = firstRetry
				wantNileMaintenanceHeld(t, x, paused)
				x.f.now = firstRetry.Add(time.Hour)
				wantNileMaintenanceHeld(t, x, paused)
				c.Resume()
			}
			x.choose(t, "fixture-A")
			if after := c.Observe(); after.RetryRecords != 2 || !after.EarliestRecordedRetry.Equal(firstRetry) || x.calls.acquire != 0 {
				t.Fatalf("maintenance rewrote cooldown timestamps or used a view: %+v", after)
			}
			t.Logf("%s: retry_records=%d first_retry=%s unchanged; during_pause_choices=0 after_resume=A once", mode,
				paused.RetryRecords, firstRetry.UTC().Format(time.RFC3339Nano))
		})
	}
}

func TestNileMaintenanceReleasesUnhandedBodies(t *testing.T) {
	for _, received := range []int{1, 2} {
		stage := p2p.NileSourceBlocks
		if received == 2 {
			stage = p2p.NileSourceBatch
		}
		t.Run(string(stage), func(t *testing.T) {
			x := newNileHistoryAlternateFixture(t)
			c, f := x.coord, x.f
			x.current = freshNileHistoryGuardView(x.sourceFixture, 41, 0, 1, 1)
			local := x.current.local
			assertNileTransitionViewUnchanged(t, x.current)
			a := x.attachSource("fixture-A", 17)
			peer := sourcePeerHello(t).Message
			out, err := c.ReceiveWithKeepalive(a, peer)
			if err != nil || out.Summary == nil || out.Fetch != nil ||
				!slices.Equal(decodeNileSummary(t, out.Summary.Message), []p2p.NileChainPoint{local.Head}) {
				t.Fatalf("expected a fresh summary anchored at #1: %+v, %v", out, err)
			}
			reply := f.reply(1, 3)
			req := requireSourceFetch(t, c, a, reply, f.ids[2:4])
			blocks := nileFetchFixtureBlocks(t)
			wire := [][]byte{nileFetchWireBlock(t, blocks[2]), nileFetchWireBlock(t, blocks[3])}
			buffered := 0
			for _, msg := range wire[:received] {
				if out, err := c.ReceiveWithKeepalive(a, msg); err != nil || out != (p2p.NileSessionMessages{}) {
					t.Fatalf("did not buffer requested body: %+v, %v", out, err)
				}
				buffered += len(msg)
			}
			if before := c.Observe(); before.Stage != stage || before.Anchor != local.Head || before.ViewRevision != local.Revision ||
				before.Progress != (p2p.NileFetchProgress{Requested: 2, Received: received, BufferedBytes: buffered}) {
				t.Fatalf("unexpected buffer state: %+v", before)
			}
			if received == 2 {
				f.now = req.Deadline // before Take or Poll gets to drive that deadline
			}
			paused := pauseNileHistoryForMaintenance(t, x, stage, a)
			f.now = req.Deadline.Add(time.Hour)
			for _, msg := range [][]byte{peer, reply, wire[1], {0x22, 0xc0}} {
				wantNileKeepaliveRejected(t, c, a, msg, p2p.NileSyncWrongSource)
			}
			wantNileSyncError(t, c.Disconnect(a), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			wantNileSyncError(t, c.Cancel(a), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			old, err := c.TakeGuardedHistoryBatch(a)
			wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if _, ok := c.GuardedHistoryStatus(); ok || old != nil || x.current.local != local {
				t.Fatal("maintenance handed off a body or changed the observed chain")
			}
			wantNileMaintenanceHeld(t, x, paused)
			c.Resume()
			choice := x.choose(t, a.Peer)
			stale, err := c.Attach(choice, a, localHelloFixtureEndpoint(), localHelloStartMillis)
			wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
			if stale != nil {
				t.Fatal("maintenance reset the connection generation")
			}
			h := x.attach(t, choice, 29)
			requireLocalHelloWire(t, h.Message, localHelloFixtureEndpoint(), f.ids, 0, 1, 1)
			wantNileKeepaliveRejected(t, c, a, reply, p2p.NileSyncWrongSource)
			bufferNileHistoryGuardFixture(t, x.sourceFixture, h.Source, 1, 3)
			taken := takeNileGuardedHistoryFixture(t, x.sourceFixture, h.Source, 2, 3)
			again, err := c.TakeGuardedHistoryBatch(h.Source)
			wantNileSyncError(t, err, p2p.NileHistoryGuardPending, p2p.NileIgnoreSyncMessage)
			r, err := c.ReportGuardedHistoryResult(taken.Receipt, p2p.NileHistoryReportedCommitted)
			if again != nil || err != nil || r.Status != p2p.NileHistoryNeedsRecheck || r.Matched != 0 ||
				r.Local != local || x.current.local != local || c.Observe().Progress.BufferedBytes != 0 {
				t.Fatalf("handoff advanced before independent evidence or was handed out twice: %+v, %v", r, err)
			}
			x.current = freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 3)
			assertNileTransitionViewUnchanged(t, x.current)
			r, err = c.RecheckGuardedHistoryResult()
			if err != nil || !r.ViewChecked || r.Status != p2p.NileHistoryIncluded || r.Local != x.current.local || r.Matched != 2 {
				t.Fatalf("fresh independent #2..#3 evidence did not verify: %+v, %v", r, err)
			}
			t.Logf("anchor=1/%x rev=%d source=%d->%d requested_each_round=[2/%x 3/%x] requests=2 handoffs=1 bytes_at_pause=%d->%d verified_rev=%d",
				local.Head.ID, local.Revision, a.Connection, h.Source.Connection, f.ids[2], f.ids[3], buffered,
				paused.Progress.BufferedBytes, r.Local.Revision)
		})
	}
}

func TestNileMaintenanceLeavesExistingRecoveryIntact(t *testing.T) {
	t.Run("earlier_anchor_can_still_use_alternate", func(t *testing.T) {
		x := newNileHistoryAlternateFixture(t)
		a := x.attachSource("fixture-A", 17)
		x.earlierAnchor(a)
		before, calls := x.coord.Observe(), x.calls
		wantNileSyncError(t, x.coord.PauseForMaintenance(), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
		if x.coord.Observe() != before || x.calls != calls {
			t.Fatal("maintenance overwrote the earlier-anchor pause")
		}
		x.alternate(true, true)
		x.finishExact(x.attachSource("fixture-B", 29), a)
	})
	t.Run("unresolved_and_retained_history_handoff", func(t *testing.T) {
		x := newNileHistoryAlternateFixture(t)
		c := x.coord
		a := x.attachSource("fixture-A", 17)
		bufferNileHistoryGuardFixture(t, x.sourceFixture, a, 2, 3)
		h := takeNileGuardedHistoryFixture(t, x.sourceFixture, a, 3, 3)
		reject := func(status p2p.NileHistoryHandoffStatus) {
			before, calls := c.Observe(), x.calls
			prior, ok := c.GuardedHistoryStatus()
			wantNileSyncError(t, c.PauseForMaintenance(), p2p.NileHistoryGuardPending, p2p.NileIgnoreSyncMessage)
			after, still := c.GuardedHistoryStatus()
			if !ok || !still || prior.Status != status || !reflect.DeepEqual(prior, after) || c.Observe() != before || x.calls != calls {
				t.Fatalf("maintenance rewrote retained history evidence: %+v -> %+v", prior, after)
			}
		}
		reject(p2p.NileHistoryAwaitingResult)
		x.current = freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 3)
		assertNileTransitionViewUnchanged(t, x.current)
		res, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
		if err != nil || !res.ViewChecked || res.Status != p2p.NileHistoryIncluded || res.Matched != 1 {
			t.Fatalf("original receipt no longer opened its existing recovery: %+v, %v", res, err)
		}
		reject(p2p.NileHistoryIncluded)
		c.Resume()
		pending := x.choose(t, a.Peer)
		reject(p2p.NileHistoryIncluded)
		hello := x.attach(t, pending, 29)
		requireLocalHelloWire(t, hello.Message, localHelloFixtureEndpoint(), x.f.ids, 0, 1, 3)
		if _, ok := c.GuardedHistoryStatus(); ok {
			t.Fatal("fresh admission did not complete ordinary handoff recovery")
		}
		t.Logf("unresolved then verified handoff protected; original receipt accepted once, recovery HELLO rev=%d generation=%d",
			hello.ViewRevision, hello.Source.Connection)
	})
	t.Run("announcement_window", func(t *testing.T) {
		x := newNileHistoryAlternateFixture(t)
		c := x.coord
		assertNileTransitionViewUnchanged(t, x.current)
		if err := c.StartAnnouncementsWithIdleRecheck(time.Minute); err != nil {
			t.Fatal(err)
		}
		before, calls := c.Observe(), x.calls
		wantNileSyncError(t, c.PauseForMaintenance(), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
		if c.Observe() != before || x.calls != calls {
			t.Fatal("maintenance affected announcement window")
		}
		source := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
		hello, err := c.AttachAnnouncer(source, localHelloFixtureEndpoint(), localHelloStartMillis)
		if err != nil || hello == nil || hello.Source != source {
			t.Fatalf("original live window could not attach: %+v, %v", hello, err)
		}
		admitNileKeepaliveAnnouncer(t, x.sourceFixture, source)
		wantNileKeepalivePong(t, c, source)
	})
	t.Run("legacy_history", func(t *testing.T) {
		x := newSourceFixture(t, 2)
		before := x.coord.Observe()
		wantNileSyncError(t, x.coord.PauseForMaintenance(), p2p.NileHistoryGuardRequired, p2p.NileIgnoreSyncMessage)
		if x.coord.Observe() != before || x.acquired != 0 {
			t.Fatal("maintenance affected legacy history")
		}
		x.choose(t, "fixture-A")
	})
}

func TestNileMaintenanceRetainsLastVerifiedSolid(t *testing.T) {
	x := newNileHistoryAlternateFixture(t)
	c := x.coord
	x.current = freshNileHistoryGuardView(x.sourceFixture, 41, 0, 2, 2)
	assertNileTransitionViewUnchanged(t, x.current)
	verified := x.current.local.Solid
	a := x.attachSource("fixture-A", 17)
	pauseNileHistoryForMaintenance(t, x, p2p.NileSourceHello, a)
	x.current = freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 2)
	assertNileTransitionViewUnchanged(t, x.current)
	c.Resume()
	ch := x.choose(t, a.Peer)
	hello, err := c.Attach(ch, p2p.NileSyncSource{Peer: ch.Peer, Connection: 29}, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileInspectLocalView)
	if hello != nil || c.Observe().RetryRecords != 0 {
		t.Fatal("maintenance forgot the old solid, or classified a local regression as a source failure")
	}
	wantNileHelloContinuityPause(t, c, err)
	x.current = freshNileHistoryGuardView(x.sourceFixture, 43, 0, 2, 2)
	assertNileTransitionViewUnchanged(t, x.current)
	c.Resume()
	b := x.attachSource(a.Peer, 30)
	wantNileKeepaliveRejected(t, c, a, x.f.reply(2, 3), p2p.NileSyncWrongSource)
	bufferNileHistoryGuardFixture(t, x.sourceFixture, b, 2, 3)
	takeNileGuardedHistoryFixture(t, x.sourceFixture, b, 3, 3)
	if x.current.local.Head != verified {
		t.Fatal("fresh handoff changed the confirmed local head")
	}
	t.Logf("solid height=%d id=%x survived maintenance; rev42 refused; rev43 fetched and handed out 3/%x once",
		verified.Number, verified.ID, x.f.ids[3])
}

func TestNileMaintenanceRetainsDiscreditedRevision(t *testing.T) {
	x := newNileTailRevisionFixture(t)
	c := x.coord
	a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
	x.begin(t, a, 1, false)
	x.discredit(t, a)
	prior := c.Observe()
	wantNileSyncError(t, c.PauseForMaintenance(), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	if c.Observe() != prior {
		t.Fatal("maintenance replaced the discredited-view pause")
	}
	x.current = x.viewAt(42)
	assertNileTransitionViewUnchanged(t, x.current)
	c.Resume()
	b := x.attach(t, x.choose(t, a.Peer), 29).Source
	if err := c.PauseForMaintenance(); err != nil {
		t.Fatal(err)
	}
	if paused := c.Observe(); paused.Stage != p2p.NileSourcePaused || paused.Last.Kind != p2p.NileStopMaintenance ||
		paused.Last.Source != b || paused.RetryRecords != 0 || c.Poll().Choice != nil {
		t.Fatalf("fresh source not retired locally for maintenance: %+v", paused)
	}
	x.current = x.viewAt(41)
	assertNileTransitionViewUnchanged(t, x.current)
	x.rejectHistory(t, 30, "revision 41")
	x.current = x.viewAt(43)
	assertNileTransitionViewUnchanged(t, x.current)
	c.Resume()
	fresh := x.attach(t, x.choose(t, a.Peer), 31).Source
	x.begin(t, fresh, 0, false)
	wantNileKeepaliveRejected(t, c, b, x.inventory, p2p.NileSyncWrongSource)
	requireSourceFetch(t, c, fresh, x.inventory, [][32]byte{x.next.ID})
	takeNileTailInventoryCandidate(t, x.sourceFixture, fresh, x.raw, x.next)
	t.Logf("maintenance on rev42 retained rev41 refusal; rev43 source=%d requested and handed off 5/%x once", fresh.Connection, x.next.ID)
}
