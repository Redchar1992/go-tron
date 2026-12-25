package node

import (
	"fmt"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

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

	head := m.headUnsafe()
	if head == nil || head.Block == nil || len(head.ID) != block.HashLen {
		return p2p.NileChainSnapshot{}, fmt.Errorf("node: manager has no bootstrapped head")
	}
	var zero [block.HashLen]byte
	if m.vmGenesisID == zero {
		return p2p.NileChainSnapshot{}, fmt.Errorf("node: manager has no genesis identity")
	}
	headPoint := p2p.NileChainPoint{Number: head.Num, ID: [block.HashLen]byte(head.ID)}
	// Treat the committed base (head minus uncommitted revocable sessions) as
	// our conservative solid anchor when available; otherwise use genesis or head.
	solidPoint := headPoint
	if applied := int64(len(m.applied)); applied > 0 && head.Num >= applied {
		solidNum := head.Num - applied
		if id, ok, err := v.canonicalIDLocked(solidNum); err == nil && ok {
			solidPoint = p2p.NileChainPoint{Number: solidNum, ID: id}
		}
	}
	return p2p.NileChainSnapshot{
		Revision:  m.chainRevision,
		GenesisID: m.vmGenesisID,
		Lowest:    m.lowestRetained,
		Solid:     solidPoint,
		Head:      headPoint,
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
	if cur == nil || lowest < 0 || head < lowest || cur.Num < head {
		return false, nil
	}
	checkedHistory := false
	for cur != nil && cur.Num > lowest {
		if cur.Block == nil {
			return false, nil
		}
		if cur.Parent != nil {
			cur = cur.Parent
			continue
		}
		parent, err := m.historicalQueryParentUnsafe(cur, checkedHistory)
		if err != nil {
			return false, nil
		}
		cur, checkedHistory = parent, true
	}
	return cur != nil && cur.Num == lowest && cur.Block != nil, nil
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
	if height == 0 && m.vmGenesisID != zero {
		return m.vmGenesisID, true, nil
	}
	checkedHistory := false
	for current != nil {
		if current.Num == height {
			if len(current.ID) != block.HashLen {
				return zero, false, fmt.Errorf("node: invalid block ID length at height %d", height)
			}
			return [block.HashLen]byte(current.ID), true, nil
		}
		if current.Num < height {
			break
		}
		if current.Parent != nil {
			current = current.Parent
			continue
		}
		parent, err := m.historicalQueryParentUnsafe(current, checkedHistory)
		if err != nil {
			return zero, false, nil
		}
		current, checkedHistory = parent, true
	}
	return zero, false, nil
}
