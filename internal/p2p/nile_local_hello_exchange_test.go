package p2p_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func TestNileLocalHelloPairPinsSummaryAndDoesNotPublishFetchedCandidates(t *testing.T) {
	a, b := newNileInitialFixture(t), newNileInitialFixture(t)
	b.source = p2p.NileSyncSource{Peer: "fixture-client-A", Connection: 13}
	b.policy.MaxHeight = 4
	av, bv := newLocalHelloView(a.ids, 0, 1, 2), newLocalHelloView(b.ids, 0, 2, 3)
	before, index, bodies := av.local, maps.Clone(av.history), maps.Clone(av.bodies)
	ae, be := localHelloFixtureEndpoint(), p2p.NileHelloEndpoint{IPv4: "198.51.100.8", Port: 19888, NodeID: []byte("fixture-B")}

	if r, err := a.sync.ReceivePeerHello(a.source, a.hello); r != nil {
		t.Fatalf("summary before preparing local HELLO: %+v", r)
	} else {
		wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	}
	if err := a.sync.PrepareLocalHello(a.source, av, ae, localHelloStartMillis, a.policy); err != nil {
		t.Fatal(err)
	}
	// Preparation copied the supplied bytes; the fixture's input may be reused.
	expected := ae
	expected.NodeID = slices.Clone(ae.NodeID)
	clear(ae.NodeID)
	ae.IPv4 = "192.0.2.99"
	if r, err := a.sync.ReceivePeerHello(a.source, a.hello); r != nil {
		t.Fatalf("summary before handing out local HELLO: %+v", r)
	} else {
		wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	}
	ah, err := a.sync.TakeLocalHello(a.source)
	if err != nil || ah == nil {
		t.Fatalf("local handoff %+v, %v", ah, err)
	}
	bh := takeFixtureLocalHello(t, b, bv, be)
	requireLocalHelloWire(t, ah.Message, expected, a.ids, 0, 1, 2)
	requireLocalHelloWire(t, bh.Message, be, b.ids, 0, 2, 3)
	if out, err := a.sync.TakeLocalHello(a.source); out != nil || err == nil {
		t.Fatalf("handed out local HELLO twice: %+v, %v", out, err)
	}
	wantNileSyncError(t, a.sync.PrepareLocalHello(a.source, av, expected, localHelloStartMillis, a.policy),
		p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)

	// Feed the two independently checked application messages to the peers
	// without any real connection. The ahead side need not start catch-up.
	if r, err := b.sync.ReceivePeerHello(b.source, ah.Message); r != nil {
		t.Fatalf("ahead side requested catch-up: %+v", r)
	} else {
		wantNileViewError(t, err, p2p.NilePeerNotAhead, p2p.NileSelectAnotherPeer)
	}
	clear(ah.Message) // no stored HELLO buffer can influence the summary
	ah.Source.Connection++
	ah.ViewRevision++
	a.now = a.now.Add(a.policy.Timeout / 2)
	req, err := a.sync.ReceivePeerHello(a.source, bh.Message)
	if err != nil || req == nil || req.Source != a.source || req.ViewRevision != before.Revision {
		t.Fatalf("paired summary: %+v, %v", req, err)
	}
	want := []p2p.NileChainPoint{{Number: 1, ID: a.ids[1]}, {Number: 2, ID: a.ids[2]}}
	if got := decodeNileSummary(t, req.Message); !slices.Equal(got, want) {
		t.Fatalf("summary didn't use the advertised local snapshot: got %+v want %+v", got, want)
	}
	wantReads := []string{"snapshot", "canonical:0@41", "canonical:1@41", "canonical:2@41", "bodies:0-2@41",
		"revision:41", "revision:41", "revision:41", "revision:41", "canonical:1@41", "canonical:2@41", "revision:41"}
	if !slices.Equal(av.reads, wantReads) {
		t.Fatalf("paired exchange used another view or unnecessary reads: %v, want %v", av.reads, wantReads)
	}
	t.Logf("ahead side advertises #3, lagging summary selects only #1/%x #2/%x on revision=%d reads=%v",
		a.ids[1], a.ids[2], req.ViewRevision, av.reads)
	if repeat, err := a.sync.ReceivePeerHello(a.source, bh.Message); repeat != nil || err == nil {
		t.Fatalf("second peer HELLO reopened paired summary: %+v, %v", repeat, err)
	}

	// Actually pass through P05, up to an unexecuted #3 on the original
	// connection. Reconnecting can only read the unchanged local view.
	if err := a.sync.ReceiveInventory(a.source, a.reply(1, 3)); err != nil {
		t.Fatal(err)
	}
	fetch := beginNileMultiFetch(t, a, p2p.NileFetchLimits{MaxBlocks: 1})
	if !fetch.Deadline.Equal(ah.Deadline) {
		t.Fatalf("paired handshake changed the original deadline: got %v, want %v", fetch.Deadline, ah.Deadline)
	}
	blocks := nileFetchFixtureBlocks(t)
	for n := int64(2); n <= 3; n++ {
		if ids := decodeNileFetchRequest(t, fetch.Message); !slices.Equal(ids, a.ids[n:n+1]) {
			t.Fatalf("unexpected batch request for %d: %x", n, ids)
		}
		if err := a.sync.ReceiveBlock(a.source, nileFetchWireBlock(t, blocks[n])); err != nil {
			t.Fatal(err)
		}
		batch, err := a.sync.TakeFetchedBlocks(a.source)
		if err != nil || batch == nil || len(batch.Blocks) != 1 || batch.Blocks[0].ID != a.ids[n] {
			t.Fatalf("candidate %d handoff: %+v %v", n, batch, err)
		}
		if n == 2 {
			fetch, err = a.sync.ContinueFetch(a.source, batch.Receipt)
			if err != nil || fetch == nil {
				t.Fatalf("candidate #3 request: %+v %v", fetch, err)
			}
		}
	}
	old := a.source
	a.source.Connection++
	newHello := takeFixtureLocalHello(t, a, av, expected)
	requireLocalHelloWire(t, newHello.Message, expected, a.ids, 0, 1, 2)
	if r, err := a.sync.ReceivePeerHello(old, bh.Message); r != nil {
		t.Fatalf("old connection opened a new exchange: %+v", r)
	} else {
		wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	}
	if av.local != before || !maps.Equal(av.history, index) || !maps.Equal(av.bodies, bodies) {
		t.Fatal("paired exchange/prefetch changed the local chain")
	}
	t.Logf("P05 handed unexecuted candidate #3/%x; new local HELLO still head #2/%x; before=%s after=%s",
		a.ids[3], a.ids[2], nileViewSummary(before), nileViewSummary(av.local))
}

func TestNileLocalHelloStopsOnStaleBinding(t *testing.T) {
	for _, when := range []string{"before_local_handoff", "before_peer_hello", "during_summary_reads", "deadline_at_handoff"} {
		t.Run(when, func(t *testing.T) {
			f := newNileInitialFixture(t)
			view := newLocalHelloView(f.ids, 0, 1, 2)
			before := view.local
			endpoint := localHelloFixtureEndpoint()
			if err := f.sync.PrepareLocalHello(f.source, view, endpoint, localHelloStartMillis, f.policy); err != nil {
				t.Fatal(err)
			}
			switch when {
			case "before_local_handoff", "deadline_at_handoff":
				if when == "deadline_at_handoff" {
					f.now = f.now.Add(f.policy.Timeout)
				} else {
					view.current++
				}
				out, err := f.sync.TakeLocalHello(f.source)
				if out != nil {
					t.Fatalf("expired local advertisement escaped: %+v", out)
				}
				if when == "deadline_at_handoff" {
					wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
				} else {
					wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
				}
			default:
				if out, err := f.sync.TakeLocalHello(f.source); err != nil || out == nil {
					t.Fatalf("expected initial valid handoff: %+v, %v", out, err)
				}
				if when == "before_peer_hello" {
					view.current++
				} else {
					view.bumpOnRead = true
				}
				out, err := f.sync.ReceivePeerHello(f.source, f.hello)
				if out != nil {
					t.Fatalf("stale revision produced summary: %+v", out)
				}
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
			}
			requireNoLocalHelloOrSummary(t, f)
			wantNileSyncError(t, f.sync.PrepareLocalHello(f.source, view, endpoint, localHelloStartMillis, f.policy),
				p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
			if before != view.local {
				t.Fatal("test changed chain snapshot instead of invalidating revision")
			}
			t.Logf("no HELLO/summary for invalidated source=%+v reads=%v current=%d pinned=%d",
				f.source, view.reads, view.current, before.Revision)
		})
	}
}

func TestNileLocalHelloReselectDuringHandoff(t *testing.T) {
	f := newNileInitialFixture(t)
	old := f.source
	next := p2p.NileSyncSource{Peer: "fixture-B", Connection: old.Connection + 1}
	view := newLocalHelloView(f.ids, 0, 1, 2)
	replacement := newLocalHelloView(f.ids, 1, 1, 2)
	endpoint := localHelloFixtureEndpoint()
	if err := f.sync.PrepareLocalHello(old, view, endpoint, localHelloStartMillis, f.policy); err != nil {
		t.Fatal(err)
	}
	view.beforeCheck = func() {
		if err := f.sync.PrepareLocalHello(next, replacement, endpoint, localHelloStartMillis, f.policy); err != nil {
			t.Fatal(err)
		}
	}
	out, err := f.sync.TakeLocalHello(old)
	wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	if out != nil {
		t.Fatal("retired generation still handed out HELLO")
	}
	f.sync.Abandon(old)
	summary, err := f.sync.ReceivePeerHello(old, f.hello)
	wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	if summary != nil {
		t.Fatal("late peer HELLO created summary for replacement")
	}
	out, err = f.sync.TakeLocalHello(next)
	if err != nil || out == nil || out.Source != next {
		t.Fatalf("new source could not hand off HELLO: %+v, %v", out, err)
	}
	requireLocalHelloWire(t, out.Message, endpoint, f.ids, 1, 1, 2)
	summary, err = f.sync.ReceivePeerHello(next, f.hello)
	if err != nil || summary == nil || summary.Source != next ||
		!slices.Equal(decodeNileSummary(t, summary.Message),
			[]p2p.NileChainPoint{{Number: 1, ID: f.ids[1]}, {Number: 2, ID: f.ids[2]}}) {
		t.Fatalf("new source could not use its own snapshot: %+v, %v", summary, err)
	}
	t.Logf("old reads=%v new reads=%v; replaced source=%+v recovered with its own floor=1", view.reads, replacement.reads, next)
}

func TestNileLocalHelloRejectedPeerDoesNotOpenSummary(t *testing.T) {
	f := newNileInitialFixture(t)
	view := newLocalHelloView(f.ids, 0, 1, 2)
	takeFixtureLocalHello(t, f, view, localHelloFixtureEndpoint())
	bad := firstNileHello(t)
	bad.GenesisBlockId.Hash[31] ^= 1
	out, err := f.sync.ReceivePeerHello(f.source, helloBytes(t, bad))
	wantNileViewError(t, err, p2p.NileInvalidHello, p2p.NileSelectAnotherPeer)
	if out != nil {
		t.Fatal("wrong peer genesis opened summary")
	}
	requireNoLocalHelloOrSummary(t, f)
}
