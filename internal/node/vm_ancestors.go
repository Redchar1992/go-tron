package node

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// vmAncestors is local to one candidate block (or one simulation) under
// chainMu. During a fork switch or journal replay Khaos.Head can already be
// the END of the suffix. Start at this block's exact parent instead. Never
// re-enter BlockByNumber (wrong branch, and would re-lock the manager).
func (m *Manager) vmAncestors(number int64, parentID []byte) func(int64) ([32]byte, bool, error) {
	next := bytes.Clone(parentID)
	var ids [][block.HashLen]byte // newest first; at most 256, allocated on first use
	return func(height int64) ([32]byte, bool, error) {
		if height < 0 || height >= number || number-height > 256 {
			return [32]byte{}, false, errors.New("outside execution history window")
		}
		for n := number - 1 - int64(len(ids)); n >= height; n-- {
			if len(next) != block.HashLen || block.NumberFromID(next) != n {
				return [32]byte{}, false, fmt.Errorf("missing or invalid parent ID at #%d", n)
			}
			id := [block.HashLen]byte(next)
			parent, err := m.vmParentLink(n, id)
			if err != nil {
				return [32]byte{}, false, fmt.Errorf("ancestor #%d %x: %w", n, id, err)
			}
			ids = append(ids, id)
			next = bytes.Clone(parent)
		}
		// Neither a cache miss nor db.ErrNotFound certifies that the
		// reference repository explicitly returned a null capsule.
		return ids[number-1-height], false, nil
	}
}

// Resolve only by the ID committed to by the next newer header. An ID's
// eight-byte height prefix alone is not a proof of membership.
func (m *Manager) vmParentLink(height int64, id [block.HashLen]byte) ([]byte, error) {
	if id == [block.HashLen]byte{} {
		return nil, errors.New("zero block ID")
	}
	if height == 0 && m.vmGenesisID != [block.HashLen]byte{} {
		if id != m.vmGenesisID {
			return nil, errors.New("conflicting genesis ID")
		}
		return nil, nil // independently verified when seeding the local ledger
	}
	var b *core.Block
	if retained := m.khaos.Get(id[:]); retained != nil {
		if retained.Num != height || !bytes.Equal(retained.ID, id[:]) {
			return nil, errors.New("inconsistent retained block identity")
		}
		b = retained.Block
	} else {
		if m.checkpointAdmission || m.db.IsCheckpointView() {
			return nil, errors.New("checkpoint history not provided")
		}
		if m.historicalBlock == nil {
			return nil, errors.New("no local block history")
		}
		var err error
		b, err = m.historicalBlock(bytes.Clone(id[:]))
		if err != nil {
			return nil, fmt.Errorf("local history read: %w", err)
		}
	}
	if b.GetBlockHeader().GetRawData() == nil || block.Number(b) != height {
		return nil, errors.New("missing or wrong-height local header")
	}
	got, err := block.ID(b)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(got, id[:]) {
		if m.vmSnapshotID == id && m.khaos.Contains(id[:]) {
			// StartAt pins the identity even when only a synthetic header
			// exists. Its parent field cannot authenticate an older block.
			return nil, nil
		}
		return nil, fmt.Errorf("header ID mismatch: got %x", got)
	}
	return block.ParentHash(b), nil
}
