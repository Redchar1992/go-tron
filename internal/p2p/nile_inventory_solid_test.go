package p2p_test

import (
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func assertNileInventoryViewUnchanged(t *testing.T, v *nileAdmissionView, bodies map[int64]bool) {
	t.Helper()
	local, index, available := v.local, maps.Clone(v.history), maps.Clone(bodies)
	t.Cleanup(func() {
		if v.local != local || !maps.Equal(v.history, index) || !maps.Equal(bodies, available) {
			t.Fatalf("inventory exchange wrote to the local view: %s", nileViewSummary(local))
		}
	})
}

func TestNileInventoryBindsAnnouncedSolid(t *testing.T) {
	for _, mode := range []string{"solid_in_suffix", "solid_at_anchor", "unfinalized_head_moves", "other_solid_inside", "other_solid_at_anchor"} {
		t.Run(mode, func(t *testing.T) {
			anchor := int64(1)
			if mode == "solid_at_anchor" || mode == "other_solid_at_anchor" {
				anchor = 2
			}
			x := newSourceFixture(t, anchor)
			c := x.coord
			assertNileInventoryViewUnchanged(t, x.current.nileAdmissionView, x.current.bodies)
			source := x.attach(t, x.choose(t, "fixture-A"), 11).Source
			peer := firstNileHello(t)
			if peer.SolidBlockId.Number != 2 || peer.HeadBlockId.Number != 3 {
				t.Fatal("expected peer HELLO at #3 with solid #2")
			}
			conflict := mode == "other_solid_inside" || mode == "other_solid_at_anchor"
			if conflict {
				peer.SolidBlockId.Hash[31] ^= 1
			}
			if mode == "unfinalized_head_moves" {
				peer.HeadBlockId.Hash[31] ^= 1
			}
			summary, err := c.Receive(source, helloBytes(t, peer))
			if err != nil || summary.Summary == nil || summary.Fetch != nil ||
				!slices.Contains(decodeNileSummary(t, summary.Summary.Message), p2p.NileChainPoint{Number: anchor, ID: x.f.ids[anchor]}) {
				t.Fatalf("ahead peer solid should remain provisional in the HELLO: %+v, %v", summary, err)
			}
			out, err := c.Receive(source, x.f.reply(anchor, 3))
			p := c.Poll()
			t.Logf("%s local=%s anchor=%d/%x hello_solid=2/%x inventory_solid=2/%x hello_head=3/%x inventory_head=3/%x fetch=%t stage=%s next_choice=%t err=%v",
				mode, nileViewSummary(x.current.local), anchor, x.f.ids[anchor], peer.SolidBlockId.Hash, x.f.ids[2], peer.HeadBlockId.Hash, x.f.ids[3],
				out.Fetch != nil, p.Stage, p.Choice != nil, err)
			if conflict {
				if err == nil || out.Fetch != nil || p.Choice == nil || p.Choice.Peer != "fixture-B" {
					t.Fatalf("contradictory solid claim published fetch or did not allow a new source: %+v, %v, %+v", out, err, p)
				}
				wantNileSyncError(t, err, p2p.NileSyncBadInventory, p2p.NileSelectAnotherPeer)
				if p.Last.Kind != p2p.NileStopSourceRejected || p.Last.Source != source || p.Last.Stage != p2p.NileSourceInventory ||
					p.Progress != (p2p.NileFetchProgress{}) || c.Poll().Choice != nil {
					t.Fatalf("the contradiction was not one rejected source with no fetch: %+v", p)
				}
				return
			}
			if err != nil || out.Fetch == nil || p.Choice != nil ||
				!slices.Equal(decodeNileFetchRequest(t, out.Fetch.Message), x.f.ids[anchor+1:]) {
				t.Fatalf("consistent inventory could not request exact IDs: %+v, %v, %+v", out, err, p)
			}
		})
	}
}

func TestNileInventorySolidBeforeDirectPlanHandoff(t *testing.T) {
	for _, mode := range []string{"anchor_conflict", "interior_conflict", "tail_conflict", "tail_match"} {
		t.Run(mode, func(t *testing.T) {
			f := newNileInitialFixture(t)
			s, source := f.sync, f.source
			peer := firstNileHello(t)
			anchor := int64(1)
			ids := f.ids
			switch mode {
			case "anchor_conflict":
				anchor = 2
				peer.SolidBlockId.Hash[31] ^= 1
			case "interior_conflict":
				peer.SolidBlockId.Hash[31] ^= 1
			case "tail_conflict", "tail_match":
				// A fully solid tip is a legitimate HELLO. Alter only
				// the inventory's last ID, keeping its height valid.
				peer.SolidBlockId = peer.HeadBlockId
				if mode == "tail_conflict" {
					ids[3][31] ^= 1
				}
			}
			assertNileInventoryViewUnchanged(t, f.view.nileAdmissionView, nil)
			hello := helloBytes(t, peer)
			asserted := [32]byte(peer.SolidBlockId.Hash)
			r, err := s.Begin(source, hello, f.view, f.policy)
			if err != nil || r == nil || r.Source != source || r.ViewRevision != f.view.local.Revision ||
				!slices.Contains(decodeNileSummary(t, r.Message), p2p.NileChainPoint{Number: anchor, ID: ids[anchor]}) {
				t.Fatalf("could not build a real summary from HELLO: %+v, %v", r, err)
			}
			if mode == "interior_conflict" {
				// Reuse the received HELLO buffer. The stored claim must
				// still have the original alternate last byte.
				changed := helloBytes(t, firstNileHello(t))
				if len(changed) != len(hello) || slices.Equal(changed, hello) {
					t.Fatal("fixture did not replace the original HELLO bytes")
				}
				copy(hello, changed)
			}
			items := make([]nileWirePoint, 0, 4-anchor)
			for n := anchor; n <= 3; n++ {
				items = append(items, nileWirePoint{number: n, hash: ids[n][:]})
			}
			readAt := len(f.view.reads)
			err = s.ReceiveInventory(source, nileInventoryBytes(items, 0))
			if !slices.Equal(f.view.reads[readAt:], []string{"revision:41"}) {
				t.Fatalf("checking a peer claim treated it as a new local history read: %v", f.view.reads[readAt:])
			}
			t.Logf("%s rev=%d source=%+v anchor=%d/%x claimed_solid=%d/%x listed_solid=%x err=%v requests=0",
				mode, r.ViewRevision, source, anchor, ids[anchor], peer.SolidBlockId.Number, asserted, ids[peer.SolidBlockId.Number], err)
			if mode != "tail_match" {
				wantNileSyncError(t, err, p2p.NileSyncBadInventory, p2p.NileSelectAnotherPeer)
				if !strings.Contains(err.Error(), hex.EncodeToString(asserted[:])) {
					t.Fatal("rejection did not use the original complete HELLO ID")
				}
				plan, planErr := s.TakePlan(source)
				wantNileSyncError(t, planErr, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
				fetch, fetchErr := s.BeginFetch(source, p2p.NileFetchLimits{MaxBlocks: 1})
				wantNileSyncError(t, fetchErr, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
				if plan != nil || fetch != nil {
					t.Fatalf("contradictory inventory escaped through the direct API: %+v or %+v", plan, fetch)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			p, err := s.TakePlan(source)
			want := []p2p.PeerBlock{{Number: 2, ID: hex.EncodeToString(ids[2][:])}, {Number: 3, ID: hex.EncodeToString(ids[3][:])}}
			if err != nil || p == nil || p.Source != source || p.ViewRevision != r.ViewRevision || !slices.Equal(p.IDs, want) {
				t.Fatalf("full matching tail did not hand out one checked inventory: %+v, %v", p, err)
			}
			if again, err := s.TakePlan(source); err == nil || again != nil {
				t.Fatalf("same list reissued: %+v, %v", again, err)
			}
		})
	}
}

func TestNileInventoryUncoveredSolidRemainsAClaim(t *testing.T) {
	t.Run("before_anchor", func(t *testing.T) {
		f := newNileInitialFixture(t)
		f.policy.MaxHeight = 4
		f.view.nileAdmissionView = nileFixtureView(f.ids, 0, 1, 3)
		assertNileInventoryViewUnchanged(t, f.view.nileAdmissionView, nil)
		peer := firstNileHello(t)
		peer.SolidBlockId.Hash[31] ^= 1 // not comparable and not a list entry
		peer.HeadBlockId = syntheticNileHelloID(4)
		f.hello = helloBytes(t, peer)
		f.begin(t)
		id4 := syntheticNileID(4)
		if err := f.sync.ReceiveInventory(f.source, nileInventoryBytes([]nileWirePoint{{3, f.ids[3][:]}, {4, id4[:]}}, 0)); err != nil {
			t.Fatal(err)
		}
		p, err := f.sync.TakePlan(f.source)
		if err != nil || p == nil || p.Anchor.ID != f.ids[3] || p.ViewRevision != f.view.local.Revision ||
			!slices.Equal(p.IDs, []p2p.PeerBlock{{Number: 4, ID: hex.EncodeToString(id4[:])}}) || slices.Contains(f.view.reads, "canonical:2@41") {
			t.Fatalf("claim below the listed anchor influenced the plan or local proof: %+v, %v, reads=%v", p, err, f.view.reads)
		}
		t.Logf("claim outside reply: #2/%x; anchor=3/%x suffix=4/%x local=%s reads=%v", peer.SolidBlockId.Hash, p.Anchor.ID, id4,
			nileViewSummary(f.view.local), f.view.reads)
	})
	t.Run("beyond_inventory_with_remaining", func(t *testing.T) {
		f := newNileInitialFixture(t)
		f.policy.MaxHeight = 2004
		assertNileInventoryViewUnchanged(t, f.view.nileAdmissionView, nil)
		peer := firstNileHello(t)
		peer.SolidBlockId, peer.HeadBlockId = syntheticNileHelloID(2003), syntheticNileHelloID(2004)
		f.hello = helloBytes(t, peer)
		f.begin(t)
		items := make([]nileWirePoint, 2001) // #2 anchor plus the full 2000-ID batch
		items[0], items[1] = nileWirePoint{2, f.ids[2][:]}, nileWirePoint{3, f.ids[3][:]}
		for i := 2; i < len(items); i++ {
			n := int64(i) + 2
			id := syntheticNileID(n)
			items[i] = nileWirePoint{n, id[:]}
		}
		if err := f.sync.ReceiveInventory(f.source, nileInventoryBytes(items, 2)); err != nil {
			t.Fatal(err)
		}
		req, err := f.sync.BeginFetch(f.source, p2p.NileFetchLimits{MaxBlocks: 1})
		if err != nil || req == nil || req.Requested != 1 || req.DeferredIDs != 1999 || req.InventoryRemaining != 2 ||
			!slices.Equal(decodeNileFetchRequest(t, req.Message), [][32]byte{f.ids[3]}) {
			t.Fatalf("a remaining-count claim supplied IDs the peer did not send: %+v, %v", req, err)
		}
		t.Logf("claim not visible in current prefix: #2003/%x; last=2002/%x first_request=3/%x remaining=2 local=%s reads=%v",
			peer.SolidBlockId.Hash, items[2000].hash, f.ids[3], nileViewSummary(f.view.local), f.view.reads)
	})
}

func TestNileInventorySolidSwitchesSourceWithoutReusingClaim(t *testing.T) {
	x := newSourceFixture(t, 2)
	c, f := x.coord, x.f
	assertNileInventoryViewUnchanged(t, x.current.nileAdmissionView, x.current.bodies)
	a := x.attach(t, x.choose(t, "fixture-A"), 11).Source
	peer := firstNileHello(t)
	peer.SolidBlockId.Hash[31] ^= 1
	badHello := helloBytes(t, peer)
	if r, err := c.ReceiveWithKeepalive(a, badHello); err != nil || r.Summary == nil || r.Fetch != nil {
		t.Fatalf("ahead solid did not make it to the provisional stage: %+v, %v", r, err)
	}
	inv := f.reply(2, 3)
	blocked, err := c.ReceiveWithKeepalive(a, inv)
	wantNileSyncError(t, err, p2p.NileSyncBadInventory, p2p.NileSelectAnotherPeer)
	if blocked != (p2p.NileSessionMessages{}) {
		t.Fatalf("A produced work after contradicting its HELLO: %+v", blocked)
	}
	b := x.attach(t, x.choose(t, "fixture-B"), 19).Source
	summary, err := c.ReceiveWithKeepalive(b, f.hello)
	if err != nil || summary.Summary == nil || summary.Summary.Source != b || summary.Fetch != nil ||
		!slices.Equal(decodeNileSummary(t, summary.Summary.Message), []p2p.NileChainPoint{x.current.local.Solid, x.current.local.Head}) {
		t.Fatalf("B did not get a fresh summary on the current local view: %+v, %v", summary, err)
	}
	wantNileKeepaliveRejected(t, c, a, badHello, p2p.NileSyncWrongSource)
	wantNileKeepaliveRejected(t, c, a, inv, p2p.NileSyncWrongSource)
	p := c.Poll()
	if p.Source != b || p.Stage != p2p.NileSourceInventory || p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("A's retired generation displaced B: %+v", p)
	}
	request, err := c.ReceiveWithKeepalive(b, inv)
	if err != nil || request.Fetch == nil || request.Fetch.Source != b || request.Fetch.ViewRevision != x.current.local.Revision ||
		!slices.Equal(decodeNileFetchRequest(t, request.Fetch.Message), [][32]byte{f.ids[3]}) {
		t.Fatalf("B did not request exactly the missing successor: %+v, %v", request, err)
	}
	raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
	wantNileKeepaliveRejected(t, c, a, raw, p2p.NileSyncWrongSource)
	if got, err := c.ReceiveWithKeepalive(b, raw); err != nil || got != (p2p.NileSessionMessages{}) {
		t.Fatalf("B's requested block could not be buffered: %+v, %v", got, err)
	}
	batch, err := c.TakeBatch(b)
	if err != nil || batch == nil || batch.Source != b || batch.Anchor != x.current.local.Head || len(batch.Blocks) != 1 ||
		batch.Blocks[0].ID != f.ids[3] || c.Poll().Progress.BufferedBytes != 0 || x.acquired != 2 {
		t.Fatalf("unexpected checked candidate handoff or retained payload: %+v, %v", batch, err)
	}
	if duplicate, err := c.TakeBatch(b); duplicate != nil || err == nil {
		t.Fatalf("duplicated B's handoff: %+v, %v", duplicate, err)
	}
	t.Logf("A=%+v solid=2/%x B=%+v solid=2/%x actual_anchor=2/%x fetch=%x successor=%x local=%s choices=2 summaries=2 requests=1 handoffs=1",
		a, peer.SolidBlockId.Hash, b, f.ids[2], batch.Anchor.ID, request.Fetch.Message, batch.Blocks[0].ID, nileViewSummary(x.current.local))
}

func TestNileInventorySolidLocalRevisionErrorTakesPriority(t *testing.T) {
	for _, mode := range []string{"revision_changes_before_publish", "revision_read_fails"} {
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c, f := x.coord, x.f
			assertNileInventoryViewUnchanged(t, x.current.nileAdmissionView, x.current.bodies)
			a := x.attach(t, x.choose(t, "fixture-A"), 11).Source
			peer := firstNileHello(t)
			peer.SolidBlockId.Hash[31] ^= 1
			if r, err := c.Receive(a, helloBytes(t, peer)); err != nil || r.Summary == nil {
				t.Fatalf("invalid fixture HELLO: %+v, %v", r, err)
			}
			old := x.current
			reason, action := p2p.NileStaleLocalView, p2p.NileRefreshLocalView
			if mode == "revision_changes_before_publish" {
				old.beforeCheck = func() { old.current++ }
			} else {
				old.beforeCheck = func() { old.revisionErr = errors.New("fixture revision reader unavailable") }
				reason, action = p2p.NileLocalReadFailed, p2p.NileInspectLocalView
			}
			off := len(old.reads)
			out, err := c.Receive(a, f.reply(2, 3)) // otherwise a definite peer contradiction
			wantNileViewError(t, err, reason, action)
			if p := c.Poll(); out != (p2p.NileSourceMessages{}) || p.Stage != p2p.NileSourcePaused ||
				p.Last.Kind != p2p.NileStopLocal || p.Last.Err != err || p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) ||
				!slices.Equal(old.reads[off:], []string{"revision:41"}) {
				t.Fatalf("corrupted local revision evidence punished the peer or published work: %+v, %+v", out, p)
			}
			x.current = newLocalHelloView(f.ids, 0, 1, 2)
			x.current.local.Revision, x.current.current = 42, 42
			assertNileInventoryViewUnchanged(t, x.current.nileAdmissionView, x.current.bodies)
			if p := c.Poll(); p.Choice != nil || len(x.current.reads) != 0 {
				t.Fatal("local error automatically advanced to another source")
			}
			c.Resume()
			fresh := x.attach(t, x.choose(t, a.Peer), 19).Source // same peer is still eligible
			if r, err := c.Receive(fresh, f.hello); err != nil || r.Summary == nil {
				t.Fatalf("fresh connection after local repair could not begin again: %+v, %v", r, err)
			}
			r, err := c.Receive(fresh, f.reply(2, 3))
			if err != nil || r.Fetch == nil || r.Fetch.Source != fresh || r.Fetch.ViewRevision != 42 ||
				!slices.Equal(decodeNileFetchRequest(t, r.Fetch.Message), [][32]byte{f.ids[3]}) || x.acquired != 2 {
				t.Fatalf("after local repair the old claim leaked into the new generation: %+v, %v", r, err)
			}
			t.Logf("%s old=%s checked=%v new=%s old_solid=%x listed_solid=%x choices=2 summaries=2 requests=1 handoffs=0",
				mode, nileViewSummary(old.local), old.reads[off:], nileViewSummary(x.current.local), peer.SolidBlockId.Hash, f.ids[2])
		})
	}
}
