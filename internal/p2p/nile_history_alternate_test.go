package p2p_test

import (
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

type nileHistoryAlternateFixture struct {
	*sourceFixture
	t                                             *testing.T
	calls                                         nileObservationCalls
	choices, hellos, summaries, fetches, handoffs int
}

func newNileHistoryAlternateFixture(t *testing.T, peers ...string) *nileHistoryAlternateFixture {
	t.Helper()
	x := &nileHistoryAlternateFixture{sourceFixture: newSourceFixture(t, 2), t: t}
	x.opts.Sync.MaxHeight = 4
	if len(peers) == 0 {
		peers = []string{"fixture-A", "fixture-B"}
	}
	c, err := p2p.NewNileGuardedHistoryCoordinator(peers, x.opts, func() time.Time {
		x.calls.clock++
		return x.f.now
	}, func() (p2p.NileHelloChainView, error) {
		x.acquired++
		x.calls.acquire++
		return nileObservationView{x.current, &x.calls}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	x.coord = c
	return x
}

func (x *nileHistoryAlternateFixture) attachSource(peer string, generation uint64) p2p.NileSyncSource {
	x.t.Helper()
	x.choices++
	h := x.attach(x.t, x.choose(x.t, peer), generation)
	requireLocalHelloWire(x.t, h.Message, localHelloFixtureEndpoint(), x.f.ids,
		x.current.local.Lowest, x.current.local.Solid.Number, x.current.local.Head.Number)
	x.hellos++
	return h.Source
}

func (x *nileHistoryAlternateFixture) summary(source p2p.NileSyncSource) {
	x.t.Helper()
	head := x.current.local.Head
	out, err := x.coord.ReceiveWithKeepalive(source, sourcePeerHello(x.t).Message)
	if err != nil || out.Summary == nil || out.Summary.Source != source ||
		out.Summary.ViewRevision != x.current.local.Revision || out.Fetch != nil || out.History != nil ||
		!slices.Equal(decodeNileSummary(x.t, out.Summary.Message), []p2p.NileChainPoint{x.current.local.Solid, head}) {
		x.t.Fatalf("not a fresh summary from the current view: %+v, %v", out, err)
	}
	x.summaries++
}

func (x *nileHistoryAlternateFixture) earlierAnchor(source p2p.NileSyncSource) *p2p.NileInitialSyncError {
	x.t.Helper()
	c, local := x.coord, x.current.local
	retries := c.Observe().RetryRecords
	x.summary(source)
	reply := x.f.reply(1, 3) // #1 is a sent summary anchor, but not the exact current head #2
	out, err := c.ReceiveWithKeepalive(source, reply)
	wantNileSyncError(x.t, err, p2p.NileHistoryGuardAnchor, p2p.NileVerifyAncestor)
	obs := c.Observe()
	if _, h := c.GuardedHistoryStatus(); out != (p2p.NileSessionMessages{}) || h ||
		obs.Stage != p2p.NileSourcePaused || obs.Last.Kind != p2p.NileStopLocal ||
		obs.Last.Source != source || obs.Last.Stage != p2p.NileSourceInventory ||
		obs.Progress != (p2p.NileFetchProgress{}) || obs.RetryRecords != retries ||
		x.current.local != local || c.Poll().Choice != nil {
		x.t.Fatalf("early anchor was not a local pause without fetch/hand-off or cooldown: %+v, %+v", out, obs)
	}
	x.t.Logf("source=%+v earlier_anchor=1/%x trusted_head=2/%x rev=%d stop=%s fetch=0 handoff=0 bytes=0 retry_records=%d",
		source, x.f.ids[1], local.Head.ID, local.Revision, obs.Last.Kind, obs.RetryRecords)
	return err.(*p2p.NileInitialSyncError)
}

func (x *nileHistoryAlternateFixture) alternate(succeed, checkClock bool) {
	x.t.Helper()
	c := x.coord
	before, calls := c.Observe(), x.calls
	err := c.ResumeHistoryWithAlternate()
	after := c.Observe()
	if succeed {
		if err != nil || (after.Stage != p2p.NileSourceUnscheduled && after.Stage != p2p.NileSourceCooldownRecorded) {
			x.t.Fatalf("alternate did not yield an undispatched continuation: %+v, %v", after, err)
		}
		before.Stage = after.Stage // all other observable state must stay the same
	} else {
		wantNileSyncError(x.t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	}
	if checkClock {
		calls.clock++
	}
	if after != before || x.calls != calls {
		x.t.Fatalf("alternate performed work other than permitting rotation: got %+v %+v expected %+v %+v",
			after, x.calls, before, calls)
	}
}

func (x *nileHistoryAlternateFixture) finishExact(b, old p2p.NileSyncSource) {
	x.t.Helper()
	c, f, local := x.coord, x.f, x.current.local
	x.summary(b)
	wantNileKeepaliveRejected(x.t, c, old, f.reply(1, 3), p2p.NileSyncWrongSource)
	request := requireSourceFetch(x.t, c, b, f.reply(2, 3), f.ids[3:])
	x.fetches++
	p := c.Observe()
	if request.Requested != 1 || request.ViewRevision != local.Revision || !p.AnchorKnown ||
		p.Anchor != local.Head || p.Source != b || p.Progress != (p2p.NileFetchProgress{Requested: 1}) {
		x.t.Fatalf("expected only #3 anchored to the current #2: %+v", p)
	}
	raw := nileFetchWireBlock(x.t, nileFetchFixtureBlocks(x.t)[3])
	wantNileKeepaliveRejected(x.t, c, old, raw, p2p.NileSyncWrongSource)
	if out, err := c.ReceiveWithKeepalive(b, raw); err != nil || out != (p2p.NileSessionMessages{}) {
		x.t.Fatalf("requested #3 did not buffer: %+v, %v", out, err)
	}
	buffered := c.Observe().Progress.BufferedBytes
	if buffered != len(raw) {
		x.t.Fatalf("buffer includes more or less than one #3: %d, want %d", buffered, len(raw))
	}
	h := takeNileGuardedHistoryFixture(x.t, x.sourceFixture, b, 3, 3)
	x.handoffs++
	x.alternate(false, false)
	again, err := c.TakeGuardedHistoryBatch(b)
	wantNileSyncError(x.t, err, p2p.NileHistoryGuardPending, p2p.NileIgnoreSyncMessage)
	if again != nil {
		x.t.Fatal("same alternate batch handed off twice")
	}
	r, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
	if err != nil || r.Status != p2p.NileHistoryNeedsRecheck || r.Local != local || r.Matched != 0 ||
		x.current.local != local || c.Observe().Progress.BufferedBytes != 0 {
		x.t.Fatalf("handoff or report committed unverified #3: %+v, %v", r, err)
	}
	x.current = freshNileHistoryGuardView(x.sourceFixture, local.Revision+1, 0, 1, 3)
	assertNileTransitionViewUnchanged(x.t, x.current)
	r, err = c.RecheckGuardedHistoryResult()
	if err != nil || r.Status != p2p.NileHistoryIncluded || !r.ViewChecked || r.Matched != 1 ||
		r.Local != x.current.local || r.Source != b || r.Next != p2p.NileVerifyAncestor {
		x.t.Fatalf("independent #3 inclusion: %+v, %v", r, err)
	}
	x.t.Logf("selected=%d HELLO=%d summaries=%d requests=%d handoffs=%d target=3/%x source=%+v bytes=%d->0 %s",
		x.choices, x.hellos, x.summaries, x.fetches, x.handoffs, f.ids[3], b, buffered, nileViewSummary(r.Local))
}

func TestNileHistoryAlternateSelectsOneExactHeadSource(t *testing.T) {
	x := newNileHistoryAlternateFixture(t)
	c := x.coord
	assertNileTransitionViewUnchanged(t, x.current)
	x.earlierAnchor(x.attachSource("fixture-A", 17))
	c.Resume() // the default still retries exactly the same source
	a := x.attachSource("fixture-A", 18)
	diagnostic := x.earlierAnchor(a)
	// A caller may edit the public diagnostic; it is not the saved permit.
	diagnostic.Reason, diagnostic.Next = p2p.NileSyncBadAnchor, p2p.NileSelectAnotherPeer
	x.alternate(true, true)
	x.alternate(false, false)
	b := x.attachSource("fixture-B", 30)
	x.finishExact(b, a)
	if x.choices != 3 || x.hellos != 3 || x.summaries != 3 || x.fetches != 1 || x.handoffs != 1 {
		t.Fatal("unexpected selections, fetches or handoffs")
	}
}

func TestNileHistoryAlternateRequiresEligibleRegisteredSource(t *testing.T) {
	t.Run("single", func(t *testing.T) {
		x := newNileHistoryAlternateFixture(t, "fixture-A")
		x.earlierAnchor(x.attachSource("fixture-A", 17))
		x.alternate(false, false)
		if p := x.coord.Poll(); p.Stage != p2p.NileSourcePaused || p.Choice != nil {
			t.Fatalf("no alternate should leave the pause intact: %+v", p)
		}
	})
	for _, mode := range []string{"other_cooling", "third_source"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileHistoryAlternateFixture(t)
			c, f := x.coord, x.f
			fail := func(peer string) {
				choice := x.choose(t, peer)
				if err := c.ReportConnectionResult(choice, p2p.NileConnectionResult{Peer: peer,
					Kind: p2p.NileConnectionSourceFailed}); err != nil {
					t.Fatal(err)
				}
			}
			firstDue := f.now.Add(x.opts.Cooldown)
			fail("fixture-A")
			stagger := x.opts.Sync.Timeout / 2
			f.now = f.now.Add(stagger)
			fail("fixture-B")
			if mode == "third_source" {
				f.now = firstDue.Add(-time.Nanosecond)
				if err := c.AddStaticStandby("fixture-C"); err != nil {
					t.Fatal(err)
				}
			}
			f.now = firstDue
			a := x.attachSource("fixture-A", 17)
			x.earlierAnchor(a)
			if mode == "other_cooling" {
				x.alternate(false, true)
				if p := c.Poll(); p.Stage != p2p.NileSourcePaused || p.Choice != nil {
					t.Fatalf("cooling alternate must not exit pause: %+v", p)
				}
				f.now = firstDue.Add(stagger) // exact expiry; no fresh anchor pause needed
				x.alternate(true, true)
				x.attachSource("fixture-B", 29)
			} else {
				x.alternate(true, true)
				x.attachSource("fixture-C", 29) // B is still cooling in the normal rotation
			}
			t.Logf("alternative case=%s observed=%+v original retry records retained", mode, c.Observe())
		})
	}
}

func TestNileHistoryAlternateOlderAnchorFromBAgainPauses(t *testing.T) {
	x := newNileHistoryAlternateFixture(t)
	a := x.attachSource("fixture-A", 17)
	x.earlierAnchor(a)
	x.alternate(true, true)
	b := x.attachSource("fixture-B", 29)
	x.earlierAnchor(b)
	wantNileKeepaliveRejected(t, x.coord, a, x.f.reply(2, 3), p2p.NileSyncWrongSource)
	if p := x.coord.Poll(); p.Choice != nil || p.Stage != p2p.NileSourcePaused || p.Last.Source != b {
		t.Fatalf("B's earlier anchor should require another explicit decision: %+v", p)
	}
	x.alternate(true, true)
	x.attachSource("fixture-A", 31)
	if x.fetches != 0 || x.handoffs != 0 || x.coord.Observe().RetryRecords != 0 {
		t.Fatal("alternating sources accepted earlier anchors or penalized a source")
	}
}

func TestNileHistoryAlternateDoesNotBypassSolidContinuity(t *testing.T) {
	x := newNileHistoryAlternateFixture(t)
	c := x.coord
	a := x.attachSource("fixture-A", 17)
	x.earlierAnchor(a)
	x.alternate(true, true)
	choice := x.choose(t, "fixture-B")
	x.choices++ // this real selection is counted even though its Attach is refused
	v := freshNileHistoryGuardView(x.sourceFixture, 42, 0, 2, 2)
	wrong := v.history[1]
	wrong[31] ^= 1
	v.history[1] = wrong
	x.current = v
	assertNileTransitionViewUnchanged(t, x.current)
	b := p2p.NileSyncSource{Peer: choice.Peer, Connection: 29}
	hello, err := c.Attach(choice, b, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileInspectLocalView)
	if p := c.Observe(); hello != nil || p.Last.Source != b || p.Last.Kind != p2p.NileStopLocal ||
		p.Stage != p2p.NileSourcePaused || p.RetryRecords != 0 || p.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("prior solid conflict did not pause locally without HELLO: %+v %+v", hello, p)
	}
	x.alternate(false, false)
	t.Logf("changed rev42 interior solid #1: prior=%x conflicting=%x, no HELLO or alternate permission", x.f.ids[1], wrong)
	x.current = freshNileHistoryGuardView(x.sourceFixture, 43, 0, 1, 2)
	assertNileTransitionViewUnchanged(t, x.current)
	c.Resume()
	x.finishExact(x.attachSource("fixture-B", 39), a)
	if x.choices != 3 || x.hellos != 2 || x.fetches != 1 || x.handoffs != 1 {
		t.Fatal("solid conflict emitted a HELLO, block request or handoff")
	}
}

func TestNileHistoryAlternateRejectsUnrelatedAndObsoleteStops(t *testing.T) {
	for _, mode := range []string{"forged_diagnostic", "stale_view", "expired_reply", "mode_switch", "pending_handoff"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileHistoryAlternateFixture(t)
			c := x.coord
			if mode == "forged_diagnostic" {
				choice := x.choose(t, "fixture-A")
				_, err := c.Attach(choice, p2p.NileSyncSource{Peer: choice.Peer, Connection: 17},
					p2p.NileHelloEndpoint{}, localHelloStartMillis)
				wantNileSyncError(t, err, p2p.NileSyncInvalidEndpoint, p2p.NileInspectLocalView)
				forged := err.(*p2p.NileInitialSyncError)
				forged.Reason, forged.Next = p2p.NileHistoryGuardAnchor, p2p.NileVerifyAncestor
				x.alternate(false, false)
				return
			}
			a := x.attachSource("fixture-A", 17)
			switch mode {
			case "stale_view":
				x.summary(a)
				x.current.current++
				msg, err := c.ReceiveWithKeepalive(a, x.f.reply(1, 3))
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
				if msg != (p2p.NileSessionMessages{}) {
					t.Fatalf("stale inventory returned work: %+v", msg)
				}
			case "expired_reply":
				x.summary(a)
				x.f.now = c.Observe().Deadline
				want := x.f.reply(1, 3)
				msg, err := c.ReceiveWithKeepalive(a, want)
				wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
				if msg != (p2p.NileSessionMessages{}) {
					t.Fatalf("expired inventory returned work: %+v", msg)
				}
			case "mode_switch":
				x.earlierAnchor(a)
				if err := c.StartAnnouncements(); err != nil {
					t.Fatal(err)
				}
				x.alternate(false, false)
				c.StopAnnouncements() // the old history stop no longer authorizes anything
			case "pending_handoff":
				bufferNileHistoryGuardFixture(t, x.sourceFixture, a, 2, 3)
				takeNileGuardedHistoryFixture(t, x.sourceFixture, a, 3, 3)
			}
			x.alternate(false, false)
		})
	}
}
