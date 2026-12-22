package p2p_test

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// These three peer claims are all valid syntax. This test intentionally does
// not consult a local chain: the P1 inspector is not a sync admission check.
func TestNileInspectIsNotAdmission(t *testing.T) {
	for _, tc := range []struct {
		name       string
		localRange [3]int64 // lowest, solid, head
		change     func(*core.HelloMessage)
	}{
		{"solid_conflict", [3]int64{0, 2, 2}, func(h *core.HelloMessage) { h.SolidBlockId.Hash[31] ^= 1 }},
		{"peer_floor_above_head", [3]int64{0, 2, 2}, func(h *core.HelloMessage) { h.LowestBlockNum = 3 }},
		{"peer_solid_pruned_locally", [3]int64{3, 3, 3}, func(h *core.HelloMessage) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := firstNileHello(t)
			tc.change(h)
			got, err := p2p.InspectNileHello(helloBytes(t, h))
			if err != nil {
				t.Fatal(err)
			}
			if got.Lowest != h.LowestBlockNum || got.Solid.Number != 2 ||
				got.Solid.ID != hex.EncodeToString(h.SolidBlockId.Hash) || got.Head.Number != 3 {
				t.Fatalf("unexpected claims: %+v", got)
			}
			t.Logf("parsed only: local lowest/solid/head=%v peer=%+v", tc.localRange, *got)
		})
	}
}

// Read IDs as given by the saved public-node responses. Do not rebuild them
// using the same peer parser or block-ID helper under test.
func nileFixtureIDs(t *testing.T) [4][32]byte {
	t.Helper()
	raw, err := os.ReadFile("../genesis/testdata/nile.json")
	if err != nil {
		t.Fatal(err)
	}
	var genesis struct{ BlockID string }
	if err := json.Unmarshal(raw, &genesis); err != nil {
		t.Fatal(err)
	}
	f, err := replay.Load("testdata/nile-first-three.json")
	if err != nil || len(f.Blocks) != 3 {
		t.Fatalf("expected three saved block IDs: %v", err)
	}
	var ids [4][32]byte
	for i, s := range []string{genesis.BlockID, f.Blocks[0].BlockID, f.Blocks[1].BlockID, f.Blocks[2].BlockID} {
		b, err := hex.DecodeString(s)
		if err != nil || len(b) != len(ids[i]) {
			t.Fatalf("invalid saved block ID %d: %q", i, s)
		}
		ids[i] = [32]byte(b)
	}
	return ids
}

type nileAdmissionView struct {
	local       p2p.NileChainSnapshot
	history     map[int64][32]byte
	current     uint64
	reads       []string
	lookedUp    string
	snapshotErr error
	lookupErr   error
	revisionErr error
	bumpOnRead  bool
}

const nileTestRevision = 41

func nileFixtureView(ids [4][32]byte, lowest, solid, head int64) *nileAdmissionView {
	history := make(map[int64][32]byte)
	for n := lowest; n <= head; n++ {
		history[n] = ids[n]
	}
	return &nileAdmissionView{
		local: p2p.NileChainSnapshot{Revision: nileTestRevision, GenesisID: ids[0], Lowest: lowest,
			Solid: p2p.NileChainPoint{Number: solid, ID: ids[solid]},
			Head:  p2p.NileChainPoint{Number: head, ID: ids[head]}},
		current: nileTestRevision, history: history,
	}
}

func (v *nileAdmissionView) Snapshot() (p2p.NileChainSnapshot, error) {
	v.reads = append(v.reads, "snapshot")
	return v.local, v.snapshotErr
}

func (v *nileAdmissionView) CanonicalID(revision uint64, height int64) ([32]byte, bool, error) {
	v.reads = append(v.reads, fmt.Sprintf("canonical:%d@%d", height, revision))
	if revision != v.current {
		return [32]byte{}, false, p2p.ErrNileViewStale
	}
	if v.lookupErr != nil {
		return [32]byte{}, false, v.lookupErr
	}
	// An attempted read of unfinalized or pruned data is a test failure via
	// the exact call transcript, even if the map happens to contain the row.
	id, found := v.history[height]
	v.lookedUp = "missing"
	if found {
		v.lookedUp = hex.EncodeToString(id[:])
	}
	if v.bumpOnRead {
		v.current++ // simulate a different view becoming current during evaluation
	}
	return id, found, nil
}

func (v *nileAdmissionView) CheckRevision(revision uint64) error {
	v.reads = append(v.reads, fmt.Sprintf("revision:%d", revision))
	if revision != v.current {
		return p2p.ErrNileViewStale
	}
	return v.revisionErr
}

func nileViewSummary(s p2p.NileChainSnapshot) string {
	return fmt.Sprintf("rev=%d lowest=%d solid=%d/%x head=%d/%x",
		s.Revision, s.Lowest, s.Solid.Number, s.Solid.ID, s.Head.Number, s.Head.ID)
}

func TestNileAdmitHello(t *testing.T) {
	ids := nileFixtureIDs(t)
	ioErr := errors.New("fixture index unavailable")
	snapshot := []string{"snapshot"}
	fresh := []string{"snapshot", "revision:41"}
	check2 := []string{"snapshot", "canonical:2@41", "revision:41"}
	read2 := []string{"snapshot", "canonical:2@41"}
	changeSolid := func(h *core.HelloMessage, v *nileAdmissionView) { h.SolidBlockId.Hash[31] ^= 1 }
	for _, tc := range []struct {
		name                 string
		edit                 func(*core.HelloMessage, *nileAdmissionView)
		reason               p2p.NileAdmissionReason
		next                 p2p.NileAdmissionAction
		cause                error
		reads                []string
		matched              bool
		minAnchor, maxAnchor int64
	}{
		{name: "match", reads: check2, matched: true, minAnchor: 2, maxAnchor: 2},
		{name: "solid_conflict", edit: changeSolid, reads: check2,
			reason: p2p.NileSolidConflict, next: p2p.NileSelectAnotherPeer},
		{name: "peer_floor_above_head", edit: func(h *core.HelloMessage, _ *nileAdmissionView) { h.LowestBlockNum = 3 },
			reads: fresh, reason: p2p.NilePeerCannotBridge, next: p2p.NileSelectAnotherPeer},
		{name: "peer_solid_pruned_locally", edit: func(_ *core.HelloMessage, v *nileAdmissionView) {
			*v = *nileFixtureView(ids, 3, 3, 3)
		}, reads: fresh, reason: p2p.NileMissingHistory, next: p2p.NileSelectAnotherPeer},
		{name: "peer_floor_equals_head", edit: func(h *core.HelloMessage, v *nileAdmissionView) {
			*v = *nileFixtureView(ids, 0, 1, 2)
			h.LowestBlockNum, h.SolidBlockId = 2, &core.HelloMessage_BlockId{Number: 1, Hash: ids[1][:]}
		}, reads: []string{"snapshot", "canonical:1@41", "revision:41"}, matched: true, minAnchor: 2, maxAnchor: 2},
		{name: "local_floor_equals_peer_solid", edit: func(_ *core.HelloMessage, v *nileAdmissionView) {
			*v = *nileFixtureView(ids, 2, 2, 2)
		}, reads: check2, matched: true, minAnchor: 2, maxAnchor: 2},
		{name: "compare_older_retained_solid", edit: func(h *core.HelloMessage, _ *nileAdmissionView) {
			h.SolidBlockId = &core.HelloMessage_BlockId{Number: 1, Hash: ids[1][:]}
		}, reads: []string{"snapshot", "canonical:1@41", "revision:41"}, matched: true, minAnchor: 2, maxAnchor: 2},
		{name: "compare_genesis", edit: func(h *core.HelloMessage, v *nileAdmissionView) {
			*v = *nileFixtureView(ids, 0, 0, 0)
			h.SolidBlockId = h.GenesisBlockId
		}, reads: []string{"snapshot", "canonical:0@41", "revision:41"}, matched: true},
		{name: "genesis_mismatch", edit: func(h *core.HelloMessage, _ *nileAdmissionView) { h.GenesisBlockId.Hash[8] ^= 1 },
			reason: p2p.NileInvalidHello, next: p2p.NileSelectAnotherPeer},
		{name: "head_not_ahead", edit: func(_ *core.HelloMessage, v *nileAdmissionView) {
			*v = *nileFixtureView(ids, 0, 2, 3)
		}, reads: check2, reason: p2p.NilePeerNotAhead, next: p2p.NileSelectAnotherPeer},
		{name: "hole_in_retained_history", edit: func(_ *core.HelloMessage, v *nileAdmissionView) { delete(v.history, 2) },
			reads: check2, reason: p2p.NileMissingHistory, next: p2p.NileInspectLocalView},
		{name: "lookup_failed", edit: func(_ *core.HelloMessage, v *nileAdmissionView) { v.lookupErr = ioErr },
			reads: read2, reason: p2p.NileLocalReadFailed, next: p2p.NileInspectLocalView, cause: ioErr},
		{name: "snapshot_failed", edit: func(_ *core.HelloMessage, v *nileAdmissionView) { v.snapshotErr = ioErr },
			reads: snapshot, reason: p2p.NileLocalReadFailed, next: p2p.NileInspectLocalView, cause: ioErr},
		{name: "revision_read_failed", edit: func(_ *core.HelloMessage, v *nileAdmissionView) { v.revisionErr = ioErr },
			reads: check2, reason: p2p.NileLocalReadFailed, next: p2p.NileInspectLocalView, cause: ioErr},
		{name: "wrong_local_genesis", edit: func(_ *core.HelloMessage, v *nileAdmissionView) { v.local.GenesisID[8] ^= 1 },
			reads: snapshot, reason: p2p.NileInvalidLocalView, next: p2p.NileInspectLocalView},
		{name: "floor_excludes_local_solid", edit: func(_ *core.HelloMessage, v *nileAdmissionView) { v.local.Lowest = 3 },
			reads: snapshot, reason: p2p.NileInvalidLocalView, next: p2p.NileInspectLocalView},
		{name: "local_head_below_solid", edit: func(_ *core.HelloMessage, v *nileAdmissionView) {
			v.local.Head = p2p.NileChainPoint{Number: 1, ID: ids[1]}
		}, reads: snapshot, reason: p2p.NileInvalidLocalView, next: p2p.NileInspectLocalView},
		{name: "conflicting_local_tip_ids", edit: func(_ *core.HelloMessage, v *nileAdmissionView) { v.local.Head.ID[31] ^= 1 },
			reads: snapshot, reason: p2p.NileInvalidLocalView, next: p2p.NileInspectLocalView},
		{name: "wrong_index_height", edit: func(_ *core.HelloMessage, v *nileAdmissionView) { v.history[2] = ids[1] },
			reads: check2, reason: p2p.NileInvalidLocalView, next: p2p.NileInspectLocalView},
		{name: "index_disagrees_with_snapshot", edit: func(_ *core.HelloMessage, v *nileAdmissionView) {
			id := ids[2]
			id[31] ^= 1
			v.history[2] = id
		}, reads: check2, reason: p2p.NileInvalidLocalView, next: p2p.NileInspectLocalView},
		{name: "ahead_of_local_head_and_solid", edit: func(h *core.HelloMessage, _ *nileAdmissionView) {
			h.SolidBlockId = h.HeadBlockId
		}, reads: fresh, minAnchor: 2, maxAnchor: 2},
		{name: "ahead_of_solid_within_local_head", edit: func(_ *core.HelloMessage, v *nileAdmissionView) {
			*v = *nileFixtureView(ids, 0, 1, 2)
		}, reads: fresh, minAnchor: 1, maxAnchor: 2},
		{name: "stale_on_lookup", edit: func(_ *core.HelloMessage, v *nileAdmissionView) { v.current++ },
			reads: read2, reason: p2p.NileStaleLocalView, next: p2p.NileRefreshLocalView, cause: p2p.ErrNileViewStale},
		{name: "stale_after_match", edit: func(_ *core.HelloMessage, v *nileAdmissionView) { v.bumpOnRead = true },
			reads: check2, reason: p2p.NileStaleLocalView, next: p2p.NileRefreshLocalView, cause: p2p.ErrNileViewStale},
		{name: "stale_after_conflict", edit: func(h *core.HelloMessage, v *nileAdmissionView) {
			changeSolid(h, v)
			v.bumpOnRead = true
		}, reads: check2, reason: p2p.NileStaleLocalView, next: p2p.NileRefreshLocalView, cause: p2p.ErrNileViewStale},
		{name: "stale_ahead_without_lookup", edit: func(h *core.HelloMessage, v *nileAdmissionView) {
			h.SolidBlockId = h.HeadBlockId
			v.current++
		}, reads: fresh, reason: p2p.NileStaleLocalView, next: p2p.NileRefreshLocalView, cause: p2p.ErrNileViewStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := nileFixtureView(ids, 0, 2, 2)
			hello := firstNileHello(t)
			if tc.edit != nil {
				tc.edit(hello, view)
			}
			before, history := view.local, maps.Clone(view.history)
			beforeCurrent := view.current
			candidate, err := p2p.AdmitNileHello(helloBytes(t, hello), view)
			if !slices.Equal(view.reads, tc.reads) {
				t.Fatalf("reads = %v, want %v (decision: %v)", view.reads, tc.reads, err)
			}
			if before != view.local || !maps.Equal(history, view.history) {
				t.Fatal("evaluation wrote to local chain data")
			}
			t.Logf("before: %s; after: %s; current=%d->%d index_unchanged=true reads=%v looked_up=%s",
				nileViewSummary(before), nileViewSummary(view.local), beforeCurrent, view.current, view.reads, view.lookedUp)
			if tc.reason != "" {
				var reject *p2p.NileAdmissionError
				if candidate != nil || !errors.As(err, &reject) || reject.Reason != tc.reason || reject.Next != tc.next ||
					(tc.cause != nil && !errors.Is(err, tc.cause)) {
					t.Fatalf("want %s/%s with nil candidate: got %+v, %v", tc.reason, tc.next, candidate, err)
				}
				t.Logf("decision=reject next=%s %v", reject.Next, reject)
				return
			}
			claims := p2p.PeerChain{Lowest: hello.LowestBlockNum,
				Solid: p2p.PeerBlock{Number: hello.SolidBlockId.Number, ID: hex.EncodeToString(hello.SolidBlockId.Hash)},
				Head:  p2p.PeerBlock{Number: hello.HeadBlockId.Number, ID: hex.EncodeToString(hello.HeadBlockId.Hash)}}
			if err != nil || candidate == nil || candidate.Claims != claims || candidate.ViewRevision != before.Revision ||
				candidate.PeerSolidMatched != tc.matched || candidate.MinAnchor != tc.minAnchor ||
				candidate.MaxAnchor != tc.maxAnchor || candidate.Next != p2p.NileVerifyAncestor {
				t.Fatalf("unexpected candidate %+v, err %v", candidate, err)
			}
			t.Logf("decision=provisional %+v", *candidate)
		})
	}
}

func TestNileAdmitHelloReselectAfterRejection(t *testing.T) {
	ids := nileFixtureIDs(t)
	view := nileFixtureView(ids, 0, 2, 2)
	h := firstNileHello(t)
	h.SolidBlockId = h.HeadBlockId
	first, err := p2p.AdmitNileHello(helloBytes(t, h), view)
	if err != nil || first == nil || first.PeerSolidMatched {
		t.Fatalf("expected the first (unverified) candidate, got %+v, %v", first, err)
	}
	h.LowestBlockNum = 3
	next, err := p2p.AdmitNileHello(helloBytes(t, h), view)
	var reject *p2p.NileAdmissionError
	if next != nil || !errors.As(err, &reject) || reject.Reason != p2p.NilePeerCannotBridge {
		t.Fatalf("rejection reused the old candidate: %+v, %v", next, err)
	}
	h = firstNileHello(t)
	h.LowestBlockNum = 2
	next, err = p2p.AdmitNileHello(helloBytes(t, h), view)
	if err != nil || next == nil || !next.PeerSolidMatched || next.Claims.Lowest != 2 ||
		next.Claims.Solid.ID != hex.EncodeToString(ids[2][:]) || first.Claims.Solid.ID != hex.EncodeToString(ids[3][:]) {
		t.Fatalf("could not reselect from fresh claims: first=%+v next=%+v err=%v", first, next, err)
	}
	if want := []string{"snapshot", "revision:41", "snapshot", "revision:41", "snapshot", "canonical:2@41", "revision:41"}; !slices.Equal(view.reads, want) {
		t.Fatalf("reselection reads = %v, want %v", view.reads, want)
	}
	t.Logf("unverified solid=%d -> reject %s (nil) -> matched solid=%d; reads=%v local=%s",
		first.Claims.Solid.Number, reject.Reason, next.Claims.Solid.Number, view.reads, nileViewSummary(view.local))
}
