package consensus

import (
	"bytes"
	"fmt"
	"math"
	"slices"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

const filledSlots = 128

type CheckpointStats struct {
	AbsoluteSlot    int64 `json:"absoluteSlot"`
	MissedSlots     int64 `json:"missedSlots"`
	NextFilledIndex int64 `json:"nextFilledIndex"`
	SolidHeight     int64 `json:"solidHeight"`
}

func checkpointWitness(st *state.State, addr []byte) (*core.Witness, error) {
	w, e := st.Witnesses.Get(addr)
	if e != nil {
		return nil, fmt.Errorf("active witness %x: %w", addr, e)
	}
	if !bytes.Equal(addr, w.Address) {
		return nil, fmt.Errorf("active witness address mismatch %x", addr)
	}
	return w, nil
}

// RecordCheckpointSlots mirrors v37 StatisticManager.applyBlock. The schedule
// is the parent's verified order. Two maintenance skips are not missed blocks.
func RecordCheckpointSlots(st *state.State, raw []byte, h *core.BlockHeaderRaw, parentMS int64, optimized, afterMaintenance bool) (*CheckpointStats, error) {
	schedule, err := mainnetSchedule(raw, parentMS, h.Timestamp, optimized, afterMaintenance)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(schedule.producer, h.WitnessAddress) {
		return nil, fmt.Errorf("wrong producer during slot settlement")
	}
	r := &CheckpointStats{AbsoluteSlot: h.Timestamp / mainnetSlotMS, MissedSlots: max(0, schedule.slot-1)}
	// Batch complete rotations. Bound work for extreme gaps; the original
	// scheduled-witness index is signed 32-bit, not unbounded Go arithmetic.
	if schedule.parent+schedule.slot > math.MaxInt32 {
		return nil, fmt.Errorf("unsupported native slot overflow")
	}
	n := int64(len(raw) / 21)
	for i := int64(1); i <= n; i++ {
		idx := (schedule.parent + i) % n
		addr := raw[21*idx : 21*(idx+1)]
		missed := r.MissedSlots / n
		if i <= r.MissedSlots%n {
			missed++
		}
		produced := bytes.Equal(addr, h.WitnessAddress)
		if !produced && missed == 0 {
			continue
		}
		w, err := checkpointWitness(st, addr)
		if err != nil {
			return nil, err
		}
		if w.TotalMissed < 0 || w.TotalMissed > math.MaxInt64-missed || w.TotalProduced < 0 || (produced && w.TotalProduced == math.MaxInt64) {
			return nil, fmt.Errorf("invalid witness counters %x", addr)
		}
		w.TotalMissed += missed
		if produced {
			w.TotalProduced++
			w.LatestBlockNum = h.Number
			w.LatestSlotNum = r.AbsoluteSlot
		}
		if err = st.Witnesses.Put(w); err != nil {
			return nil, err
		}
	}
	ring, err := st.DB.Get([]byte("p/BLOCK_FILLED_SLOTS"))
	if err != nil {
		return nil, err
	}
	if len(ring) != filledSlots || len(bytes.Trim(ring, "01")) != 0 {
		return nil, fmt.Errorf("invalid BLOCK_FILLED_SLOTS")
	}
	index, err := st.Properties.RequireInt64("BLOCK_FILLED_SLOTS_INDEX")
	if err != nil {
		return nil, err
	}
	if index < 0 || index >= filledSlots {
		return nil, fmt.Errorf("invalid BLOCK_FILLED_SLOTS_INDEX %d", index)
	}
	ring = bytes.Clone(ring)
	for j := int64(0); j < min(r.MissedSlots, filledSlots); j++ {
		ring[(index+j)%filledSlots] = '0'
	}
	ring[(index+r.MissedSlots)%filledSlots] = '1'
	r.NextFilledIndex = (index + r.MissedSlots + 1) % filledSlots
	if err = st.DB.Put([]byte("p/BLOCK_FILLED_SLOTS"), ring); err != nil {
		return nil, err
	}
	if err = st.Properties.PutInt64([]byte("BLOCK_FILLED_SLOTS_INDEX"), r.NextFilledIndex); err != nil {
		return nil, err
	}
	return r, nil
}

// AdvanceCheckpointSolid runs after maintenance, using updated active heights.
// A lower candidate does not roll the previous solid block back.
func AdvanceCheckpointSolid(st *state.State, raw []byte, head int64) (int64, error) {
	old, err := st.Properties.RequireInt64("LATEST_SOLIDIFIED_BLOCK_NUM")
	if err != nil {
		return 0, err
	}
	if old < 0 || old >= head {
		return 0, fmt.Errorf("invalid parent solid height %d", old)
	}
	candidate, err := CheckpointSolidCandidate(st, raw, head)
	if err != nil {
		return 0, err
	}
	if candidate < old {
		return old, nil
	}
	return candidate, st.Properties.PutInt64([]byte("LATEST_SOLIDIFIED_BLOCK_NUM"), candidate)
}

// CheckpointSolidCandidate computes the committee threshold without changing
// the ledger. The persisted watermark can be higher after a committee change.
func CheckpointSolidCandidate(st *state.State, raw []byte, head int64) (int64, error) {
	if err := checkScheduleRow(raw); err != nil {
		return 0, err
	}
	var heights []int64
	for i := 0; i < len(raw); i += 21 {
		w, err := checkpointWitness(st, raw[i:i+21])
		if err != nil {
			return 0, err
		}
		if w.LatestBlockNum < 0 || w.LatestBlockNum > head {
			return 0, fmt.Errorf("invalid active witness height %d", w.LatestBlockNum)
		}
		heights = append(heights, w.LatestBlockNum)
	}
	slices.Sort(heights)
	threshold := float64(70) / 100
	return heights[int(float64(len(heights))*(1-threshold))], nil
}
