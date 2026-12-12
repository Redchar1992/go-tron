package replay

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/Redchar1992/go-tron/internal/consensus"
)

// WitnessRotation is an inference from canonical headers. RawHex predicts the
// native witness_schedule/active_witnesses row; it is not a database read.
type WitnessRotation struct {
	ParentProduction *ProductionWindow `json:"inferredParentProduction,omitempty"`
	ChildProduction  *ProductionWindow `json:"inferredChildProduction,omitempty"`
	FirstCalibration int64             `json:"firstCalibration"`
	LastCalibration  int64             `json:"lastCalibration"`
	HeldOut          int               `json:"heldOut"`
	TargetIndex      int               `json:"targetIndex"`
	RawHex           string            `json:"rawHex"`
}

// observedRotation runs only after AuditHeaderAdmission has rehashed the entire
// interval and linked the signed target. It is optional for other captures:
// missed slots, election boundaries or a shorter trace do not invalidate TAPOS.
func (f *ContractBlockFixture) observedRotation() *WitnessRotation {
	if f.wire == nil || f.wire.Parent != f.ParentHeader.BlockID || f.wire.Target != f.Block.BlockID {
		return nil
	}
	policy, e := f.wire.policy(f.ParentHeader)
	if e != nil || policy.ConsensusLogicOptimization != 1 {
		return nil
	}
	rows := f.headers.Headers
	// The proposal audit excludes activations in the preceding day.
	if len(rows) < 2*consensus.MaxActiveWitnesses || f.ParentHeader.Timestamp-rows[len(rows)-1].Timestamp >= 86_400_000 {
		return nil
	}
	ordered := make([]BlockFixture, 0, len(rows)+1)
	for i := len(rows) - 1; i >= 0; i-- {
		ordered = append(ordered, rows[i])
	}
	ordered = append(ordered, f.Block)
	r, err := inferWitnessRotation(ordered)
	if err != nil {
		return nil
	}
	return r
}

func inferWitnessRotation(rows []BlockFixture) (*WitnessRotation, error) {
	const n = consensus.MaxActiveWitnesses
	if len(rows) < 1+2*n {
		return nil, fmt.Errorf("need a clock anchor and two rotations")
	}
	raw := make([]byte, 21*n)
	seen := map[string]bool{}
	r := &WitnessRotation{FirstCalibration: rows[1].Number, LastCalibration: rows[n].Number}
	for i := 1; i < len(rows); i++ {
		prev, h := rows[i-1], rows[i]
		if prev.Timestamp < 0 || h.Timestamp-prev.Timestamp != 3000 || h.Timestamp%3000 != 0 || h.Number != prev.Number+1 {
			return nil, fmt.Errorf("interrupted witness interval at %d", h.Number)
		}
		addr, e := hex.DecodeString(h.WitnessAddress)
		if e != nil || len(addr) != 21 || addr[0] != 0x41 {
			return nil, fmt.Errorf("invalid witness at %d", h.Number)
		}
		idx := int((h.Timestamp / 3000) % n)
		if i <= n {
			if seen[string(addr)] {
				return nil, fmt.Errorf("rotation has fewer than %d distinct witnesses", n)
			}
			seen[string(addr)] = true
			copy(raw[idx*21:], addr)
			continue
		}
		w, e := consensus.MainnetScheduledWitness(raw, prev.Timestamp, h.Timestamp, true, false)
		if e != nil || !bytes.Equal(w, addr) {
			return nil, fmt.Errorf("rotation does not predict witness at %d", h.Number)
		}
		r.HeldOut++
		r.TargetIndex = idx
	}
	if r.HeldOut >= 129 {
		r.ParentProduction = productionWindow(rows[:len(rows)-1])
		r.ChildProduction = productionWindow(rows)
	}
	r.RawHex = hex.EncodeToString(raw)
	return r, nil
}

// ProductionWindow is conditional on the gap-free rotation, not a native read.
// No starting vote totals, cumulative production counts or cursor are implied.
type ProductionWindow struct {
	Latest      map[string]ProductionStamp `json:"latest"`
	FilledSlots string                     `json:"filledSlots"`
	SolidHeight int64                      `json:"solidHeight"`
}

type ProductionStamp struct {
	Height int64 `json:"height"`
	Slot   int64 `json:"slot"`
}

// Only called after at least 128 consecutive held-out turns. The last 27
// headers contain each active address once, in ascending production order.
// v37's 70% solid threshold selects zero-based position 8 in this set.
func productionWindow(rows []BlockFixture) *ProductionWindow {
	last := rows[len(rows)-consensus.MaxActiveWitnesses:]
	w := &ProductionWindow{Latest: map[string]ProductionStamp{}, FilledSlots: strings.Repeat("1", 128), SolidHeight: last[8].Number}
	for _, b := range last {
		w.Latest[b.WitnessAddress] = ProductionStamp{Height: b.Number, Slot: b.Timestamp / 3000}
	}
	return w
}
