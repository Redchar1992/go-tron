package node

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const nileSolidProperty = "LATEST_SOLIDIFIED_BLOCK_NUM"

// managerNileView adapts Manager to p2p.NileSyncBackend so live Nile peer sync
// reads revision-pinned canonical snapshots and commits blocks serially through
// Manager.PushBlock.
type managerNileView struct {
	m *Manager
}

// NileSyncView returns a live NileSyncBackend backed by this Manager.
func (m *Manager) NileSyncView() p2p.NileSyncBackend {
	return &managerNileView{m: m}
}

func (v *managerNileView) Snapshot() (p2p.NileChainSnapshot, error) {
	m := v.m
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()

	return v.snapshotLocked()
}

// On a lost write acknowledgement neither the old nor the new in-memory
// cursor can determine the durable decision. Reopen before another batch.
func (m *Manager) stopNileOnWriteError(err error) {
	if m.nileLedger && err != nil {
		m.nileWriteErr = err
		m.chainRevision++
	}
}

// The height, its canonical ID, the ledger tip and its rollback boundary
// must all describe the same revision. A disk flush proves no DPoS votes.
func (v *managerNileView) snapshotLocked() (p2p.NileChainSnapshot, error) {
	m := v.m
	var empty p2p.NileChainSnapshot
	if m.nileWriteErr != nil {
		return empty, fmt.Errorf("node: reopen Nile ledger after uncertain write: %w", m.nileWriteErr)
	}
	head, err := m.localLedgerHeadLocked()
	if err != nil {
		return empty, err
	}
	if head == nil || hex.EncodeToString(m.vmGenesisID[:]) != config.NileGenesisID {
		return empty, errors.New("node: no verified Nile ledger")
	}
	if err := m.requireLocalTxIndex(head); err != nil {
		return empty, err
	}
	solid, err := m.state.Properties.RequireInt64(nileSolidProperty)
	if err != nil {
		return empty, fmt.Errorf("node: read Nile solid: %w", err)
	}
	if m.nileLedger && m.lowestRetained == 0 && solid != 0 {
		return empty, errors.New("node: no Nile committee for a non-genesis solid")
	}
	base := head.Num - int64(len(m.applied))
	// Only the original import can have a proven read-only prefix below
	// its base. Every base subsequently written here needs a covering
	// solid after journal recovery, regardless of previously retained IDs.
	coldBase := base == m.importHeight && m.lowestRetained < m.importHeight
	if m.lowestRetained < 0 || base < max(m.lowestRetained, m.importHeight) ||
		solid < m.lowestRetained || (solid < base && !coldBase) || solid > head.Num || m.db.Depth() != len(m.applied) {
		return empty, fmt.Errorf("node: inconsistent Nile lowest/base/solid/head %d/%d/%d/%d", m.lowestRetained, base, solid, head.Num)
	}
	id, ok, err := v.canonicalIDLocked(solid)
	if err != nil {
		return empty, fmt.Errorf("node: read Nile solid #%d: %w", solid, err)
	}
	if !ok {
		return empty, fmt.Errorf("node: missing Nile solid #%d", solid)
	}
	return p2p.NileChainSnapshot{
		Revision:  m.chainRevision,
		GenesisID: m.vmGenesisID,
		Lowest:    m.lowestRetained,
		Solid:     p2p.NileChainPoint{Number: solid, ID: id},
		Head:      p2p.NileChainPoint{Number: head.Num, ID: [block.HashLen]byte(head.ID)},
	}, nil
}

func (v *managerNileView) CanonicalID(revision uint64, height int64) ([block.HashLen]byte, bool, error) {
	m := v.m
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()

	if m.chainRevision != revision {
		return [block.HashLen]byte{}, false, p2p.ErrNileViewStale
	}
	return v.canonicalIDLocked(height)
}

func (v *managerNileView) CheckRevision(revision uint64) error {
	m := v.m
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()

	if m.chainRevision != revision {
		return p2p.ErrNileViewStale
	}
	return nil
}

func (v *managerNileView) HasRetainedBlocks(revision uint64, lowest, head int64) (bool, error) {
	m := v.m
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()

	if m.chainRevision != revision {
		return false, p2p.ErrNileViewStale
	}
	cur := m.headUnsafe()
	if cur == nil || lowest < m.lowestRetained || head < lowest || cur.Num < head {
		return false, nil
	}
	_, ok, err := v.canonicalIDLocked(lowest)
	return ok, err
}

func (v *managerNileView) PushBlock(b *core.Block) error {
	return v.m.PushBlock(b)
}

func (v *managerNileView) canonicalIDLocked(height int64) ([block.HashLen]byte, bool, error) {
	m := v.m
	var zero [block.HashLen]byte
	if height < 0 {
		return zero, false, nil
	}
	current := m.headUnsafe()
	if current == nil || height > current.Num {
		return zero, false, nil
	}
	if height == 0 && m.lowestRetained > 0 && m.vmGenesisID != zero {
		// The separately verified genesis is an identity, not a retention claim.
		return m.vmGenesisID, true, nil
	}
	if height < m.lowestRetained {
		return zero, false, nil
	}
	checkedHistory := false
	for current != nil {
		if current.Block == nil || block.Number(current.Block) != current.Num || len(current.ID) != block.HashLen {
			return zero, false, errInvalidHistoricalQueryParent
		}
		if current == m.headUnsafe() || current.Num == height {
			id, err := block.ID(current.Block)
			if err != nil || !bytes.Equal(id, current.ID) {
				return zero, false, errInvalidHistoricalQueryParent
			}
		}
		if current.Num == height {
			if height == 0 && !bytes.Equal(current.ID, m.vmGenesisID[:]) {
				return zero, false, errInvalidHistoricalQueryParent
			}
			return [block.HashLen]byte(current.ID), true, nil
		}
		if current.Parent != nil {
			if current.Parent.Num != current.Num-1 || !bytes.Equal(block.ParentHash(current.Block), current.Parent.ID) {
				return zero, false, errInvalidHistoricalQueryParent
			}
			current = current.Parent
			continue
		}
		if m.verifiedCanonicalIDs != nil && m.historicalBlock != nil && current.Num-height > 64 {
			if id, ok := m.verifiedCanonicalIDs[height]; ok {
				b, err := m.historicalBlock(id[:])
				if err != nil {
					return zero, false, err
				}
				if b == nil || block.Number(b) != height {
					return zero, false, errInvalidHistoricalQueryParent
				}
				gotID, err := block.ID(b)
				if err != nil || !bytes.Equal(gotID, id[:]) {
					return zero, false, errInvalidHistoricalQueryParent
				}
				return id, true, nil
			}
		}
		parent, err := m.historicalQueryParentUnsafe(current, checkedHistory)
		if err != nil {
			return zero, false, err
		}
		current, checkedHistory = parent, true
	}
	return zero, false, fmt.Errorf("node: gap in retained Nile history at #%d", height)
}
