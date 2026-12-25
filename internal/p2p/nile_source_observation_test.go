package p2p_test

import (
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

type nileObservationCalls struct {
	clock, acquire, snapshot, canonical, revision, retained, diagnostic int
}

type nileObservationView struct {
	p2p.NileHelloChainView
	calls *nileObservationCalls
}

func (v nileObservationView) Snapshot() (p2p.NileChainSnapshot, error) {
	v.calls.snapshot++
	return v.NileHelloChainView.Snapshot()
}

func (v nileObservationView) CanonicalID(rev uint64, number int64) ([32]byte, bool, error) {
	v.calls.canonical++
	return v.NileHelloChainView.CanonicalID(rev, number)
}

func (v nileObservationView) CheckRevision(rev uint64) error {
	v.calls.revision++
	return v.NileHelloChainView.CheckRevision(rev)
}

func (v nileObservationView) HasRetainedBlocks(rev uint64, low, high int64) (bool, error) {
	v.calls.retained++
	return v.NileHelloChainView.HasRetainedBlocks(rev, low, high)
}

type nileObservationDriverStep struct {
	stage    p2p.NileSourceStage
	source   p2p.NileSyncSource
	peer     string
	choice   string
	until    time.Time
	progress p2p.NileFetchProgress
	last     p2p.NileObservedSourceOutcome
}

type nileObservationFixture struct {
	*sourceFixture
	t     *testing.T
	read  bool
	calls nileObservationCalls
	trace []nileObservationDriverStep
}

func compareNileObservationRuns(t *testing.T, head int64, scenario func(*nileObservationFixture)) {
	t.Helper()
	var control nileObservationFixture
	for _, mode := range []string{"driver_only", "with_observations"} {
		t.Run(mode, func(t *testing.T) {
			x := &nileObservationFixture{sourceFixture: newSourceFixture(t, head), t: t, read: mode == "with_observations"}
			x.opts.Sync.MaxHeight = 4 // the #3 recovery fixture still has room for a successor
			c, err := p2p.NewNileGuardedHistoryCoordinator([]string{"fixture-A", "fixture-B"}, x.opts, func() time.Time {
				x.calls.clock++
				return x.f.now
			}, func() (p2p.NileHelloChainView, error) {
				x.calls.acquire++
				return nileObservationView{x.current, &x.calls}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			x.coord = c
			scenario(x)
			if x.read {
				if !slices.Equal(x.trace, control.trace) || x.calls != control.calls || x.calls.diagnostic != 0 {
					t.Fatalf("observations changed driver trace or callbacks: got %+v %v want %+v %v",
						x.calls, x.trace, control.calls, control.trace)
				}
				t.Logf("driver traces identical (%d Poll calls); observation callback increments all zero, driver calls=%+v", len(x.trace), x.calls)
			} else {
				control = *x
			}
		})
	}
}

func (x *nileObservationFixture) poll() p2p.NileSourceReport {
	r := x.coord.Poll()
	var peer string
	if r.Choice != nil {
		peer = r.Choice.Peer
	}
	x.trace = append(x.trace, nileObservationDriverStep{r.Stage, r.Source, r.Peer, peer, r.Until, r.Progress,
		p2p.NileObservedSourceOutcome{Kind: r.Last.Kind, Source: r.Last.Source, Stage: r.Last.Stage}})
	return r
}

func (x *nileObservationFixture) choice(peer string) p2p.NileSourceReport {
	x.t.Helper()
	first := x.poll()
	if first.Stage != p2p.NileSourceConnecting || first.Choice == nil || first.Choice.Peer != peer {
		x.t.Fatalf("driver did not receive its one-time %s choice: %+v", peer, first)
	}
	again := x.poll()
	if again.Choice != nil || again.Stage != first.Stage || again.Peer != first.Peer || again.Until != first.Until {
		x.t.Fatalf("poll repeated a ticket or rewrote selection: %+v", again)
	}
	return first
}

func (x *nileObservationFixture) want(label string, want p2p.NileSourceObservation) {
	x.t.Helper()
	if !x.read {
		return
	}
	before := x.calls
	for i := 0; i < 3; i++ {
		if got := x.coord.Observe(); got != want || x.calls != before {
			x.t.Fatalf("%s observation %d: got %+v want %+v; callbacks before=%+v after=%+v",
				label, i+1, got, want, before, x.calls)
		} else {
			// Even the full IDs are values: editing a displayed copy must
			// not alter the next view or binding.
			got.ViewHead.ID[31] ^= 1
			got.Anchor.ID[31] ^= 1
			got.Source.Connection++
			if got == want {
				x.t.Fatal("test did not mutate the copy")
			}
		}
	}
	x.t.Logf("%s stage=%s peer=%s source=%+v deadline=%s recorded_retry=%s/%d last=%s view_known=%t revision=%d head=%d/%x anchor_known=%t anchor=%d/%x requested/received/bytes=%d/%d/%d",
		label, want.Stage, want.Peer, want.Source, want.Deadline.UTC(), want.EarliestRecordedRetry.UTC(), want.RetryRecords, want.Last.Kind,
		want.ViewKnown, want.ViewRevision, want.ViewHead.Number, want.ViewHead.ID, want.AnchorKnown, want.Anchor.Number, want.Anchor.ID,
		want.Progress.Requested, want.Progress.Received, want.Progress.BufferedBytes)
}

func nileObservedView(stage p2p.NileSourceStage, source p2p.NileSyncSource,
	local p2p.NileChainSnapshot, deadline time.Time) p2p.NileSourceObservation {
	return p2p.NileSourceObservation{Stage: stage, Source: source, Peer: source.Peer, Deadline: deadline,
		ViewKnown: true, ViewRevision: local.Revision, ViewHead: local.Head}
}

func TestNileSourceObserveHistoryDoesNotDriveSelectionOrExpiry(t *testing.T) {
	for _, stop := range []string{"deadline", "disconnect"} {
		t.Run(stop, func(t *testing.T) {
			compareNileObservationRuns(t, 1, func(x *nileObservationFixture) {
				c, f, local := x.coord, x.f, x.current.local
				x.want("before first dispatch", p2p.NileSourceObservation{Stage: p2p.NileSourceUnscheduled})
				first := x.choice("fixture-A")
				x.want("one choice already handed to driver", p2p.NileSourceObservation{
					Stage: p2p.NileSourceConnecting, Peer: "fixture-A", Deadline: first.Until})
				a := x.attach(x.t, *first.Choice, 9)
				state := nileObservedView(p2p.NileSourceHello, a.Source, local, a.Deadline)
				x.want("bound, waiting for peer HELLO", state)
				peer := sourcePeerHello(x.t).Message
				if out, err := c.ReceiveWithKeepalive(a.Source, peer); err != nil || out.Summary == nil || out.Fetch != nil {
					x.t.Fatalf("historical HELLO: %+v, %v", out, err)
				}
				state.Stage = p2p.NileSourceInventory
				x.want("summary issued, anchor not yet known", state)
				reply := f.reply(1, 3)
				req := requireSourceFetch(x.t, c, a.Source, reply, f.ids[2:])
				state.Stage, state.AnchorKnown, state.Anchor = p2p.NileSourceBlocks, true, local.Head
				state.Progress.Requested = 2
				x.want("one block request for two IDs", state)
				blocks := nileFetchFixtureBlocks(x.t)
				raw2, raw3 := nileFetchWireBlock(x.t, blocks[2]), nileFetchWireBlock(x.t, blocks[3])
				if out, err := c.ReceiveWithKeepalive(a.Source, raw2); err != nil || out != (p2p.NileSessionMessages{}) {
					x.t.Fatalf("historical block #2: %+v, %v", out, err)
				}
				state.Progress.Received, state.Progress.BufferedBytes = 1, len(raw2)
				x.want("partially received", state)
				kind := p2p.NileStopSourceTimeout
				if stop == "deadline" {
					f.now = req.Deadline.Add(-time.Nanosecond)
					x.want("one ns before deadline", state)
					f.now = req.Deadline
					x.want("at deadline, driver not run", state)
					f.now = req.Deadline.Add(time.Nanosecond)
					x.want("after deadline, still the recorded pre-driver buffer", state)
				} else {
					if err := c.Disconnect(a.Source); err != nil {
						x.t.Fatal(err)
					}
					kind = p2p.NileStopSourceDisconnected
				}
				last := p2p.NileObservedSourceOutcome{Kind: kind, Source: a.Source, Stage: p2p.NileSourceBlocks}
				retry := f.now.Add(x.opts.Cooldown)
				if stop == "disconnect" {
					x.want("disconnect already recorded, no backup choice made by reader", p2p.NileSourceObservation{
						Stage: p2p.NileSourceUnscheduled, RetryRecords: 1, EarliestRecordedRetry: retry, Last: last})
				}
				second := x.choice("fixture-B")
				x.want("only driver retired A and selected B", p2p.NileSourceObservation{
					Stage: p2p.NileSourceConnecting, Peer: "fixture-B", Deadline: second.Until,
					RetryRecords: 1, EarliestRecordedRetry: retry, Last: last})
				b := x.attach(x.t, *second.Choice, 19)
				if _, err := c.ReceiveWithKeepalive(b.Source, peer); err != nil {
					x.t.Fatal(err)
				}
				requireSourceFetch(x.t, c, b.Source, reply, f.ids[2:])
				wantNileKeepaliveRejected(x.t, c, a.Source, raw2, p2p.NileSyncWrongSource)
				for _, raw := range [][]byte{raw3, raw2} {
					if _, err := c.ReceiveWithKeepalive(b.Source, raw); err != nil {
						x.t.Fatal(err)
					}
				}
				state = nileObservedView(p2p.NileSourceBatch, b.Source, local, b.Deadline)
				state.Last, state.RetryRecords, state.EarliestRecordedRetry = last, 1, retry
				state.AnchorKnown, state.Anchor = true, local.Head
				state.Progress = p2p.NileFetchProgress{Requested: 2, Received: 2, BufferedBytes: len(raw2) + len(raw3)}
				x.want("complete backup batch, not handed off yet", state)
				h, err := c.TakeGuardedHistoryBatch(b.Source)
				if err != nil || h == nil || len(h.Batch.Blocks) != 2 || h.Batch.Blocks[0].ID != f.ids[2] ||
					h.Batch.Blocks[1].ID != f.ids[3] {
					x.t.Fatalf("backup handoff: %+v, %v", h, err)
				}
				state.Stage, state.Progress = p2p.NileSourceConsumer, p2p.NileFetchProgress{AwaitingConsumer: true}
				x.want("handed off once, no retained block bytes", state)
				if r, ok := c.GuardedHistoryStatus(); !ok || r.Status != p2p.NileHistoryAwaitingResult || r.ViewChecked {
					x.t.Fatalf("passive handoff observations changed the decision: %+v", r)
				}
				r, err := c.RecheckGuardedHistoryResult()
				if err != nil || r.Status != p2p.NileHistoryNeedsRecheck {
					x.t.Fatalf("unresolved read: %+v, %v", r, err)
				}
				state.Stage, state.Deadline, state.Progress = p2p.NileSourceHistoryGuardReview, h.ResultDue, p2p.NileFetchProgress{}
				state.Last = p2p.NileObservedSourceOutcome{Kind: p2p.NileStopHistoryGuardReview, Source: b.Source, Stage: p2p.NileSourceHistoryGuardReview}
				x.want("independent check not yet proof", state)
				c.Resume()
				if p := x.poll(); p.Choice != nil || p.Stage != p2p.NileSourceHistoryGuardReview {
					x.t.Fatalf("unverified handoff let driver escape: %+v", p)
				}
				x.current = freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 3)
				r, err = c.RecheckGuardedHistoryResult()
				if err != nil || r.Status != p2p.NileHistoryIncluded || !r.ViewChecked || r.Local != x.current.local {
					x.t.Fatalf("independent recovery: %+v, %v", r, err)
				}
				state.Stage, state.Deadline, state.Last.Kind = p2p.NileSourcePaused, time.Time{}, p2p.NileStopHistoryGuardVerified
				x.want("verified result, original handoff binding recorded", state)
				c.Resume()
				x.want("resumed but not dispatched", p2p.NileSourceObservation{Stage: p2p.NileSourceUnscheduled,
					Last: state.Last, RetryRecords: 1, EarliestRecordedRetry: retry})
				third := x.choice("fixture-B")
				x.attach(x.t, *third.Choice, 29)
			})
		})
	}
}

type nileObservationDiagnostic struct{ calls *nileObservationCalls }

func (e nileObservationDiagnostic) Error() string {
	e.calls.diagnostic++
	return "test caller diagnostic"
}

func (e nileObservationDiagnostic) Unwrap() error {
	e.calls.diagnostic++
	return nil
}

func TestNileSourceObserveRecordedCooldownWithoutPredictingSource(t *testing.T) {
	compareNileObservationRuns(t, 2, func(x *nileObservationFixture) {
		c, f := x.coord, x.f
		a := x.choice("fixture-A")
		fail := func(p p2p.NileSourceReport) {
			if err := c.ReportConnectionResult(*p.Choice, p2p.NileConnectionResult{Peer: p.Peer,
				Kind: p2p.NileConnectionSourceFailed, Err: nileObservationDiagnostic{&x.calls}}); err != nil {
				x.t.Fatal(err)
			}
		}
		fail(a)
		earliest := f.now.Add(x.opts.Cooldown)
		state := p2p.NileSourceObservation{Stage: p2p.NileSourceUnscheduled, RetryRecords: 1, EarliestRecordedRetry: earliest,
			Last: p2p.NileObservedSourceOutcome{Kind: p2p.NileStopConnectFailed,
				Source: p2p.NileSyncSource{Peer: a.Peer}, Stage: p2p.NileSourceConnecting}}
		x.want("A failed; reader does not nominate B", state)
		b := x.choice("fixture-B")
		f.now = f.now.Add(x.opts.Sync.Timeout / 2)
		fail(b)
		state.Stage, state.RetryRecords, state.Last.Source.Peer = p2p.NileSourceCooldownRecorded, 2, b.Peer
		x.want("two recorded retry times, no current source", state)
		f.now = earliest.Add(-time.Nanosecond)
		if p := x.poll(); p.Stage != p2p.NileSourceCooling || p.Choice != nil || p.Until != earliest {
			x.t.Fatalf("driver before retry boundary: %+v", p)
		}
		f.now = earliest
		x.want("retry time reached, still records only", state)
		retry := x.choice("fixture-A")
		state.Stage, state.Peer, state.Deadline = p2p.NileSourceConnecting, "fixture-A", retry.Until
		x.want("driver alone recovered due source", state)
		x.attach(x.t, *retry.Choice, 21)
	})
}

func TestNileSourceObserveLimitedAnnouncementsAndConsumer(t *testing.T) {
	compareNileObservationRuns(t, 2, func(x *nileObservationFixture) {
		c, f, local := x.coord, x.f, x.current.local
		first := x.choice("fixture-A")
		a := x.attach(x.t, *first.Choice, 9)
		hello := nileAnnouncerHello(x.t, 2)
		match, err := c.ReceiveHistoryHelloForTransition(a.Source, hello)
		if err != nil || match.HeadMatch == nil || match.Summary != nil {
			x.t.Fatalf("same-head comparison: %+v, %v", match, err)
		}
		state := nileObservedView(p2p.NileSourceHeadMatched, a.Source, local, a.Deadline)
		state.Last = p2p.NileObservedSourceOutcome{Kind: p2p.NileStopHeadMatched, Source: a.Source, Stage: p2p.NileSourceHello}
		x.want("same-head history mode choice unconsumed", state)
		idle := 4 * time.Second
		if err := c.StartAnnouncementsFromHeadMatch(*match.HeadMatch, idle); err != nil {
			x.t.Fatal(err)
		}
		state = nileObservedView(p2p.NileSourceAnnouncements, p2p.NileSyncSource{}, local, f.now.Add(idle))
		state.Announcement = true
		state.Last = p2p.NileObservedSourceOutcome{Kind: p2p.NileStopHeadMatched, Source: a.Source, Stage: p2p.NileSourceHeadMatched}
		x.want("limited live window, no source attached", state)
		b := p2p.NileSyncSource{Peer: a.Source.Peer, Connection: 19}
		out := attachNileAnnouncer(x.t, x.sourceFixture, b)
		state.Stage, state.Peer, state.Source, state.Deadline = p2p.NileSourceHello, b.Peer, b, out.Deadline
		state.LiveConnections, state.PendingHellos = 1, 1
		x.want("one live connection, awaiting its HELLO", state)
		admitNileKeepaliveAnnouncer(x.t, x.sourceFixture, b)
		state.Stage, state.Deadline, state.PendingHellos = p2p.NileSourceAnnouncements, f.now.Add(idle), 0
		x.want("live peer admitted, idle deadline retained", state)
		backup := p2p.NileSyncSource{Peer: "fixture-B", Connection: 23}
		second := attachNileAnnouncer(x.t, x.sourceFixture, backup)
		state.Source, state.Peer, state.Deadline = p2p.NileSyncSource{}, "", second.Deadline
		state.LiveConnections, state.PendingHellos = 2, 1
		x.want("two bound connections, no single source designated", state)
		admitNileKeepaliveAnnouncer(x.t, x.sourceFixture, backup)
		state.Deadline, state.PendingHellos = f.now.Add(idle), 0
		x.want("two admitted connections, still no selection", state)
		req := fetchNileAnnouncement(x.t, x.sourceFixture, b, nileAnnouncementWire(1, f.ids[3][:]), f.ids[3])
		state.Stage, state.Deadline = p2p.NileSourceBlocks, req.Deadline
		state.Source, state.Peer = b, b.Peer
		state.AnchorKnown, state.Anchor, state.Progress.Requested = true, local.Head, 1
		x.want("limited announcement fetching", state)
		raw := nileFetchWireBlock(x.t, nileFetchFixtureBlocks(x.t)[3])
		if _, err := c.ReceiveWithKeepalive(b, raw); err != nil {
			x.t.Fatal(err)
		}
		state.Stage, state.Progress.Received, state.Progress.BufferedBytes = p2p.NileSourceBatch, 1, len(raw)
		x.want("live complete before take", state)
		h, err := c.TakeAnnouncedCandidate(b)
		if err != nil || h == nil {
			x.t.Fatalf("live handoff: %+v, %v", h, err)
		}
		state.Stage, state.Deadline = p2p.NileSourceConsumer, h.ResultDue
		state.Progress = p2p.NileFetchProgress{AwaitingConsumer: true}
		x.want("consumer owns body; no buffered bytes", state)
		if r, ok := c.AnnouncementHandoffStatus(); !ok || r.Status != p2p.NileAnnouncementWaitingResult || r.ViewChecked {
			x.t.Fatalf("stored handoff was changed by observation: %+v", r)
		}
		f.now = h.ResultDue
		x.want("consumer due; observer did not expire it", state)
		if r := x.poll(); r.Stage != p2p.NileSourceAnnouncementReview || r.Last.Kind != p2p.NileStopConsumer || r.Choice != nil {
			x.t.Fatalf("driver did not own expiry: %+v", r)
		}
		state.Stage, state.Deadline, state.Progress = p2p.NileSourceAnnouncementReview, time.Time{}, p2p.NileFetchProgress{}
		state.LiveConnections = 0
		state.Last = p2p.NileObservedSourceOutcome{Kind: p2p.NileStopConsumer, Source: b, Stage: p2p.NileSourceAnnouncements}
		x.want("unresolved and retired", state)
		x.current = freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 3)
		r, err := c.RecheckAnnouncementResult()
		if err != nil || r.Status != p2p.NileAnnouncementCanonicalIncluded || !r.ViewChecked || r.Local != x.current.local {
			x.t.Fatalf("canonical successor evidence: %+v, %v", r, err)
		}
		state.Stage, state.Last.Kind = p2p.NileSourcePaused, p2p.NileStopAnnouncementVerified
		x.want("checked resolution kept separate from original binding", state)
		if err := c.StartAnnouncementsWithIdleRecheck(idle); err != nil {
			x.t.Fatal(err)
		}
		state = nileObservedView(p2p.NileSourceAnnouncements, p2p.NileSyncSource{}, x.current.local, f.now.Add(idle))
		state.Announcement = true
		state.Last = p2p.NileObservedSourceOutcome{Kind: p2p.NileStopAnnouncementVerified, Source: b, Stage: p2p.NileSourceAnnouncements}
		x.want("explicit continuation opened on distinct view", state)
		attachNileAnnouncer(x.t, x.sourceFixture, p2p.NileSyncSource{Peer: b.Peer, Connection: 29})
		wantNileKeepaliveRejected(x.t, c, b, raw, p2p.NileSyncWrongSource)
	})
}
