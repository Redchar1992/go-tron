package p2p_test

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func TestNileSourceCoordinatorConnectionFailureSwitchesBeforeAttach(t *testing.T) {
	x := newSourceFixture(t, 1)
	c, f := x.coord, x.f
	av := x.current
	aBefore, aIndex, aBodies := av.local, maps.Clone(av.history), maps.Clone(av.bodies)
	a := x.choose(t, "fixture-A")
	waitA := c.Poll()
	f.now = waitA.Until.Add(-time.Nanosecond)
	cause := errors.New("fixture transport did not establish the connection")
	failedA := p2p.NileConnectionResult{Peer: a.Peer, Kind: p2p.NileConnectionSourceFailed, Err: cause}

	wrong := failedA
	wrong.Peer = "fixture-B"
	wantNileSyncError(t, c.ReportConnectionResult(a, wrong), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	mutated := a
	mutated.Peer = wrong.Peer
	wantNileSyncError(t, c.ReportConnectionResult(mutated, wrong), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	bad := failedA
	bad.Kind = "success" // successful establishment must go through Attach
	wantNileSyncError(t, c.ReportConnectionResult(a, bad),
		p2p.NileSyncInvalidConnectionResult, p2p.NileIgnoreSyncMessage)
	if r := c.Poll(); r != waitA {
		t.Fatalf("ignored results changed the pending selection: before=%+v after=%+v", waitA, r)
	}
	if err := c.ReportConnectionResult(a, failedA); err != nil {
		t.Fatal(err)
	}
	wantNileSyncError(t, c.ReportConnectionResult(a, failedA),
		p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	b := x.choose(t, "fixture-B") // same clock tick, before A's deadline
	waitB := c.Poll()
	wantLast := p2p.NileSourceOutcome{Kind: p2p.NileStopConnectFailed, Stage: p2p.NileSourceConnecting,
		Source: p2p.NileSyncSource{Peer: a.Peer}, Err: cause}
	if waitB.Source != (p2p.NileSyncSource{}) || waitB.Last != wantLast ||
		waitB.Progress != (p2p.NileFetchProgress{}) || x.acquired != 0 || len(av.reads) != 0 {
		t.Fatalf("failed attempt manufactured a connection, chain view, or progress: %+v, views=%d", waitB, x.acquired)
	}
	wantNileSyncError(t, c.ReportConnectionResult(a, failedA),
		p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	staleHello, err := c.Attach(a, p2p.NileSyncSource{Peer: a.Peer, Connection: 17},
		localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	if r := c.Poll(); staleHello != nil || r != waitB || x.acquired != 0 {
		t.Fatalf("late A callback disturbed B: %+v, views=%d", r, x.acquired)
	}

	// The fixture operator establishes a new trusted view after B's selection.
	x.current = newLocalHelloView(f.ids, 1, 2, 2)
	x.current.current, x.current.local.Revision = 42, 42
	bBefore, bIndex, bBodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
	missing, err := c.Attach(b, p2p.NileSyncSource{Peer: b.Peer}, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
	if missing != nil || x.acquired != 0 {
		t.Fatal("B was allowed to start without a new caller-supplied credential")
	}
	helloB := x.attach(t, b, 94)
	requireLocalHelloWire(t, helloB.Message, localHelloFixtureEndpoint(), f.ids, 1, 2, 2)
	wantNileSyncError(t, c.ReportConnectionResult(b, p2p.NileConnectionResult{Peer: b.Peer, Kind: failedA.Kind}),
		p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	if r := c.Poll(); r.Stage != p2p.NileSourceHello || r.Source != helloB.Source || r.Last != wantLast {
		t.Fatalf("pre-attach result displaced an established B connection: %+v", r)
	}
	anchor := p2p.NileChainPoint{Number: 2, ID: f.ids[2]}
	summary, err := c.Receive(helloB.Source, sourcePeerHello(t).Message)
	if err != nil || summary.Summary == nil || summary.Fetch != nil ||
		summary.Summary.Source != helloB.Source || summary.Summary.ViewRevision != 42 ||
		!slices.Equal(decodeNileSummary(t, summary.Summary.Message), []p2p.NileChainPoint{anchor}) {
		t.Fatalf("B did not start from the new canonical view: %+v, %v", summary, err)
	}
	fetch := requireSourceFetch(t, c, helloB.Source, f.reply(2, 3), f.ids[3:])
	wire3 := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
	if r, err := c.Receive(helloB.Source, wire3); err != nil || r != (p2p.NileSourceMessages{}) {
		t.Fatalf("receive B's candidate: %+v, %v", r, err)
	}
	batch, err := c.TakeBatch(helloB.Source)
	if err != nil || batch == nil || batch.Source != helloB.Source || batch.ViewRevision != 42 ||
		batch.Anchor != anchor || len(batch.Blocks) != 1 || batch.Blocks[0].Number != 3 ||
		batch.Blocks[0].ID != f.ids[3] || !bytes.Equal(batch.Blocks[0].Payload, wire3[1:]) {
		t.Fatalf("B candidate not bound to the new canonical anchor: %+v, %v", batch, err)
	}
	repeated, err := c.TakeBatch(helloB.Source)
	wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	r := c.Poll()
	if repeated != nil || r.Stage != p2p.NileSourceConsumer || r.Choice != nil ||
		r.Progress.BufferedBytes != 0 || !r.Progress.AwaitingConsumer || x.acquired != 1 {
		t.Fatalf("B candidates not one-shot: %+v, report=%+v, views=%d", repeated, r, x.acquired)
	}
	if av.local != aBefore || !maps.Equal(av.history, aIndex) || !maps.Equal(av.bodies, aBodies) ||
		x.current.local != bBefore || !maps.Equal(x.current.history, bIndex) || !maps.Equal(x.current.bodies, bBodies) {
		t.Fatal("canonical view changed during a pre-attach failover or candidate handoff")
	}
	t.Logf("choices=A/B views=%d handoffs=1 failed_peer=%s failed_connection=0 B_fetch=%x anchor=#2/%x candidate=#3/%x; "+
		"before/after A=%s B=%s index/body unchanged; awaiting consumer, not executed",
		x.acquired, waitB.Last.Source.Peer, fetch.Message, anchor.ID, batch.Blocks[0].ID,
		nileViewSummary(aBefore), nileViewSummary(bBefore))
}

func TestNileSourceCoordinatorConnectionFailuresCooldownAndRecover(t *testing.T) {
	x := newSourceFixture(t, 2)
	c, f := x.coord, x.f
	a := x.choose(t, "fixture-A")
	failedA := p2p.NileConnectionResult{Peer: a.Peer, Kind: p2p.NileConnectionSourceFailed}
	earliest := f.now.Add(x.opts.Cooldown)
	if err := c.ReportConnectionResult(a, failedA); err != nil {
		t.Fatal(err)
	}
	b := x.choose(t, "fixture-B")
	f.now = f.now.Add(x.opts.Sync.Timeout / 2)
	failedB := p2p.NileConnectionResult{Peer: b.Peer, Kind: p2p.NileConnectionSourceFailed}
	if err := c.ReportConnectionResult(b, failedB); err != nil {
		t.Fatal(err)
	}
	if r := c.Poll(); r.Stage != p2p.NileSourceCooling || r.Choice != nil || !r.Until.Equal(earliest) ||
		r.Last.Kind != p2p.NileStopConnectFailed || r.Last.Source != (p2p.NileSyncSource{Peer: b.Peer}) ||
		x.acquired != 0 {
		t.Fatalf("two failures did not yield the earliest cooldown: %+v", r)
	}
	f.now = earliest.Add(-time.Nanosecond)
	if r := c.Poll(); r.Stage != p2p.NileSourceCooling || r.Choice != nil || !r.Until.Equal(earliest) {
		t.Fatalf("a source was selected before cooldown ended: %+v", r)
	}
	f.now = earliest
	fresh := x.choose(t, a.Peer)
	// Same peer name is not enough; the first A ticket is already retired.
	wantNileSyncError(t, c.ReportConnectionResult(a, failedA),
		p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	wantNileSyncError(t, c.ReportConnectionResult(b, failedB),
		p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	hello := x.attach(t, fresh, 19)
	requireLocalHelloWire(t, hello.Message, localHelloFixtureEndpoint(), f.ids, 0, 1, 2)
	if r := c.Poll(); r.Stage != p2p.NileSourceHello || r.Source != hello.Source || x.acquired != 1 {
		t.Fatalf("first due source did not recover with an independent connection: %+v, views=%d", r, x.acquired)
	}
	t.Logf("choices=A/B/A recovered at earliest=%s views=%d handoffs=0", earliest.UTC().Format(time.RFC3339Nano), x.acquired)
}

func TestNileSourceCoordinatorLocalConnectionResultsDoNotCool(t *testing.T) {
	// The same diagnostic text can accompany any caller-reported outcome.
	cause := errors.New("fixture connection refused")
	for _, tc := range []struct {
		result p2p.NileConnectionResultKind
		stop   p2p.NileSourceStop
	}{
		{p2p.NileConnectionNotAttempted, p2p.NileStopConnectNotAttempted},
		{p2p.NileConnectionCancelled, p2p.NileStopCancelled},
		{p2p.NileConnectionLocalResource, p2p.NileStopConnectLocalResource},
		{p2p.NileConnectionUnknown, p2p.NileStopConnectUnknown},
	} {
		t.Run(string(tc.result), func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c := x.coord
			a := x.choose(t, "fixture-A")
			result := p2p.NileConnectionResult{Peer: a.Peer, Kind: tc.result, Err: cause}
			if err := c.ReportConnectionResult(a, result); err != nil {
				t.Fatal(err)
			}
			want := p2p.NileSourceOutcome{Kind: tc.stop, Stage: p2p.NileSourceConnecting,
				Source: p2p.NileSyncSource{Peer: a.Peer}, Err: cause}
			if r := c.Poll(); r.Stage != p2p.NileSourcePaused || r.Choice != nil || r.Last != want {
				t.Fatalf("local connection outcome treated as a source failure: %+v", r)
			}
			c.Resume()
			x.choose(t, a.Peer) // no cooldown or implicit switch to B
			wantNileSyncError(t, c.ReportConnectionResult(a, result),
				p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if r := c.Poll(); r.Stage != p2p.NileSourceConnecting || r.Choice != nil ||
				r.Last != want || x.acquired != 0 {
				t.Fatalf("stale local outcome retired the new choice: %+v, views=%d", r, x.acquired)
			}
			t.Logf("choices=A/A result=%s stop=%s views=%d handoffs=0", tc.result, tc.stop, x.acquired)
		})
	}
}

func TestNileSourceCoordinatorLateConnectionResultIsNotSourceFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset time.Duration
	}{
		{"at_deadline", 0},
		{"past_deadline", time.Nanosecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c := x.coord
			a := x.choose(t, "fixture-A")
			x.f.now = c.Poll().Until.Add(tc.offset)
			result := p2p.NileConnectionResult{Peer: a.Peer, Kind: p2p.NileConnectionSourceFailed}
			wantNileSyncError(t, c.ReportConnectionResult(a, result),
				p2p.NileSyncTimedOut, p2p.NileIgnoreSyncMessage)
			r := c.Poll()
			if r.Stage != p2p.NileSourcePaused || r.Choice != nil || r.Last.Kind != p2p.NileStopLocal ||
				r.Last.Stage != p2p.NileSourceConnecting || r.Last.Source != (p2p.NileSyncSource{Peer: a.Peer}) {
				t.Fatalf("late report cooled A instead of local expiry: %+v", r)
			}
			c.Resume()
			x.choose(t, a.Peer)
			wantNileSyncError(t, c.ReportConnectionResult(a, result),
				p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if r := c.Poll(); r.Stage != p2p.NileSourceConnecting || r.Choice != nil || x.acquired != 0 {
				t.Fatalf("expired report carried forward: %+v, views=%d", r, x.acquired)
			}
			t.Logf("choices=A/A report at deadline+%s ignored; expiry local; views=%d handoffs=0", tc.offset, x.acquired)
		})
	}
}

func TestNileSourceCoordinatorNoConnectionReportStillWaitsLocally(t *testing.T) {
	x := newSourceFixture(t, 2)
	c, f := x.coord, x.f
	for i := 0; i < 3; i++ {
		choice := x.choose(t, "fixture-A")
		// The pre-existing Disconnect API requires a connected source.
		wantNileSyncError(t, c.Disconnect(p2p.NileSyncSource{Peer: choice.Peer}),
			p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
		wait := c.Poll()
		if wait.Stage != p2p.NileSourceConnecting || wait.Choice != nil || x.acquired != 0 {
			t.Fatalf("unreported selection did not wait locally: %+v", wait)
		}
		f.now = wait.Until
		out := c.Poll()
		if out.Stage != p2p.NileSourcePaused || out.Choice != nil || out.Last.Kind != p2p.NileStopLocal ||
			out.Last.Source != (p2p.NileSyncSource{Peer: choice.Peer}) {
			t.Fatalf("lack of a connection report cooled a source: %+v", out)
		}
		c.Resume()
	}
	t.Logf("choices=A/A/A with no connection report; acquisitions=%d handoffs=0", x.acquired)
}
