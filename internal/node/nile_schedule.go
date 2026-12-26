package node

import (
	"bytes"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/consensus"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// A truncated imported schedule would lower the denominator in the
// solid-height calculation. Check the actual parent state before replay.
func (m *Manager) validateNileParent(solid int64) error {
	parent := m.headUnsafe()
	if parent == nil {
		return fmt.Errorf("no imported Nile parent")
	}
	raw, err := m.db.Get([]byte(activeScheduleKey))
	if err != nil {
		return fmt.Errorf("Nile schedule: %w", err)
	}
	if len(raw) != consensus.MaxActiveWitnesses*21 {
		return fmt.Errorf("incomplete Nile schedule: %d bytes", len(raw))
	}
	schedule := raw
	latest := make(map[string]int64, consensus.MaxActiveWitnesses)
	for len(raw) > 0 {
		addr := raw[:21]
		if _, seen := latest[string(addr)]; addr[0] != 0x41 || seen {
			return fmt.Errorf("invalid or duplicate Nile witness")
		}
		w, err := m.state.Witnesses.Get(addr)
		if err != nil || !bytes.Equal(w.GetAddress(), addr) || w.LatestBlockNum < 0 || w.LatestBlockNum > parent.Num {
			return fmt.Errorf("invalid active Nile witness at #%d", parent.Num)
		}
		latest[string(addr)] = w.LatestBlockNum
		raw = raw[21:]
	}
	if solid < m.importHeight {
		// A cold native snapshot may record a solid below its own tip.
		// Require the current committee to support that exact watermark
		// and bind its producer rows to the actual retained ancestors.
		// Neither an import manifest nor a file count proves continuity.
		if solid <= 0 || parent.Num-solid >= 1<<16 {
			return fmt.Errorf("Nile solid #%d outside recent history", solid)
		}
		candidate, err := consensus.CheckpointSolidCandidate(m.state, schedule, parent.Num)
		if err != nil {
			return err
		}
		if candidate != solid {
			return fmt.Errorf("Nile solid #%d unsupported by committee threshold #%d", solid, candidate)
		}
		for cur := parent; ; {
			if err := m.requireNileRecent(cur.ID); err != nil {
				return err
			}
			addr := string(cur.Block.GetBlockHeader().GetRawData().GetWitnessAddress())
			if height, ok := latest[addr]; ok {
				if height != cur.Num {
					return fmt.Errorf("Nile producer height #%d disagrees with retained block #%d", height, cur.Num)
				}
				delete(latest, addr)
			}
			if cur.Num == solid {
				break
			}
			prev, err := m.historicalQueryParentUnsafe(cur, cur != parent)
			if err != nil || prev == nil {
				return fmt.Errorf("cannot prove Nile parent of #%d down to #%d: %v", cur.Num, solid, err)
			}
			cur = prev
		}
		for _, height := range latest {
			if height >= solid {
				return fmt.Errorf("missing Nile producer at #%d", height)
			}
		}
		m.lowestRetained = solid
		return nil
	}
	return m.requireNileRecent(parent.ID)
}

func (m *Manager) requireNileRecent(id []byte) error {
	slot, want, err := block.RecentReference(id)
	if err != nil {
		return err
	}
	got, err := m.state.RecentBlock(slot)
	if err != nil || !bytes.Equal(got, want) {
		return fmt.Errorf("missing or incorrect recent-block entry for Nile parent #%d", block.NumberFromID(id))
	}
	return nil
}

// updateNileSchedule runs inside the same revocable session as vote tally.
// The current producer used the parent order. Finality and the next child
// must see the newly elected order.
func (m *Manager) updateNileSchedule() error {
	opt, err := m.state.Properties.RequireInt64("CONSENSUS_LOGIC_OPTIMIZATION")
	if err != nil {
		return err
	}
	if opt != 0 && opt != 1 {
		return fmt.Errorf("invalid CONSENSUS_LOGIC_OPTIMIZATION %d", opt)
	}
	var ranked []*core.Witness
	err = m.state.Witnesses.Each(func(w *core.Witness) error {
		if len(w.Address) != 21 || w.Address[0] != 0x41 || w.VoteCount < 0 {
			return fmt.Errorf("invalid Nile witness during election")
		}
		ranked = append(ranked, w)
		return nil
	})
	if err != nil {
		return err
	}
	if len(ranked) < consensus.MaxActiveWitnesses {
		return fmt.Errorf("incomplete Nile witness election")
	}
	consensus.SortNativeWitnesses(ranked, opt == 1)
	var active []byte
	for i, w := range ranked {
		elected := i < consensus.MaxActiveWitnesses
		if elected {
			active = append(active, w.Address...)
		}
		if w.IsJobs != elected {
			w.IsJobs = elected
			if err := m.state.Witnesses.Put(w); err != nil {
				return err
			}
		}
	}
	return m.db.Put([]byte(activeScheduleKey), active)
}
