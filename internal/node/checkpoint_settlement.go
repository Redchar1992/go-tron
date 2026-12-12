package node

import (
	"encoding/hex"
	"fmt"
	"maps"
	"slices"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/consensus"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/state"
)

type CheckpointSettlement struct {
	Permissions *actuator.BlockPermissions `json:"transactionPermissions"`
	HashHistory *CheckpointHistoryWrite    `json:"hashHistory,omitempty"`
	// This checks the parent and Go result against observed producers, not a child snapshot.
	ProductionWindowsMatched bool                        `json:"productionWindowsMatched,omitempty"`
	Rewards                  *actuator.CheckpointRewards `json:"rewards"`
	Stats                    *consensus.CheckpointStats  `json:"statistics"`
}

// Proposals corroborate native properties; they never supply missing state.
func (s *CheckpointSettlement) matches(p replay.WirePolicy) bool {
	r := s.Rewards
	return r.Delegated == (p.ChangeDelegation == 1) &&
		r.Optimized == (p.ConsensusLogicOptimization == 1) &&
		r.ProducerSun == p.WitnessPayPerBlock &&
		(r.Standby == 0 || r.StandbyBudgetSun == p.Witness127PayPerBlock)
}

func (m *Manager) settleCheckpoint(h *core.BlockHeaderRaw, p block.InclusionPolicy) (*CheckpointSettlement, error) {
	rewards, err := actuator.SettleCheckpointRewards(m.state, h.WitnessAddress, p.Optimized)
	if err != nil {
		return nil, err
	}
	raw, err := m.db.Get([]byte(activeScheduleKey))
	if err != nil {
		return nil, err
	}
	stats, err := consensus.RecordCheckpointSlots(m.state, raw, h, p.ParentMS, p.Optimized, p.AfterMaintenance)
	if err != nil {
		return nil, err
	}
	return &CheckpointSettlement{Rewards: rewards, Stats: stats}, nil
}

// Compare after execution, using separate views of the unchanged parent and
// the block session. Never populate missing witness rows from inferred turns.
func verifyProductionWindow(st *state.State, window *replay.ProductionWindow) error {
	if window == nil || len(window.Latest) != consensus.MaxActiveWitnesses {
		return fmt.Errorf("incomplete production window")
	}
	solid, err := st.Properties.RequireInt64("LATEST_SOLIDIFIED_BLOCK_NUM")
	if err != nil {
		return err
	}
	if solid != window.SolidHeight {
		return fmt.Errorf("solid height %d, inferred %d", solid, window.SolidHeight)
	}
	ring, err := st.DB.Get([]byte("p/BLOCK_FILLED_SLOTS"))
	if err != nil {
		return err
	}
	if string(ring) != window.FilledSlots {
		return fmt.Errorf("filled slots disagree with gap-free headers")
	}
	for _, key := range slices.Sorted(maps.Keys(window.Latest)) {
		want := window.Latest[key]
		addr, err := hex.DecodeString(key)
		if err != nil {
			return err
		}
		w, err := st.Witnesses.Get(addr)
		if err != nil {
			return err
		}
		if w.LatestBlockNum != want.Height || w.LatestSlotNum != want.Slot {
			return fmt.Errorf("production for %s differs from header %d slot %d", key, want.Height, want.Slot)
		}
	}
	return nil
}
