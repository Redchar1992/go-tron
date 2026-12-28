package consensus

import "fmt"

const mainnetSlotMS int64 = 3000

// MainnetScheduledWitness mirrors v37 DposService.validBlock and DposSlot for a
// non-genesis parent. The raw WitnessScheduleStore value is ordered, not a set
// to elect or sort. Genesis time is zero; SINGLE_REPEAT is one on this chain.
func MainnetScheduledWitness(raw []byte, parentMS, childMS int64, optimized, afterMaintenance bool) ([]byte, error) {
	plan, err := mainnetSchedule(raw, parentMS, childMS, optimized, afterMaintenance)
	return plan.producer, err
}

// MainnetScheduleSlotIndex returns the 0-based active-witness index assigned to
// childMS after parentMS under the exact same DPoS slot calculation as MainnetScheduledWitness.
func MainnetScheduleSlotIndex(raw []byte, parentMS, childMS int64, optimized, afterMaintenance bool) (int, error) {
	plan, err := mainnetSchedule(raw, parentMS, childMS, optimized, afterMaintenance)
	return plan.index, err
}

type schedulePlan struct {
	parent, slot int64
	index        int
	producer     []byte
}

func checkScheduleRow(raw []byte) error {
	if len(raw) == 0 || len(raw)%21 != 0 || len(raw)/21 > MaxActiveWitnesses {
		return fmt.Errorf("invalid active_witnesses row length %d", len(raw))
	}
	seen := map[string]bool{}
	for i := 0; i < len(raw); i += 21 {
		w := raw[i : i+21]
		if w[0] != 0x41 || seen[string(w)] {
			return fmt.Errorf("invalid or repeated active witness at %d", i/21)
		}
		seen[string(w)] = true
	}
	return nil
}

func mainnetSchedule(raw []byte, parentMS, childMS int64, optimized, afterMaintenance bool) (schedulePlan, error) {
	if err := checkScheduleRow(raw); err != nil {
		return schedulePlan{}, err
	}
	if parentMS < 0 || childMS < 0 || (optimized && childMS%mainnetSlotMS != 0) {
		return schedulePlan{}, fmt.Errorf("invalid DPoS slot time %d after %d", childMS, parentMS)
	}
	parent, child := parentMS/mainnetSlotMS, childMS/mainnetSlotMS
	if child <= parent {
		return schedulePlan{}, fmt.Errorf("DPoS slot has not advanced")
	}
	slot := child - parent
	if afterMaintenance {
		slot = max(int64(0), slot-2)
	}
	if optimized && slot == 0 {
		return schedulePlan{}, fmt.Errorf("DPoS child falls in a skipped maintenance slot")
	}
	// DposSlot casts currentSlot to signed Java int before the modulo.
	index := int(int32(parent+slot)) % (len(raw) / 21)
	if index < 0 {
		return schedulePlan{}, fmt.Errorf("negative native witness index")
	}
	return schedulePlan{parent, slot, index, raw[21*index : 21*(index+1)]}, nil
}
