package p2p

import (
	"encoding/hex"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// From java-tron MessageTypes and Parameter.NetConstants. SYNC is enum 0
// in BlockInventory; the first ID in ChainInventory is the shared anchor.
const (
	nileSyncBlockChain      byte = 0x08
	nileBlockChainInventory byte = 0x09
	nileMaxSummaryIDs            = 30
	nileSyncBatch                = 2000

	// Local limit including the type byte; fits 2,001 IDs of 32 bytes,
	// even with maximal non-negative int64 numbers and protobuf tags.
	nileMaxInventoryBytes = 96 << 10
)

// NileSyncInventorySamplesInconsistent describes temporary source
// suitability, not a protocol violation or a local solid-chain conflict.
const NileSyncInventorySamplesInconsistent NileSyncReason = "inventory_samples_inconsistent"

// NileSyncGuardedTailMismatch describes a source that does not corroborate
// an exact-head guarded extension, not a protocol or finality conflict.
const NileSyncGuardedTailMismatch NileSyncReason = "guarded_tail_mismatch"

// A local summary/lookup contradiction, kept distinct from other invalid
// views so a coordinator can remember only the conflict confirmed by P33.
type nileGuardedTailConflict struct {
	revision uint64
	sampled  NileChainPoint
	reread   [block.HashLen]byte
}

func (e nileGuardedTailConflict) Error() string {
	return fmt.Sprintf("guarded tail canonical ID at height %d in revision %d differs from sent summary: reread %x, summary %x",
		e.sampled.Number, e.revision, e.reread, e.sampled.ID)
}

// Remember precisely the snapshot used by AdmitNileHello. Neither a second
// independently read head nor an externally editable candidate is an input.
type nileSummaryView struct {
	NileChainView
	local  NileChainSnapshot
	pinned *NileChainSnapshot
}

func (v *nileSummaryView) Snapshot() (NileChainSnapshot, error) {
	if v.pinned != nil {
		v.local = *v.pinned
		return v.local, nil
	}
	snapshot, err := v.NileChainView.Snapshot()
	v.local = snapshot
	return snapshot, err
}

func (a *nileSyncAttempt) makeSummary(hello []byte, pinned *NileChainSnapshot) ([]byte, error) {
	net := a.network.withDefaults()
	view := &nileSummaryView{NileChainView: a.view, pinned: pinned}
	candidate, err := AdmitPeerHello(hello, view, net)
	if err != nil {
		return nil, err
	}
	a.local = view.local
	if a.policy.MaxHeight <= a.local.Head.Number {
		return nil, nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView,
			"local height ceiling %d leaves no room above head %d", a.policy.MaxHeight, a.local.Head.Number)
	}
	if candidate.Claims.Head.Number > a.policy.MaxHeight {
		return nil, nileSyncReject(NileSyncHeightLimit, NileSelectAnotherPeer,
			"advertised head %d exceeds local ceiling %d", candidate.Claims.Head.Number, a.policy.MaxHeight)
	}

	inv := &core.BlockInventory{Type: core.BlockInventory_SYNC}
	low, high := candidate.MinAnchor, candidate.MaxAnchor
	for n := low; ; {
		id, found, err := a.view.CanonicalID(a.local.Revision, n)
		switch {
		case err != nil:
			return nil, nileReadError(fmt.Sprintf("read summary block %d", n), err)
		case !found:
			return nil, nileReject(NileMissingHistory, NileInspectLocalView, "no canonical summary block %d", n)
		case !localIDAtFor(id, n, net.GenesisID) ||
			(n == a.local.Solid.Number && id != a.local.Solid.ID) ||
			(n == a.local.Head.Number && id != a.local.Head.ID):
			return nil, nileReject(NileInvalidLocalView, NileInspectLocalView, "canonical summary ID at %d contradicts snapshot", n)
		}

		a.summary = append(a.summary, NileChainPoint{Number: n, ID: id})
		inv.Ids = append(inv.Ids, &core.BlockInventory_BlockId{Hash: id[:], Number: n})
		if n == high {
			break
		}
		if len(a.summary) == nileMaxSummaryIDs-1 {
			n = high // preserve the head even when the gap needs more samples
		} else {
			// java-tron's (high-n+2)/2 step, without overflowing at MaxInt64.
			n += (high-n)/2 + 1
		}
	}
	payload, err := proto.Marshal(inv)
	if err != nil {
		return nil, fmt.Errorf("encode initial Nile summary: %w", err)
	}
	a.peerSolid = candidate.Claims.Solid
	return append([]byte{nileSyncBlockChain}, payload...), nil
}

func (a *nileSyncAttempt) checkInventory(message []byte, requireHead bool) (*NileInitialFetchPlan, error) {
	bad := func(format string, args ...any) error {
		return nileSyncReject(NileSyncBadInventory, NileSelectAnotherPeer, format, args...)
	}
	if len(message) < 2 || len(message) > nileMaxInventoryBytes || message[0] != nileBlockChainInventory {
		return nil, bad("expected one BLOCK_CHAIN_INVENTORY of 2..%d bytes", nileMaxInventoryBytes)
	}
	var inv core.ChainInventory
	if err := (proto.UnmarshalOptions{RecursionLimit: 16}).Unmarshal(message[1:], &inv); err != nil {
		return nil, bad("decode BLOCK_CHAIN_INVENTORY: %v", err)
	}
	if len(inv.Ids) == 0 || len(inv.Ids) > nileSyncBatch+1 {
		return nil, bad("invalid inventory ID count %d", len(inv.Ids))
	}
	if inv.RemainNum < 0 || (inv.RemainNum > 0 && len(inv.Ids) != nileSyncBatch+1) {
		return nil, bad("invalid remaining count %d for %d IDs including anchor", inv.RemainNum, len(inv.Ids))
	}
	net := a.network.withDefaults()
	anchor, ok := inventoryPointFor(inv.Ids[0], net.GenesisID)
	if !ok {
		return nil, bad("invalid anchor ID or height")
	}
	linked := false
	for _, p := range a.summary {
		if anchor == p {
			linked = true
			break
		}
	}
	// The full-ID match also enforces the retained/finalized lower bound
	// and the upper bound at the exact local head used for this request.
	if !linked {
		return nil, nileSyncReject(NileSyncBadAnchor, NileSelectAnotherPeer,
			"anchor %d/%x was not in the sent summary", anchor.Number, anchor.ID)
	}
	afterAnchor := int64(len(inv.Ids) - 1)
	if afterAnchor > a.policy.MaxHeight-anchor.Number ||
		inv.RemainNum > a.policy.MaxHeight-anchor.Number-afterAnchor {
		return nil, nileSyncReject(NileSyncHeightLimit, NileSelectAnotherPeer,
			"anchor %d + %d IDs + %d remaining exceeds local ceiling %d",
			anchor.Number, afterAnchor, inv.RemainNum, a.policy.MaxHeight)
	}

	ids := make([]PeerBlock, 0, afterAnchor)
	for i, item := range inv.Ids[1:] {
		want := anchor.Number + int64(i) + 1 // bounded above before adding
		p, ok := inventoryPointFor(item, net.GenesisID)
		if !ok || p.Number != want {
			return nil, bad("expected one complete ID at height %d", want)
		}
		ids = append(ids, PeerBlock{Number: p.Number, ID: hex.EncodeToString(p.ID[:])})
	}
	// Local consistency policy: a contiguous reply may not contradict its
	// own HELLO at the advertised solid height, including the anchor. The
	// remaining count supplies no IDs; it cannot prove an uncovered claim.
	// Neither a match here nor a previous HELLO freezes the unfinalized tip.
	var listedSolid string
	switch offset := a.peerSolid.Number - anchor.Number; {
	case offset == 0:
		listedSolid = hex.EncodeToString(anchor.ID[:])
	case offset > 0 && offset <= afterAnchor:
		listedSolid = ids[offset-1].ID
	}
	if listedSolid != "" && listedSolid != a.peerSolid.ID {
		return nil, bad("inventory ID at HELLO solid height %d: %s != %s", a.peerSolid.Number, listedSolid, a.peerSolid.ID)
	}
	last := anchor.Number + afterAnchor
	end := last + inv.RemainNum // both additions are bounded by MaxHeight above
	if len(ids) == 0 || end <= a.local.Head.Number {
		return nil, nileSyncReject(NileSyncNoProgress, NileSelectAnotherPeer, "inventory does not extend the local head")
	}
	if requireHead && anchor != a.local.Head {
		return nil, nileSyncReject(NileHistoryGuardAnchor, NileVerifyAncestor, "guarded history requires an exact current-head anchor")
	}
	// java-tron derives the remaining count from the head sampled for
	// this reply, not from its earlier HELLO. If those views cannot
	// support this exchange together, recheck from fresh peer readings.
	if end < a.peerSolid.Number {
		return nil, nileSyncReject(NileSyncInventorySamplesInconsistent, NileSelectAnotherPeer,
			"HELLO solid height %d, inventory last height %d + remaining %d = %d: samples do not support this exchange",
			a.peerSolid.Number, last, inv.RemainNum, end)
	}
	if requireHead && a.local.Solid.Number < a.peerSolid.Number && a.peerSolid.Number < anchor.Number {
		// Only an exact-head guarded extension supplies this comparison.
		// Read the pinned tail now, even if it was sampled in the summary.
		if err := a.checkGuardedTailSolid(); err != nil {
			return nil, err
		}
	}
	return &NileInitialFetchPlan{
		Source: a.source, ViewRevision: a.local.Revision, Anchor: anchor, IDs: ids, Remaining: inv.RemainNum,
	}, nil
}

func (a *nileSyncAttempt) checkGuardedTailSolid() error {
	net := a.network.withDefaults()
	n, revision := a.peerSolid.Number, a.local.Revision
	id, found, err := a.view.CanonicalID(revision, n)
	switch {
	case err != nil:
		return nileReadError(fmt.Sprintf("read guarded tail canonical ID at height %d", n), err)
	case !found:
		return nileReject(NileMissingHistory, NileInspectLocalView, "missing guarded tail canonical ID at height %d in revision %d", n, revision)
	case !localIDAtFor(id, n, net.GenesisID):
		return nileReject(NileInvalidLocalView, NileInspectLocalView, "invalid guarded tail canonical ID %x at height %d in revision %d", id, n, revision)
	}
	// Compare local evidence before attributing any disagreement to the peer.
	// The sent summary is private to this attempt and bounded by nileMaxSummaryIDs.
	for _, point := range a.summary {
		if point.Number == n {
			if point.ID != id {
				return &NileAdmissionError{Reason: NileInvalidLocalView, Next: NileInspectLocalView,
					cause: nileGuardedTailConflict{revision: revision, sampled: point, reread: id}}
			}
			break
		}
	}
	if hex.EncodeToString(id[:]) != a.peerSolid.ID {
		return nileSyncReject(NileSyncGuardedTailMismatch, NileSelectAnotherPeer,
			"HELLO solid at height %d/%s does not match local unfinalized tail %x in revision %d",
			n, a.peerSolid.ID, id, revision)
	}
	return nil
}

func nileInventoryPoint(p *core.ChainInventory_BlockId) (NileChainPoint, bool) {
	return inventoryPointFor(p, NileSyncNetwork().GenesisID)
}

func inventoryPointFor(p *core.ChainInventory_BlockId, genesisID string) (NileChainPoint, bool) {
	if p == nil || p.Number < 0 || len(p.Hash) != block.HashLen {
		return NileChainPoint{}, false
	}
	id := [block.HashLen]byte(p.Hash)
	return NileChainPoint{Number: p.Number, ID: id}, localIDAtFor(id, p.Number, genesisID)
}
