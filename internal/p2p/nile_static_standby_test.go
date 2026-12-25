package p2p_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

const nileTestStandby = "fixture-C" // preapproved local input, not from any peer message

type nileStandbyFixture struct {
	*longNileRecovery
	opts  p2p.NileSourceOptions
	calls nileObservationCalls
}

func newNileStandbyFixture(t *testing.T) *nileStandbyFixture {
	t.Helper()
	x := &nileStandbyFixture{
		longNileRecovery: newLongNileRecovery(t),
		opts: p2p.NileSourceOptions{
			Sync:     p2p.NileSyncPolicy{MaxHeight: longNileEnd, Timeout: 3 * time.Second},
			Fetch:    p2p.NileFetchLimits{MaxBlocks: longNileBatch, MaxBlockBytes: longNileBlockBytes, MaxBatchBytes: longNileBatchBytes},
			Cooldown: time.Minute,
		},
	}
	var err error
	x.coord, err = p2p.NewNileGuardedHistoryCoordinator([]string{"fixture-A", "fixture-B"}, x.opts,
		func() time.Time { x.calls.clock++; return x.now },
		func() (p2p.NileHelloChainView, error) {
			x.calls.acquire++
			return nileObservationView{x.current, &x.calls}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func (x *nileStandbyFixture) coolBoth(a p2p.NileSyncSource) p2p.NileSourceChoice {
	x.t.Helper()
	c := x.coord
	if err := c.Disconnect(a); err != nil {
		x.t.Fatal(err)
	}
	b := c.Poll()
	if b.Choice == nil || b.Peer != "fixture-B" || b.Progress != (p2p.NileFetchProgress{}) ||
		b.Last.Source != a || b.Last.Kind != p2p.NileStopSourceDisconnected {
		x.t.Fatalf("B was not selected with A's buffers released: %+v", b)
	}
	due := x.now.Add(x.opts.Cooldown)
	x.now = x.now.Add(time.Second) // distinct existing A/B retry times
	if err := c.ReportConnectionResult(*b.Choice, p2p.NileConnectionResult{
		Peer: b.Peer, Kind: p2p.NileConnectionSourceFailed,
	}); err != nil {
		x.t.Fatal(err)
	}
	cool := c.Poll()
	if cool.Stage != p2p.NileSourceCooling || cool.Choice != nil || cool.Until != due ||
		cool.Last.Kind != p2p.NileStopConnectFailed || cool.Last.Source.Peer != b.Peer {
		x.t.Fatalf("expected both original sources cooling until %s: %+v", due, cool)
	}
	return *b.Choice
}

func (x *nileStandbyFixture) addC() {
	x.t.Helper()
	c := x.coord
	before, calls := c.Observe(), x.calls
	if before.Stage != p2p.NileSourceCooldownRecorded || before.RetryRecords != 2 || before.ViewKnown ||
		before.Progress != (p2p.NileFetchProgress{}) {
		x.t.Fatalf("not idle with two recorded cooldowns: %+v", before)
	}
	if err := c.AddStaticStandby(nileTestStandby); err != nil {
		x.t.Fatal(err)
	}
	want := before
	want.Stage = p2p.NileSourceUnscheduled
	calls.clock++ // eligibility check only: no view/read, ticket or deadline work
	if after := c.Observe(); after != want || x.calls != calls {
		x.t.Fatalf("addition did more than register C: before=%+v after=%+v callbacks=%+v want=%+v", before, after, x.calls, calls)
	}
	x.t.Logf("Observe %s -> %s; last=%s/%+v original_retries=%d earliest=%s buffer=%d; clock +1 view/chain +0",
		before.Stage, want.Stage, want.Last.Kind, want.Last.Source, want.RetryRecords,
		want.EarliestRecordedRetry.UTC(), want.Progress.BufferedBytes)
}

func wantNileStaticStandbyRefusal(t *testing.T, c *p2p.NileSourceCoordinator, peer string, reason p2p.NileSyncReason) {
	t.Helper()
	next := p2p.NileIgnoreSyncMessage
	if reason == p2p.NileSyncInvalidPolicy {
		next = p2p.NileInspectLocalView
	}
	before := c.Observe()
	wantNileSyncError(t, c.AddStaticStandby(peer), reason, next)
	if after := c.Observe(); after != before {
		t.Fatalf("refused standby changed observation: %+v -> %+v", before, after)
	}
}

func (x *nileStandbyFixture) refuse(peer string, reason p2p.NileSyncReason, checkClock bool) {
	x.t.Helper()
	calls := x.calls
	if checkClock {
		calls.clock++
	}
	wantNileStaticStandbyRefusal(x.t, x.coord, peer, reason)
	if x.calls != calls {
		x.t.Fatalf("standby refusal drove work: callbacks=%+v want=%+v", x.calls, calls)
	}
}

func TestNileStaticStandbyKeepsContinuityAndResumesMissingSuffix(t *testing.T) {
	for _, mode := range []string{"before_request", "partial"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileStandbyFixture(t)
			c := x.coord
			initial := x.attachHistory()
			x.finishHistory(initial, x.beginHistory(initial, 4), false)
			a := x.attachHistory()
			original := x.current.local
			if mode == "partial" {
				x.beginHistory(a, 6)
				bytes := x.receiveBlock(a, 5)
				x.buffered(a, 2, 1, bytes)
				x.released += bytes // verify the driver's disconnect actually releases it
			}
			b := x.coolBoth(a)
			x.addC()
			choice := c.Poll()
			if choice.Choice == nil || choice.Peer != nileTestStandby || choice.Progress != (p2p.NileFetchProgress{}) ||
				choice.Until != x.now.Add(x.opts.Sync.Timeout) || c.Poll().Choice != nil {
				t.Fatalf("driver did not emit exactly one fresh standby choice: %+v", choice)
			}
			t.Logf("driver chose %s once until %s; previous bound source=%+v verified parent=%d/%x", choice.Peer,
				choice.Until.UTC(), a, original.Head.Number, original.Head.ID)
			// The added label is not permission to reuse any old generation.
			waiting := c.Observe()
			h, err := c.Attach(*choice.Choice, p2p.NileSyncSource{Peer: nileTestStandby, Connection: a.Connection},
				localHelloFixtureEndpoint(), localHelloStartMillis)
			wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
			if h != nil || c.Observe() != waiting {
				t.Fatal("reused generation consumed the standby selection")
			}

			src := x.source(nileTestStandby)
			if mode == "partial" {
				// The new snapshot has valid boundaries, but its interior
				// #1 differs from the solid point A's HELLO already bound.
				fork := slices.Clone(x.ids[:original.Head.Number+1])
				fork[original.Solid.Number][31] ^= 1
				x.revision++
				local := original
				local.Revision, local.Solid = x.revision, x.point(2)
				x.current = &longNileView{local: local, ids: fork, current: &x.revision}
				out, err := c.Attach(*choice.Choice, src, localHelloFixtureEndpoint(), localHelloStartMillis)
				wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileInspectLocalView)
				p := c.Observe()
				if out != nil || p.Stage != p2p.NileSourcePaused || p.Last.Kind != p2p.NileStopLocal ||
					p.Last.Source != src || p.RetryRecords != 2 || p.EarliestRecordedRetry != waiting.EarliestRecordedRetry {
					t.Fatalf("standby bypassed solid continuity or was blamed: %+v, %+v", out, p)
				}
				t.Logf("local stop on %+v: prior solid=%d/%x conflicting row=%x; still only A/B cooling",
					src, original.Solid.Number, original.Solid.ID, fork[original.Solid.Number])
				x.publish(4)
				if p := c.Poll(); p.Choice != nil || p.Stage != p2p.NileSourcePaused {
					t.Fatalf("a repaired view automatically retried the standby: %+v", p)
				}
				repaired := x.attachHistory() // explicit Resume; same C without cooldown, new credential
				if repaired.Peer != nileTestStandby || repaired.Connection <= src.Connection {
					t.Fatalf("repaired view did not admit fresh C: %+v after %+v", repaired, src)
				}
				src = repaired
			} else {
				out, err := c.Attach(*choice.Choice, src, localHelloFixtureEndpoint(), localHelloStartMillis)
				x.checkLocalHello(out, src, err)
			}

			last := x.beginHistory(src, 6)
			p := c.Observe()
			if last != 6 || p.Anchor != x.point(4) || p.Source != src || p.ViewHead != x.point(4) ||
				p.Progress != (p2p.NileFetchProgress{Requested: 2}) {
				t.Fatalf("new source did not start at the latest trusted anchor: %+v", p)
			}
			wantNileKeepaliveRejected(t, c, a, x.block(5), p2p.NileSyncWrongSource)
			wantNileSyncError(t, c.ReportConnectionResult(b, p2p.NileConnectionResult{
				Peer: b.Peer, Kind: p2p.NileConnectionSourceFailed,
			}), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if c.Observe() != p {
				t.Fatal("old frames or connection reports perturbed the standby request")
			}
			t.Logf("standby=%+v rev=%d anchor=%d/%x requested=%d/%x..%d/%x; stale A/B ignored", src, p.ViewRevision,
				p.Anchor.Number, p.Anchor.ID, 5, x.ids[5], last, x.ids[last])
			x.finishHistory(src, last, false)
			if x.current.local.Head != x.point(6) || x.handed != 2 ||
				x.counts[4].handed != 1 || x.counts[5].handed != 1 || x.counts[6].handed != 1 ||
				c.Observe().Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("unexpected handoff sequence or buffer: %s counts=%v", nileViewSummary(x.current.local), x.counts[4:7])
			}
			t.Logf("one standby handoff #5..#6, counts(#4..6)=%+v peak=%d released=%d %s",
				x.counts[4:7], x.peak, x.released, nileViewSummary(x.current.local))
		})
	}
}

func TestNileStaticStandbyRejectsNonidleStates(t *testing.T) {
	t.Run("eligible_pending_active", func(t *testing.T) {
		x := newNileStandbyFixture(t)
		c := x.coord
		x.refuse(nileTestStandby, p2p.NileSyncNoRequest, true)
		a := c.Poll()
		x.refuse(nileTestStandby, p2p.NileSyncNoRequest, false)
		src := x.source(a.Peer)
		h, err := c.Attach(*a.Choice, src, localHelloFixtureEndpoint(), localHelloStartMillis)
		x.checkLocalHello(h, src, err)
		x.refuse(nileTestStandby, p2p.NileSyncNoRequest, false)
		x.beginHistory(src, 5)
		buffered := x.receiveBlock(src, 4)
		x.refuse(nileTestStandby, p2p.NileSyncNoRequest, false)
		x.buffered(src, 2, 1, buffered)
	})
	t.Run("expired_pending_is_not_processed", func(t *testing.T) {
		x := newNileStandbyFixture(t)
		a := x.coord.Poll()
		x.now = a.Until
		x.refuse(nileTestStandby, p2p.NileSyncNoRequest, false)
		p := x.coord.Poll()
		if p.Stage != p2p.NileSourcePaused || p.Choice != nil || p.Last.Kind != p2p.NileStopLocal {
			t.Fatalf("only driver should process selection expiry: %+v", p)
		}
	})
	t.Run("announcement_and_pause_even_while_all_cool", func(t *testing.T) {
		x := newNileStandbyFixture(t)
		x.coolBoth(x.attachHistory())
		if err := x.coord.StartAnnouncementsWithIdleRecheck(time.Second); err != nil {
			t.Fatal(err)
		}
		x.refuse(nileTestStandby, p2p.NileSyncNoRequest, false)
		x.coord.StopAnnouncements()
		x.refuse(nileTestStandby, p2p.NileSyncNoRequest, false)
		x.coord.Resume()
		x.addC()
	})
	for _, live := range []bool{false, true} {
		mode := "retained_history_handoff"
		if live {
			mode = "retained_live_handoff"
		}
		t.Run(mode, func(t *testing.T) {
			x := newNileHandoffEvidenceFixture(t, live)
			c := x.coord
			wantNileStaticStandbyRefusal(t, c, nileTestStandby, p2p.NileSyncNoRequest)
			x.useIncludedView(t, 44, 2)
			got, err := x.recheck()
			x.wantIncluded(t, got, err)
			c.Resume() // no active exchange, but the verified decision is still retained
			wantNileStaticStandbyRefusal(t, c, nileTestStandby, p2p.NileSyncNoRequest)
			if retained, ok := x.status(); !ok || retained != got {
				t.Fatalf("refused standby lost handoff evidence: %+v", retained)
			}
		})
	}
}

func TestNileStaticStandbyCooldownBoundaryDoesNotRewriteRotation(t *testing.T) {
	for _, mode := range []string{"just_before_due", "exactly_due"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileStandbyFixture(t)
			c := x.coord
			x.coolBoth(x.attachHistory())
			for _, peer := range []string{"", "  ", " fixture-C", "fixture-A"} {
				x.refuse(peer, p2p.NileSyncInvalidPolicy, false)
			}
			due := c.Observe().EarliestRecordedRetry
			if mode == "just_before_due" {
				x.now = due.Add(-time.Nanosecond)
				x.addC()
				x.refuse("fixture-D", p2p.NileSyncNoRequest, true) // C is already an available source
			}
			x.now = due
			if mode == "exactly_due" {
				x.refuse(nileTestStandby, p2p.NileSyncNoRequest, true)
			}
			p := c.Poll()
			if p.Choice == nil || p.Peer != "fixture-A" || p.Until != due.Add(x.opts.Sync.Timeout) ||
				c.Observe().RetryRecords != 2 {
				t.Fatalf("original due source was not handled by normal rotation: %+v", p)
			}
		})
	}
}

func TestNileStaticStandbyFailureUsesExistingCooldown(t *testing.T) {
	x := newNileStandbyFixture(t)
	c := x.coord
	x.coolBoth(x.attachHistory())
	earliest := c.Observe().EarliestRecordedRetry
	x.addC()
	p := c.Poll()
	if p.Choice == nil || p.Peer != nileTestStandby {
		t.Fatalf("expected standby: %+v", p)
	}
	if err := c.ReportConnectionResult(*p.Choice, p2p.NileConnectionResult{
		Peer: p.Peer, Kind: p2p.NileConnectionSourceFailed,
	}); err != nil {
		t.Fatal(err)
	}
	r, s := c.Poll(), c.Observe()
	if r.Choice != nil || r.Stage != p2p.NileSourceCooling || r.Until != earliest ||
		s.RetryRecords != 3 || s.EarliestRecordedRetry != earliest || s.Last.Kind != p2p.NileStopConnectFailed ||
		s.Last.Source.Peer != nileTestStandby {
		t.Fatalf("C failure rewrote cooldown or auto-selected: %+v, %+v", r, s)
	}
	x.now = earliest
	if r = c.Poll(); r.Choice == nil || r.Peer != "fixture-A" {
		t.Fatalf("A did not recover on its original deadline after C failed: %+v", r)
	}
}

func TestNileStaticStandbyCapacityIncludesExistingSources(t *testing.T) {
	x := newSourceFixture(t, 2)
	peers := make([]string, 15)
	for i := range peers {
		peers[i] = fmt.Sprintf("fixture-%02d", i)
	}
	c, err := p2p.NewNileSourceCoordinator(peers, x.opts, func() time.Time { return x.f.now },
		func() (p2p.NileHelloChainView, error) { x.acquired++; return x.current, nil })
	if err != nil {
		t.Fatal(err)
	}
	x.coord = c
	fail := func(peer string) {
		choice := x.choose(t, peer)
		if err := c.ReportConnectionResult(choice, p2p.NileConnectionResult{
			Peer: peer, Kind: p2p.NileConnectionSourceFailed,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, peer := range peers {
		fail(peer)
	}
	if err := c.AddStaticStandby(nileTestStandby); err != nil {
		t.Fatal(err)
	}
	fail(nileTestStandby)
	wantNileStaticStandbyRefusal(t, c, "fixture-overflow", p2p.NileSyncInvalidPolicy)
	if p := c.Observe(); p.RetryRecords != 16 || p.Stage != p2p.NileSourceCooldownRecorded ||
		p.Last.Source.Peer != nileTestStandby || x.acquired != 0 || c.Poll().Choice != nil {
		t.Fatalf("17th source changed saturated rotation: %+v", p)
	}
}

func TestNileStaticStandbyCannotClearDiscreditedRevision(t *testing.T) {
	x := newNileTailRevisionFixture(t)
	c := x.coord
	a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
	x.begin(t, a, 1, true)
	x.discredit(t, a)
	x.current = x.viewAt(42)
	c.Resume()
	a = x.attach(t, x.choose(t, a.Peer), 19).Source
	if err := c.Disconnect(a); err != nil {
		t.Fatal(err)
	}
	b := x.choose(t, "fixture-B")
	if err := c.ReportConnectionResult(b, p2p.NileConnectionResult{Peer: b.Peer, Kind: p2p.NileConnectionSourceFailed}); err != nil {
		t.Fatal(err)
	}
	if err := c.AddStaticStandby(nileTestStandby); err != nil {
		t.Fatal(err)
	}
	choice := x.choose(t, nileTestStandby)
	x.current = x.viewAt(41)
	hello, err := c.Attach(choice, p2p.NileSyncSource{Peer: nileTestStandby, Connection: 31},
		localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileViewError(t, err, p2p.NileInvalidLocalView, p2p.NileInspectLocalView)
	if hello != nil || !strings.Contains(err.Error(), "height 3 in revision 41") ||
		c.Observe().RetryRecords != 2 || c.Observe().Stage != p2p.NileSourcePaused {
		t.Fatalf("standby forgot the local contradiction or cooled C: %+v, %+v, %v", hello, c.Observe(), err)
	}
	x.current = x.viewAt(43)
	c.Resume()
	fresh := x.attach(t, x.choose(t, nileTestStandby), 41).Source
	x.begin(t, fresh, 0, false)
	requireSourceFetch(t, c, fresh, x.inventory, [][32]byte{x.next.ID})
	wantNileKeepaliveRejected(t, c, a, x.raw, p2p.NileSyncWrongSource)
	takeNileTailInventoryCandidate(t, x.sourceFixture, fresh, x.raw, x.next)
}
