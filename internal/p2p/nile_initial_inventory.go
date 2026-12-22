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
	view := &nileSummaryView{NileChainView: a.view, pinned: pinned}
	candidate, err := AdmitNileHello(hello, view)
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
		case !nileLocalIDAt(id, n) ||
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
	return append([]byte{nileSyncBlockChain}, payload...), nil
}

func (a *nileSyncAttempt) checkInventory(message []byte) (*NileInitialFetchPlan, error) {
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
	anchor, ok := nileInventoryPoint(inv.Ids[0])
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
		p, ok := nileInventoryPoint(item)
		if !ok || p.Number != want {
			return nil, bad("expected one complete ID at height %d", want)
		}
		ids = append(ids, PeerBlock{Number: p.Number, ID: hex.EncodeToString(p.ID[:])})
	}
	if len(ids) == 0 || anchor.Number+afterAnchor+inv.RemainNum <= a.local.Head.Number {
		return nil, nileSyncReject(NileSyncNoProgress, NileSelectAnotherPeer, "inventory does not extend the local head")
	}
	return &NileInitialFetchPlan{
		Source: a.source, ViewRevision: a.local.Revision, Anchor: anchor, IDs: ids, Remaining: inv.RemainNum,
	}, nil
}

func nileInventoryPoint(p *core.ChainInventory_BlockId) (NileChainPoint, bool) {
	if p == nil || p.Number < 0 || len(p.Hash) != block.HashLen {
		return NileChainPoint{}, false
	}
	id := [block.HashLen]byte(p.Hash)
	return NileChainPoint{Number: p.Number, ID: id}, nileLocalIDAt(id, p.Number)
}
