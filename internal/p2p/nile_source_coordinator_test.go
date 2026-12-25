package p2p_test

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

type sourceFixture struct {
	f        *nileInitialFixture
	current  *localHelloViewFixture
	opts     p2p.NileSourceOptions
	coord    *p2p.NileSourceCoordinator
	acquired int
}

func newSourceFixture(t *testing.T, height int64) *sourceFixture {
	t.Helper()
	f := newNileInitialFixture(t)
	x := &sourceFixture{f: f, current: newLocalHelloView(f.ids, 0, 1, height),
		opts: p2p.NileSourceOptions{Sync: f.policy, Fetch: p2p.NileFetchLimits{MaxBlocks: 2}, Cooldown: 4 * time.Second}}
	c, err := p2p.NewNileSourceCoordinator([]string{"fixture-A", "fixture-B"}, x.opts,
		func() time.Time { return f.now },
		func() (p2p.NileHelloChainView, error) {
			x.acquired++
			return x.current, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	x.coord = c
	return x
}

func (x *sourceFixture) choose(t *testing.T, peer string) p2p.NileSourceChoice {
	t.Helper()
	first := x.coord.Poll()
	if first.Stage != p2p.NileSourceConnecting || first.Choice == nil || first.Choice.Peer != peer {
		t.Fatalf("want one choice for %s, got %+v", peer, first)
	}
	second := x.coord.Poll()
	if second.Choice != nil || second.Stage != p2p.NileSourceConnecting || second.Peer != peer ||
		!second.Until.Equal(first.Until) {
		t.Fatalf("same poll re-issued source selection: %+v", second)
	}
	return *first.Choice
}

func (x *sourceFixture) attach(t *testing.T, choice p2p.NileSourceChoice, credential uint64) *p2p.NileLocalHello {
	t.Helper()
	source := p2p.NileSyncSource{Peer: choice.Peer, Connection: credential}
	out, err := x.coord.Attach(choice, source, localHelloFixtureEndpoint(), localHelloStartMillis)
	if err != nil || out == nil || out.Source != source || out.ViewRevision != x.current.local.Revision {
		t.Fatalf("attach %+v: %+v, %v", source, out, err)
	}
	return out
}

func sourcePeerHello(t *testing.T) *p2p.NileLocalHello {
	t.Helper()
	f := newNileInitialFixture(t)
	view := newLocalHelloView(f.ids, 0, 2, 3)
	endpoint := p2p.NileHelloEndpoint{IPv4: "198.51.100.18", Port: 19888, NodeID: []byte("fixture-peer")}
	out := takeFixtureLocalHello(t, f, view, endpoint)
	requireLocalHelloWire(t, out.Message, endpoint, f.ids, 0, 2, 3)
	return out
}

func requireSourceFetch(t *testing.T, c *p2p.NileSourceCoordinator, source p2p.NileSyncSource,
	inventory []byte, ids [][32]byte) *p2p.NileFetchRequest {
	t.Helper()
	r, err := c.Receive(source, inventory)
	if err != nil || r.Summary != nil || r.Fetch == nil ||
		r.Fetch.Source != source || !slices.Equal(decodeNileFetchRequest(t, r.Fetch.Message), ids) {
		t.Fatalf("inventory/fetch got %+v, %v, want %x", r, err, ids)
	}
	return r.Fetch
}

func TestNileSourceCoordinatorSilenceRotatesWithoutIncomingEvent(t *testing.T) {
	for _, phase := range []p2p.NileSourceStage{p2p.NileSourceHello, p2p.NileSourceInventory, p2p.NileSourceBlocks} {
		t.Run(string(phase), func(t *testing.T) {
			x := newSourceFixture(t, 1)
			c, f := x.coord, x.f
			av := x.current
			aBefore, aIndex, aBodies := av.local, maps.Clone(av.history), maps.Clone(av.bodies)
			a := x.attach(t, x.choose(t, "fixture-A"), 17)
			requireLocalHelloWire(t, a.Message, localHelloFixtureEndpoint(), f.ids, 0, 1, 1)
			peer := sourcePeerHello(t)
			wire3 := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
			wantAReceived := 0
			if phase != p2p.NileSourceHello {
				summary, err := c.Receive(a.Source, peer.Message)
				want := []p2p.NileChainPoint{{Number: 1, ID: f.ids[1]}}
				if err != nil || summary.Summary == nil ||
					!slices.Equal(decodeNileSummary(t, summary.Summary.Message), want) {
					t.Fatalf("A summary: %+v %v", summary, err)
				}
			}
			if phase == p2p.NileSourceBlocks {
				requireSourceFetch(t, c, a.Source, f.reply(1, 3), f.ids[2:])
				// A gives only the later requested block, then stops replying.
				if r, err := c.Receive(a.Source, wire3); err != nil || r != (p2p.NileSourceMessages{}) {
					t.Fatalf("A partial block progress: %+v %v", r, err)
				}
				wantAReceived = 1
			}

			// No Receive, Disconnect or Cancel drives this timeout.
			f.now = a.Deadline.Add(-time.Nanosecond)
			oldReport := c.Poll()
			if oldReport.Stage != phase || oldReport.Source != a.Source ||
				oldReport.Choice != nil || oldReport.Progress.Received != wantAReceived {
				t.Fatalf("switched before the expected stage deadline: %+v", oldReport)
			}
			f.now = a.Deadline
			report := c.Poll()
			if report.Choice == nil || report.Choice.Peer != "fixture-B" ||
				report.Last.Source != a.Source || report.Last.Stage != phase ||
				report.Last.Kind != p2p.NileStopSourceTimeout || report.Progress.Received != 0 {
				t.Fatalf("timer did not retire A and select B exactly at deadline: %+v", report)
			}
			if c.Poll().Choice != nil || x.acquired != 1 {
				t.Fatal("poll retried a choice or acquired B's view before connection")
			}

			// The fixture operator has established a newer trusted local
			// view. The coordinator cannot re-use A's tentative #3.
			x.current = newLocalHelloView(f.ids, 1, 2, 2)
			x.current.current, x.current.local.Revision = 42, 42
			bBefore, bIndex, bBodies := x.current.local, maps.Clone(x.current.history), maps.Clone(x.current.bodies)
			oldCredential := p2p.NileSyncSource{Peer: "fixture-B", Connection: a.Source.Connection}
			hello, err := c.Attach(*report.Choice, oldCredential, localHelloFixtureEndpoint(), localHelloStartMillis)
			wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
			if hello != nil || x.acquired != 1 {
				t.Fatal("re-use of A's connection acquired a view or handed off a HELLO")
			}
			b := x.attach(t, *report.Choice, 94)
			requireLocalHelloWire(t, b.Message, localHelloFixtureEndpoint(), f.ids, 1, 2, 2)
			summary, err := c.Receive(b.Source, peer.Message)
			want := []p2p.NileChainPoint{{Number: 2, ID: f.ids[2]}}
			if err != nil || summary.Summary == nil || summary.Summary.ViewRevision != 42 ||
				!slices.Equal(decodeNileSummary(t, summary.Summary.Message), want) {
				t.Fatalf("B summary inherited old state: %+v %v", summary, err)
			}

			old, err := c.Receive(a.Source, f.reply(2, 3))
			wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if old != (p2p.NileSourceMessages{}) {
				t.Fatal("A inventory leaked a request")
			}
			fetch := requireSourceFetch(t, c, b.Source, f.reply(2, 3), f.ids[3:])
			old, err = c.Receive(a.Source, wire3)
			wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			wantNileSyncError(t, c.Cancel(a.Source), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			wantNileSyncError(t, c.Disconnect(a.Source), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if old != (p2p.NileSourceMessages{}) || c.Poll().Progress.BufferedBytes != 0 {
				t.Fatal("B inherited A's cached block")
			}
			absent, err := c.TakeBatch(b.Source)
			wantNileSyncError(t, err, p2p.NileFetchIncomplete, p2p.NileWaitForBlocks)
			if absent != nil {
				t.Fatal("B had candidate before its own response")
			}
			if _, err := c.Receive(b.Source, wire3); err != nil {
				t.Fatal(err)
			}
			batch, err := c.TakeBatch(b.Source)
			if err != nil || batch == nil || batch.Source != b.Source || batch.ViewRevision != 42 ||
				batch.Anchor.ID != f.ids[2] || len(batch.Blocks) != 1 || batch.Blocks[0].ID != f.ids[3] {
				t.Fatalf("B handoff did not use latest trusted anchor: %+v %v", batch, err)
			}
			next, err := c.Continue(b.Source, batch.Receipt)
			wantNileSyncError(t, err, p2p.NileFetchInventoryExhausted, p2p.NileNeedCheckedInventory)
			if end := c.Poll(); next != nil || end.Stage != p2p.NileSourcePaused || end.Choice != nil ||
				end.Last.Kind != p2p.NileStopInventoryEnd || x.acquired != 2 {
				t.Fatalf("inventory exhaustion spun a new source: %+v", end)
			}
			if av.local != aBefore || !maps.Equal(av.history, aIndex) || !maps.Equal(av.bodies, aBodies) ||
				x.current.local != bBefore || !maps.Equal(x.current.history, bIndex) || !maps.Equal(x.current.bodies, bBodies) {
				t.Fatal("source coordinator changed canonical state")
			}
			t.Logf("silent in %s acquired=2 peer-choices=2 handoffs=1 A_cached=%d bytes -> B_cached=0, B_fetch=%x anchor=#2/%x; "+
				"before/after A=%s B=%s index/body unchanged",
				phase, oldReport.Progress.BufferedBytes, fetch.Message, batch.Anchor.ID,
				nileViewSummary(aBefore), nileViewSummary(bBefore))
		})
	}
}
