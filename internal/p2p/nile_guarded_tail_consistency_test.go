package p2p_test

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestNileGuardedTailSummaryEvidence(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		solid                                  int64
		claimXOR                               byte
		drift, editReply, transition, ordinary bool
		stale, peerMismatch, recover           bool
		localReason                            p2p.NileAdmissionReason
	}{
		{name: "peer_matches_summary", solid: 3, drift: true, localReason: p2p.NileInvalidLocalView},
		{name: "edited_output_cannot_hide_conflict", solid: 3, claimXOR: 1, drift: true, editReply: true,
			transition: true, recover: true, localReason: p2p.NileInvalidLocalView},
		{name: "peer_matches_neither", solid: 3, claimXOR: 2, drift: true, localReason: p2p.NileInvalidLocalView},
		{name: "stale_during_reread_takes_precedence", solid: 3, claimXOR: 1, drift: true, stale: true,
			localReason: p2p.NileStaleLocalView},
		{name: "edited_output_cannot_create_conflict", solid: 3, editReply: true},
		{name: "stable_local_view_preserves_source_unsuitable", solid: 3, claimXOR: 1, peerMismatch: true},
		{name: "unsampled_height_uses_p32_reread", solid: 2, claimXOR: 1, drift: true},
		{name: "ordinary_sync_does_not_reread_tail", solid: 3, claimXOR: 1, drift: true, ordinary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newNileTailInventoryFixture(t, !tc.ordinary, 5)
			c, f, v := x.coord, x.f, x.current
			_, head := nileConsumerNextBlock(t, f.ids)
			v.local.Head, v.history[4], v.bodies[4] = head, head.ID, true
			local := v.local
			block := &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
				Number: 5, ParentHash: slices.Clone(head.ID[:]), TxTrieRoot: make([]byte, 32),
			}}}
			raw, next := nileFetchWireBlock(t, block), p2p.NileChainPoint{Number: 5, ID: nileFetchComputedID(t, block)}
			inventory := nileInventoryBytes([]nileWirePoint{{4, head.ID[:]}, {5, next.ID[:]}}, 0)
			a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
			peer := nileTailInventoryPeer(t, x, tc.solid, next)
			peer.SolidBlockId.Hash[31] ^= tc.claimXOR
			wantSummary := []p2p.NileChainPoint{local.Solid, {Number: 3, ID: f.ids[3]}, head}
			summary := receiveNileTailEvidenceSummary(t, x, a, helloBytes(t, peer), tc.transition, wantSummary)
			initial := v.history[tc.solid]
			later := initial
			if tc.drift {
				later[31] ^= 1 // locally inconsistent read at the same revision, not a new chain
				v.history[tc.solid] = later
			}
			if tc.editReply {
				// The caller owns the returned wire buffer but cannot rewrite
				// which full ID this attempt recorded in its original summary.
				index := bytes.Index(summary.Message, initial[:])
				if index < 0 {
					t.Fatal("fixture did not encode the sampled ID")
				}
				summary.Message[index+31] ^= 1
				edited := slices.Clone(wantSummary)
				edited[1].ID[31] ^= 1
				if !slices.Equal(decodeNileSummary(t, summary.Message), edited) {
					t.Fatal("caller did not mutate the complete ID for the expected height")
				}
			}
			v.bumpOnRead = tc.stale
			assertNileTransitionViewUnchanged(t, v)
			offset := len(v.reads)
			msg, err := c.ReceiveWithKeepalive(a, inventory)
			reads := slices.Clone(v.reads[offset:])
			wantNileTailInventoryReads(t, reads, tc.solid, local.Revision, !tc.ordinary)
			t.Logf("solid_height=%d before=%x reread_fixture=%x peer=%x edited=%t transition=%t reads=%v fetch=%t local=%s",
				tc.solid, initial, later, peer.SolidBlockId.Hash, tc.editReply, tc.transition, reads, msg.Fetch != nil, nileViewSummary(local))
			if v.local != local {
				t.Fatalf("advanced the actual head or solid: %+v", v.local)
			}
			if tc.localReason == "" && !tc.peerMismatch {
				if err != nil || msg.Fetch == nil || msg.Fetch.Source != a || msg.Fetch.ViewRevision != local.Revision ||
					msg.Fetch.Requested != 1 || !slices.Equal(decodeNileFetchRequest(t, msg.Fetch.Message), [][32]byte{next.ID}) {
					t.Fatalf("expected only the original exact-head request for #5, got %+v, %v", msg, err)
				}
				return
			}

			paused := c.Poll()
			if tc.peerMismatch {
				wantNileSyncError(t, err, p2p.NileSyncGuardedTailMismatch, p2p.NileSelectAnotherPeer)
				if msg != (p2p.NileSessionMessages{}) || paused.Last.Kind != p2p.NileStopSourceUnsuitable ||
					paused.Choice == nil || paused.Choice.Peer != "fixture-B" {
					t.Fatalf("stable local evidence should keep the P32 source outcome: %+v, %+v", msg, paused)
				}
				return
			}
			action := p2p.NileInspectLocalView
			if tc.stale {
				action = p2p.NileRefreshLocalView
			}
			wantNileViewError(t, err, tc.localReason, action)
			if !tc.stale {
				for _, info := range []string{"height 3", fmt.Sprintf("revision %d", local.Revision),
					fmt.Sprintf("reread %x", later), fmt.Sprintf("summary %x", initial)} {
					if !strings.Contains(err.Error(), info) {
						t.Fatalf("missing local conflict diagnostic %q: %v", info, err)
					}
				}
			}
			if msg != (p2p.NileSessionMessages{}) || paused.Last.Kind != p2p.NileStopLocal || paused.Last.Err != err ||
				paused.Last.Source != a || paused.Last.Stage != p2p.NileSourceInventory || paused.Stage != p2p.NileSourcePaused ||
				paused.Choice != nil || !paused.Until.IsZero() || paused.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("a local contradiction leaked work or was charged to the source: %+v, %+v", msg, paused)
			}
			h, takeErr := c.TakeGuardedHistoryBatch(a)
			wantNileSyncError(t, takeErr, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			if _, ok := c.GuardedHistoryStatus(); h != nil || ok {
				t.Fatal("local failure left a guarded candidate")
			}
			if !tc.recover {
				f.now = f.now.Add(time.Hour)
			}
			acquired, calls := x.acquired, len(v.reads)
			for i := 0; i < 3; i++ {
				if p := c.Poll(); p != paused || x.acquired != acquired || len(v.reads) != calls {
					t.Fatalf("Poll %d restarted recovery or performed extra reads: %+v", i+1, p)
				}
			}
			t.Logf("polls=3 stage=%s reason=%s acquisitions=%d fetches=0 handoffs=0", paused.Stage, tc.localReason, acquired)
			if tc.recover {
				recoverNileTailSummaryEvidence(t, x, a, wantSummary, inventory, raw, next)
			}
		})
	}
}

func receiveNileTailEvidenceSummary(t *testing.T, x *sourceFixture, source p2p.NileSyncSource, hello []byte,
	transition bool, want []p2p.NileChainPoint) *p2p.NileSummaryRequest {
	t.Helper()
	var summary *p2p.NileSummaryRequest
	if transition {
		out, err := x.coord.ReceiveHistoryHelloForTransition(source, hello)
		if err != nil || out.HeadMatch != nil {
			t.Fatalf("ahead P21 HELLO: %+v, %v", out, err)
		}
		summary = out.Summary
	} else {
		out, err := x.coord.ReceiveWithKeepalive(source, hello)
		if err != nil || out.Fetch != nil || out.History != nil || out.Departure != nil || out.Pong != nil {
			t.Fatalf("ahead HELLO: %+v, %v", out, err)
		}
		summary = out.Summary
	}
	if summary == nil || summary.Source != source || summary.ViewRevision != x.current.local.Revision ||
		!slices.Equal(decodeNileSummary(t, summary.Message), want) {
		t.Fatalf("missing or different full IDs in the original summary: %+v", summary)
	}
	return summary
}

func recoverNileTailSummaryEvidence(t *testing.T, x *sourceFixture, old p2p.NileSyncSource,
	summary []p2p.NileChainPoint, inventory, raw []byte, next p2p.NileChainPoint) {
	t.Helper()
	c := x.coord
	repaired := freshNileHistoryGuardView(x, 42, 0, 1, 3)
	head := summary[len(summary)-1]
	repaired.local.Head, repaired.history[4], repaired.bodies[4] = head, head.ID, true
	x.current = repaired
	assertNileTransitionViewUnchanged(t, repaired)
	if still := c.Poll(); still.Stage != p2p.NileSourcePaused || still.Choice != nil || len(repaired.reads) != 0 {
		t.Fatalf("new local revision caused implicit recovery: %+v", still)
	}
	// At the same instant, the same peer is eligible with a new connection.
	// Any source cooldown that was incorrectly charged would choose B instead.
	c.Resume()
	fresh := x.attach(t, x.choose(t, old.Peer), 31).Source
	beginNileTailInventory(t, x, fresh, nileTailInventoryPeer(t, x, 3, next), false, summary)
	wantNileKeepaliveRejected(t, c, old, inventory, p2p.NileSyncWrongSource)
	offset := len(repaired.reads)
	fetch := requireSourceFetch(t, c, fresh, inventory, [][32]byte{next.ID})
	wantNileTailInventoryReads(t, repaired.reads[offset:], 3, 42, true)
	if fetch.Requested != 1 || fetch.ViewRevision != 42 {
		t.Fatalf("unexpected repaired fetch: %+v", fetch)
	}
	wantNileKeepaliveRejected(t, c, fresh, inventory, p2p.NileSyncNoRequest)
	wantNileKeepaliveRejected(t, c, old, raw, p2p.NileSyncWrongSource)
	takeNileTailInventoryCandidate(t, x, fresh, raw, next)
	t.Logf("repaired=%+v same_peer_no_cooldown=true new_revision=%d head=%d/%x fetches=1 handoffs=1 latest=%d/%x",
		fresh, fetch.ViewRevision, head.Number, head.ID, next.Number, next.ID)
}
