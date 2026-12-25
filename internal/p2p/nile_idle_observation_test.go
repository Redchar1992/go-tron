package p2p_test

import (
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func (x *nileObservationFixture) openIdleWindow(wait time.Duration) time.Time {
	x.t.Helper()
	due := x.f.now.Add(wait)
	if err := x.coord.StartAnnouncementsWithIdleRecheck(wait); err != nil {
		x.t.Fatal(err)
	}
	if r := x.poll(); r.Stage != p2p.NileSourceAnnouncements || r.Choice != nil || r.Until != due {
		x.t.Fatalf("idle window not opened: %+v", r)
	}
	return due
}

func (x *nileObservationFixture) hearOldInventory(a p2p.NileSyncSource) {
	x.t.Helper()
	wire := nileAnnouncementWire(1, x.f.ids[2][:], x.f.ids[1][:])
	if r, err := x.coord.ReceiveWithKeepalive(a, wire); r != (p2p.NileSessionMessages{}) || err != nil {
		x.t.Fatalf("known inventory should not request blocks: %+v, %v", r, err)
	}
}

func (x *nileObservationFixture) checkIdleStop(due time.Time, reason p2p.NileAnnouncementIdleReason,
	admitted, awaiting int, ping, oldInventory bool) p2p.NileSourceObservation {
	x.t.Helper()
	d := wantNileIdleRecheck(x.t, x.poll(), x.current.local, due, reason)
	if d.Admitted != admitted || d.AwaitingHello != awaiting || d.PingSeen != ping || d.OldInventorySeen != oldInventory {
		x.t.Fatalf("unexpected driver counts or traffic facts: %+v", d)
	}
	if _, h := x.coord.AnnouncementHandoffStatus(); h {
		x.t.Fatal("idle stop unexpectedly produced an announcement handoff")
	}
	observation := p2p.NileSourceObservation{Stage: p2p.NileSourcePaused,
		Last: p2p.NileObservedSourceOutcome{Kind: p2p.NileStopAnnouncementIdleRecheck, Stage: p2p.NileSourceAnnouncements,
			IdleReason: reason, IdleAdmitted: admitted, IdleAwaitingHello: awaiting, IdlePingSeen: ping, IdleOldInventorySeen: oldInventory}}
	x.want("recorded idle stop, no current window or progress", observation)
	if x.read {
		// x.want checked the complete, comparable value with unchanged callbacks.
		x.t.Logf("stopped rev=%d reason=%s admitted=%d awaiting_hello=%d ping=%t old_inventory=%t live_now=0 pending_now=0 requests=0 handoffs=0",
			d.Local.Revision, reason, admitted, awaiting, ping, oldInventory)
	}
	return observation
}

func TestNileSourceObserveAnnouncementIdleFacts(t *testing.T) {
	for _, tc := range []struct {
		name           string
		reason         p2p.NileAnnouncementIdleReason
		admitted, wait int
		ping, old      bool
	}{
		{"never_attached", p2p.NileIdleNeverAttached, 0, 0, false, false},
		{"left", p2p.NileIdleAllRetired, 0, 0, false, false},
		{"await_hello", p2p.NileIdleWaitingHello, 0, 1, false, false},
		{"quiet", p2p.NileIdleNoSuccessor, 1, 0, false, false},
		{"ping_only", p2p.NileIdlePingOnly, 1, 0, true, false},
		{"old_inventory", p2p.NileIdleNoSuccessor, 1, 0, false, true},
		{"mixed_ping_and_inventory", p2p.NileIdlePingOnly, 1, 1, true, true},
		{"hello_timeout_first", p2p.NileIdleAllRetired, 0, 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			compareNileObservationRuns(t, 2, func(x *nileObservationFixture) {
				c, f, local := x.coord, x.f, x.current.local
				assertNileTransitionViewUnchanged(x.t, x.current)
				due := x.openIdleWindow(4 * x.opts.Sync.Timeout)
				state := nileObservedView(p2p.NileSourceAnnouncements, p2p.NileSyncSource{}, local, due)
				state.Announcement = true
				a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
				switch tc.name {
				case "never_attached":
				case "await_hello":
					f.now = due.Add(-x.opts.Sync.Timeout / 2)
					attachNileAnnouncer(x.t, x.sourceFixture, a)
					state.Stage, state.Peer, state.Source = p2p.NileSourceHello, a.Peer, a
					state.LiveConnections, state.PendingHellos = 1, 1
				case "hello_timeout_first":
					h := attachNileAnnouncer(x.t, x.sourceFixture, a)
					f.now = h.Deadline
					helloState := nileObservedView(p2p.NileSourceHello, a, local, h.Deadline)
					helloState.Announcement, helloState.LiveConnections, helloState.PendingHellos = true, 1, 1
					x.want("HELLO due, but driver has not retired it", helloState)
					if r := x.poll(); r.Stage != p2p.NileSourceAnnouncements || r.Last.Kind != p2p.NileStopSourceTimeout ||
						r.Last.Source != a || r.Until != due || r.Choice != nil {
						x.t.Fatalf("HELLO should time out separately before idle recheck: %+v", r)
					}
					state.Last = p2p.NileObservedSourceOutcome{Kind: p2p.NileStopSourceTimeout, Stage: p2p.NileSourceAnnouncements, Source: a}
				default:
					attachNileAnnouncer(x.t, x.sourceFixture, a)
					admitNileKeepaliveAnnouncer(x.t, x.sourceFixture, a)
					if tc.ping {
						wantNileKeepalivePong(x.t, c, a)
					}
					if tc.old {
						x.hearOldInventory(a)
					}
					state.Peer, state.Source, state.LiveConnections = a.Peer, a, 1
					if tc.name == "left" {
						wantNileDeparture(x.t, c, a, []byte{0x21, 0x08, 0x08}, p2p.NileSourceAnnouncements, 8, true, true)
						state.Peer, state.Source, state.LiveConnections = "", p2p.NileSyncSource{}, 0
						state.Last = p2p.NileObservedSourceOutcome{Kind: p2p.NileStopSourceDisconnected, Stage: p2p.NileSourceAnnouncements, Source: a}
					}
					if tc.name == "mixed_ping_and_inventory" {
						f.now = due.Add(-x.opts.Sync.Timeout / 2)
						attachNileAnnouncer(x.t, x.sourceFixture, p2p.NileSyncSource{Peer: "fixture-B", Connection: 29})
						state.Peer, state.Source = "", p2p.NileSyncSource{}
						state.LiveConnections, state.PendingHellos = 2, 1
					}
				}
				f.now = due.Add(-time.Nanosecond)
				x.want("current window before idle cutoff", state)
				f.now = due
				x.want("idle cutoff reached, still no recorded idle result", state)
				stopped := x.checkIdleStop(due, tc.reason, tc.admitted, tc.wait, tc.ping, tc.old)
				f.now = due.Add(time.Hour)
				x.want("already stopped; passive observation does not age into new work", stopped)
			})
		})
	}
}

func TestNileSourceObserveIdleHistoryDoesNotDriveRecovery(t *testing.T) {
	compareNileObservationRuns(t, 2, func(x *nileObservationFixture) {
		c, f := x.coord, x.f
		assertNileTransitionViewUnchanged(x.t, x.current)
		firstDue := x.openIdleWindow(x.opts.Sync.Timeout)
		old := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
		attachNileAnnouncer(x.t, x.sourceFixture, old)
		admitNileKeepaliveAnnouncer(x.t, x.sourceFixture, old)
		wantNileKeepalivePong(x.t, c, old)
		x.hearOldInventory(old)
		f.now = firstDue
		firstStop := x.checkIdleStop(firstDue, p2p.NileIdlePingOnly, 1, 0, true, true)

		x.current = freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 2)
		local := x.current.local
		assertNileTransitionViewUnchanged(x.t, x.current)
		secondDue := x.openIdleWindow(x.opts.Sync.Timeout / 2)
		state := nileObservedView(p2p.NileSourceAnnouncements, p2p.NileSyncSource{}, local, secondDue)
		state.Announcement, state.Last = true, firstStop.Last
		x.want("new empty window, distinctly historical last stop", state)
		pending := p2p.NileSyncSource{Peer: "fixture-B", Connection: 29}
		attachNileAnnouncer(x.t, x.sourceFixture, pending)
		state.Stage, state.Peer, state.Source = p2p.NileSourceHello, pending.Peer, pending
		state.LiveConnections, state.PendingHellos = 1, 1
		wantNileKeepaliveRejected(x.t, c, old, []byte{0x22, 0xc0}, p2p.NileSyncWrongSource)
		f.now = secondDue
		x.want("new pending HELLO at cutoff, old admitted count retained only in Last", state)
		secondStop := x.checkIdleStop(secondDue, p2p.NileIdleWaitingHello, 0, 1, false, false)

		c.Resume()
		state = p2p.NileSourceObservation{Stage: p2p.NileSourceUnscheduled, Last: secondStop.Last}
		x.want("Resume permits work without dispatching it", state)
		choice := x.choice("fixture-A")
		state.Stage, state.Peer, state.Deadline = p2p.NileSourceConnecting, choice.Peer, choice.Until
		x.want("real driver alone owns the next selection", state)
		hello, err := c.Attach(*choice.Choice, old, localHelloFixtureEndpoint(), localHelloStartMillis)
		wantNileSyncError(x.t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
		if hello != nil {
			x.t.Fatal("old announcement connection resumed history")
		}
		fresh := x.attach(x.t, *choice.Choice, 31)
		requireLocalHelloWire(x.t, fresh.Message, localHelloFixtureEndpoint(), f.ids, 0, 1, 2)
		state = nileObservedView(p2p.NileSourceHello, fresh.Source, local, fresh.Deadline)
		state.Last = secondStop.Last
		x.want("fresh historical HELLO; idle record is not a current stop", state)
		wantNileKeepaliveRejected(x.t, c, pending, nileAnnouncerHello(x.t, 2), p2p.NileSyncWrongSource)
		peer := sourcePeerHello(x.t).Message
		out, err := c.ReceiveWithKeepalive(fresh.Source, peer)
		if err != nil || out.Summary == nil || out.Fetch != nil || out.Summary.ViewRevision != local.Revision ||
			out.Summary.Source != fresh.Source || !slices.Equal(decodeNileSummary(x.t, out.Summary.Message), []p2p.NileChainPoint{local.Solid, local.Head}) {
			x.t.Fatalf("recovery did not build a fresh summary from the current trusted head: %+v, %v", out, err)
		}
		fetch := requireSourceFetch(x.t, c, fresh.Source, f.reply(2, 3), f.ids[3:])
		state.Stage, state.Deadline = p2p.NileSourceBlocks, fetch.Deadline
		state.AnchorKnown, state.Anchor, state.Progress.Requested = true, local.Head, 1
		x.want("one request, only unknown successor #3", state)
		raw := nileFetchWireBlock(x.t, nileFetchFixtureBlocks(x.t)[3])
		if r, err := c.ReceiveWithKeepalive(fresh.Source, raw); err != nil || r != (p2p.NileSessionMessages{}) {
			x.t.Fatalf("fresh #3 did not buffer: %+v, %v", r, err)
		}
		state.Stage, state.Progress.Received, state.Progress.BufferedBytes = p2p.NileSourceBatch, 1, len(raw)
		x.want("buffered successor remains unhanded until the driver takes it", state)
		h := takeNileGuardedHistoryFixture(x.t, x.sourceFixture, fresh.Source, 3, 3)
		res, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedUnknown)
		if err != nil || res.Status != p2p.NileHistoryNeedsRecheck || res.Matched != 0 || x.current.local != local {
			x.t.Fatalf("unknown local result cannot advance the chain: %+v, %v", res, err)
		}
		state.Stage, state.Deadline, state.Progress = p2p.NileSourceHistoryGuardReview, time.Time{}, p2p.NileFetchProgress{}
		state.Last = p2p.NileObservedSourceOutcome{Kind: p2p.NileStopHistoryGuardReview, Source: fresh.Source, Stage: p2p.NileSourceHistoryGuardReview}
		x.want("new non-idle stop replaces Last, no idle facts remain", state)
		x.t.Logf("post-resume rev=%d connection=%d anchor=2/%x wanted=3/%x choices=1 requests=1 handoffs=1 bytes=%d->0",
			local.Revision, fresh.Source.Connection, local.Head.ID, f.ids[3], len(raw))
	})
}

type nileForeignIdleDiagnostic struct {
	idle  p2p.NileAnnouncementIdleRecheck
	calls *nileObservationCalls
}

func (e nileForeignIdleDiagnostic) Error() string {
	e.calls.diagnostic++
	return e.idle.Error()
}

func (e nileForeignIdleDiagnostic) As(any) bool {
	e.calls.diagnostic++
	return false
}

func (e nileForeignIdleDiagnostic) Unwrap() error {
	e.calls.diagnostic++
	return e.idle
}

func TestNileSourceObserveIdleFactsOnlyForLocalIdleStop(t *testing.T) {
	for _, stop := range []string{"maintenance", "caller_supplied_idle_value", "caller_supplied_wrapped_idle"} {
		t.Run(stop, func(t *testing.T) {
			compareNileObservationRuns(t, 2, func(x *nileObservationFixture) {
				c := x.coord
				due := x.openIdleWindow(x.opts.Sync.Timeout)
				a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 17}
				attachNileAnnouncer(x.t, x.sourceFixture, a)
				admitNileKeepaliveAnnouncer(x.t, x.sourceFixture, a)
				wantNileKeepalivePong(x.t, c, a)
				x.hearOldInventory(a)
				x.f.now = due
				x.checkIdleStop(due, p2p.NileIdlePingOnly, 1, 0, true, true)
				c.Resume()
				var want p2p.NileObservedSourceOutcome
				if stop == "maintenance" {
					if err := c.PauseForMaintenance(); err != nil {
						x.t.Fatal(err)
					}
					want = p2p.NileObservedSourceOutcome{Kind: p2p.NileStopMaintenance, Stage: p2p.NileSourceUnscheduled}
				} else {
					p := x.choice("fixture-A")
					fake := p2p.NileAnnouncementIdleRecheck{Reason: p2p.NileIdlePingOnly, PingSeen: true, Admitted: 1, OldInventorySeen: true}
					var diag error = fake
					if stop == "caller_supplied_wrapped_idle" {
						diag = nileForeignIdleDiagnostic{idle: fake, calls: &x.calls}
					}
					if err := c.ReportConnectionResult(*p.Choice, p2p.NileConnectionResult{Peer: p.Peer,
						Kind: p2p.NileConnectionLocalResource, Err: diag}); err != nil {
						x.t.Fatal(err)
					}
					want = p2p.NileObservedSourceOutcome{Kind: p2p.NileStopConnectLocalResource, Stage: p2p.NileSourceConnecting,
						Source: p2p.NileSyncSource{Peer: p.Peer}}
				}
				x.want("replacement stop has no historical idle reason, counts or flags", p2p.NileSourceObservation{Stage: p2p.NileSourcePaused, Last: want})
				if p := x.poll(); p.Stage != p2p.NileSourcePaused || p.Last.Kind != want.Kind || p.Choice != nil || x.calls.diagnostic != 0 {
					x.t.Fatal("replacement stop did not stay paused, or invoked the caller diagnostic")
				}
			})
		})
	}
}
