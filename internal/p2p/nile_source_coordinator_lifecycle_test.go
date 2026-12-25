package p2p_test

import (
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func TestNileSourceCoordinatorCoolsBothSourcesAndRestartsOnce(t *testing.T) {
	x := newSourceFixture(t, 2)
	c, f := x.coord, x.f
	firstChoice := x.choose(t, "fixture-A")
	a := x.attach(t, firstChoice, 8)
	f.now = a.Deadline
	b := x.attach(t, x.choose(t, "fixture-B"), 27)
	f.now = b.Deadline
	cooling := c.Poll()
	firstRetry := a.Deadline.Add(x.opts.Cooldown)
	if cooling.Stage != p2p.NileSourceCooling || cooling.Choice != nil || !cooling.Until.Equal(firstRetry) ||
		cooling.Last.Kind != p2p.NileStopSourceTimeout || cooling.Last.Source != b.Source {
		t.Fatalf("no bounded cooling period after both peers timed out: %+v", cooling)
	}
	f.now = firstRetry.Add(-time.Nanosecond)
	if r := c.Poll(); r.Stage != p2p.NileSourceCooling || r.Choice != nil || x.acquired != 2 {
		t.Fatalf("restarted prematurely: %+v", r)
	}
	f.now = firstRetry
	next := x.choose(t, "fixture-A")
	out, err := c.Attach(firstChoice, p2p.NileSyncSource{Peer: "fixture-A", Connection: 101},
		localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	if out != nil || x.acquired != 2 {
		t.Fatal("old selection consumed the recovered slot")
	}
	fresh := x.attach(t, next, 101)
	peer := sourcePeerHello(t)
	wantNileSyncError(t, c.Disconnect(b.Source), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	if r, err := c.Receive(fresh.Source, peer.Message); err != nil || r.Summary == nil {
		t.Fatalf("fresh selected connection could not restart summary: %+v %v", r, err)
	}
	requireSourceFetch(t, c, fresh.Source, f.reply(2, 3), f.ids[3:])
	if _, err := c.Receive(fresh.Source, nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])); err != nil {
		t.Fatal(err)
	}
	batch, err := c.TakeBatch(fresh.Source)
	if err != nil || batch == nil || batch.Source != fresh.Source || batch.Anchor.ID != f.ids[2] || x.acquired != 3 {
		t.Fatalf("recovered candidate: %+v %v", batch, err)
	}
	t.Logf("choices=A/%d B/%d A/%d, two silent failures then cooldown-until=%s, acquires=3 handoffs=1",
		a.Source.Connection, b.Source.Connection, fresh.Source.Connection, firstRetry)
}

func TestNileSourceCoordinatorDoesNotBlamePeerBeforeConnection(t *testing.T) {
	x := newSourceFixture(t, 2)
	c, f := x.coord, x.f
	old := x.choose(t, "fixture-A")
	f.now = c.Poll().Until
	r := c.Poll()
	if r.Stage != p2p.NileSourcePaused || r.Choice != nil || r.Last.Kind != p2p.NileStopLocal ||
		r.Last.Source.Connection != 0 || x.acquired != 0 {
		t.Fatalf("unattached selection became a peer failure: %+v", r)
	}
	c.Resume()
	fresh := x.choose(t, "fixture-A")
	source := p2p.NileSyncSource{Peer: "fixture-A", Connection: 18}
	out, err := c.Attach(old, source, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	if out != nil || x.acquired != 0 || c.Poll().Choice != nil {
		t.Fatal("expired selection acquired a view or disturbed its replacement")
	}
	if h := x.attach(t, fresh, 18); h.Source != source || x.acquired != 1 {
		t.Fatalf("fresh selection could not attach: %+v", h)
	}
	t.Log("unattached selection expired without borrowing a view or cooling peer; explicit resume selected the same peer once")
}

func TestNileSourceCoordinatorLocalFailureDoesNotCoolPeer(t *testing.T) {
	for _, why := range []string{"stale_view_at_deadline", "timely_message_local_read_takes_too_long"} {
		t.Run(why, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c, f := x.coord, x.f
			a := x.attach(t, x.choose(t, "fixture-A"), 1)
			if why == "stale_view_at_deadline" {
				x.current.current++
				f.now = a.Deadline
			} else {
				peer := sourcePeerHello(t)
				x.current.beforeCheck = func() { f.now = a.Deadline }
				out, err := c.Receive(a.Source, peer.Message)
				wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
				if out != (p2p.NileSourceMessages{}) {
					t.Fatal("expired local work published a summary")
				}
			}
			r := c.Poll()
			if r.Stage != p2p.NileSourcePaused || r.Choice != nil || r.Last.Kind != p2p.NileStopLocal || r.Last.Source != a.Source {
				t.Fatalf("local error blamed peer or selected again: %+v", r)
			}
			x.current = newLocalHelloView(f.ids, 1, 2, 2)
			x.current.current, x.current.local.Revision = 42, 42
			c.Resume()
			fresh := x.attach(t, x.choose(t, "fixture-A"), 52)
			if fresh.ViewRevision != 42 || x.acquired != 2 {
				t.Fatal("resume did not acquire the updated view on the same eligible peer")
			}
			requireLocalHelloWire(t, fresh.Message, localHelloFixtureEndpoint(), f.ids, 1, 2, 2)
			t.Logf("local failure same peer resumed without cooldown: old=%+v new=%+v revision=%d cause=%v",
				a.Source, fresh.Source, fresh.ViewRevision, r.Last.Err)
		})
	}
}

func TestNileSourceCoordinatorConsumerWaitIsNotSilence(t *testing.T) {
	for _, handed := range []bool{false, true} {
		name := "batch_complete_not_taken"
		if handed {
			name = "unconfirmed_handoff"
		}
		t.Run(name, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c, f := x.coord, x.f
			peer := sourcePeerHello(t)
			wire3 := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
			load := func(cookie uint64) *p2p.NileLocalHello {
				t.Helper()
				h := x.attach(t, x.choose(t, "fixture-A"), cookie)
				if out, err := c.Receive(h.Source, peer.Message); err != nil || out.Summary == nil {
					t.Fatalf("peer HELLO: %+v %v", out, err)
				}
				requireSourceFetch(t, c, h.Source, f.reply(2, 3), f.ids[3:])
				if _, err := c.Receive(h.Source, wire3); err != nil {
					t.Fatal(err)
				}
				return h
			}
			a := load(1)
			var oldReceipt p2p.NileFetchReceipt
			wantStage := p2p.NileSourceBatch
			if handed {
				b, err := c.TakeBatch(a.Source)
				if err != nil || b == nil {
					t.Fatalf("first handoff: %+v %v", b, err)
				}
				oldReceipt, wantStage = b.Receipt, p2p.NileSourceConsumer
			}
			f.now = a.Deadline.Add(-time.Nanosecond)
			if r := c.Poll(); r.Stage != wantStage || r.Choice != nil {
				t.Fatalf("consumer wait before deadline: %+v", r)
			}
			f.now = a.Deadline
			if r := c.Poll(); r.Stage != p2p.NileSourcePaused || r.Last.Kind != p2p.NileStopConsumer ||
				r.Choice != nil || r.Progress.BufferedBytes != 0 {
				t.Fatalf("producer blamed peer or retained data after consumer timeout: %+v", r)
			}
			c.Resume()
			fresh := load(73)
			b, err := c.TakeBatch(fresh.Source)
			if err != nil || b == nil || b.Source != fresh.Source || b.Anchor.ID != f.ids[2] {
				t.Fatalf("new handoff: %+v %v", b, err)
			}
			if handed {
				r, err := c.Continue(fresh.Source, oldReceipt)
				wantNileSyncError(t, err, p2p.NileFetchBadReceipt, p2p.NileIgnoreSyncMessage)
				if r != nil || c.Poll().Stage != p2p.NileSourceConsumer {
					t.Fatal("old batch receipt damaged new handoff")
				}
			}
			r, err := c.Continue(fresh.Source, b.Receipt)
			wantNileSyncError(t, err, p2p.NileFetchInventoryExhausted, p2p.NileNeedCheckedInventory)
			if end := c.Poll(); r != nil || end.Last.Kind != p2p.NileStopInventoryEnd || end.Choice != nil ||
				end.Stage != p2p.NileSourcePaused {
				t.Fatalf("exhaustion unexpectedly advanced: %+v", end)
			}
			t.Logf("consumer %s timed out without cooling peer; resumed=%+v old=%+v acquired=%d",
				name, fresh.Source, a.Source, x.acquired)
		})
	}
}
