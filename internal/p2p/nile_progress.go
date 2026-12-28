package p2p

import (
	"bytes"
	"encoding/hex"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func requireNilePoint(view NileChainView, revision uint64, point NileChainPoint) error {
	return requirePointFor(view, revision, point, NileSyncNetwork().GenesisID)
}

func requirePointFor(view NileChainView, revision uint64, point NileChainPoint, genesisID string) error {
	id, found, err := view.CanonicalID(revision, point.Number)
	if err != nil {
		return err
	}
	if !found || id != point.ID || !localIDAtFor(id, point.Number, genesisID) {
		return fmt.Errorf("canonical ID mismatch at #%d", point.Number)
	}
	return nil
}

// PushBlock may return nil for a duplicate or a shorter branch. Validate
// the entire linkage before the first write. After the last write prove
// the common ancestor and every selected ID at one fresh revision. On any
// error discard this plan, even if a prefix was durably committed.
func (c *NileSyncClient) applyNileBatch(before NileChainSnapshot, anchor NileChainPoint, blocks []*core.Block) (NileChainSnapshot, error) {
	var empty NileChainSnapshot
	net := c.cfg.Network.withDefaults()
	if err := before.validateFor(net); err != nil {
		return empty, err
	}
	if len(blocks) == 0 || anchor.Number < before.Solid.Number || anchor.Number > before.Head.Number {
		return empty, fmt.Errorf("invalid %s batch anchor #%d", net.Name, anchor.Number)
	}
	if err := requirePointFor(c.backend, before.Revision, anchor, net.GenesisID); err != nil {
		return empty, err
	}
	points := make([]NileChainPoint, 1, len(blocks)+1)
	points[0] = anchor
	skip := 0
	for i, b := range blocks {
		prev := points[i]
		h := block.Number(b)
		if h != prev.Number+1 || h > c.cfg.MaxHeight || !bytes.Equal(block.ParentHash(b), prev.ID[:]) {
			return empty, fmt.Errorf("unlinked Nile batch at #%d", h)
		}
		id, err := block.ID(b)
		if err != nil || len(id) != block.HashLen {
			return empty, fmt.Errorf("invalid Nile block ID at #%d", h)
		}
		p := NileChainPoint{Number: h, ID: [block.HashLen]byte(id)}
		points = append(points, p)
		if h <= before.Head.Number && i == skip {
			old, ok, err := c.backend.CanonicalID(before.Revision, h)
			if err != nil {
				return empty, err
			}
			if !ok {
				return empty, fmt.Errorf("missing Nile ancestor #%d", h)
			}
			if old == p.ID {
				skip++
			}
		}
	}
	tip := points[len(points)-1]
	if tip.Number <= before.Head.Number {
		return empty, fmt.Errorf("Nile batch does not advance head #%d", before.Head.Number)
	}
	if err := c.backend.CheckRevision(before.Revision); err != nil {
		return empty, err
	}
	for _, b := range blocks[skip:] {
		if err := c.backend.PushBlock(b); err != nil {
			return empty, fmt.Errorf("apply Nile block #%d: %w", block.Number(b), err)
		}
	}
	after, err := c.backend.Snapshot()
	if err != nil {
		return empty, err
	}
	if err := after.validateFor(net); err != nil {
		return empty, err
	}
	if after.Revision == before.Revision || after.Head != tip || after.Solid.Number < before.Solid.Number || after.Lowest > anchor.Number {
		return empty, fmt.Errorf("unconfirmed %s batch ending at #%d", net.Name, tip.Number)
	}
	for _, p := range points {
		if err := requirePointFor(c.backend, after.Revision, p, net.GenesisID); err != nil {
			return empty, err
		}
	}
	if err := c.backend.CheckRevision(after.Revision); err != nil {
		return empty, err
	}
	return after, nil
}

// Initial attachment requires an exact match. A catch-up reply may
// already extend beyond the peer's earlier HELLO. Both advertised IDs
// must then lie on the branch just committed by this connection.
func (c *NileSyncClient) liveAnchor(peer PeerChain, progress *NileChainSnapshot) (NileChainSnapshot, error) {
	net := c.cfg.Network.withDefaults()
	local, err := c.backend.Snapshot()
	if err != nil {
		return NileChainSnapshot{}, err
	}
	if err := local.validateFor(net); err != nil {
		return NileChainSnapshot{}, err
	}
	if progress != nil && local != *progress {
		return NileChainSnapshot{}, ErrNileViewStale
	}
	if peer.Head.Number == local.Head.Number {
		if err := checkPeerAtHeadFor(peer, local, c.backend, net); err != nil {
			return NileChainSnapshot{}, err
		}
	} else {
		if progress == nil || peer.Head.Number > local.Head.Number {
			return NileChainSnapshot{}, fmt.Errorf("peer head #%d does not match local #%d", peer.Head.Number, local.Head.Number)
		}
		for _, p := range []PeerBlock{peer.Solid, peer.Head} {
			id, ok, err := c.backend.CanonicalID(local.Revision, p.Number)
			if err != nil {
				return NileChainSnapshot{}, err
			}
			if !ok || p.Number < local.Lowest || hex.EncodeToString(id[:]) != p.ID {
				return NileChainSnapshot{}, fmt.Errorf("peer HELLO conflicts with local block #%d", p.Number)
			}
		}
	}
	if err := c.backend.CheckRevision(local.Revision); err != nil {
		return NileChainSnapshot{}, err
	}
	return local, nil
}
