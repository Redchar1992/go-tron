package consensus

import "fmt"

const mainnetSlotMS int64 = 3000

// MainnetScheduledWitness mirrors v37 DposService.validBlock and DposSlot for a
// non-genesis parent. The raw WitnessScheduleStore value is ordered, not a set
// to elect or sort. Genesis time is zero; SINGLE_REPEAT is one on this chain.
func MainnetScheduledWitness(raw []byte, parentMS, childMS int64, optimized, afterMaintenance bool) ([]byte, error) {
	if len(raw) == 0 || len(raw)%21 != 0 || len(raw)/21 > MaxActiveWitnesses {
		return nil, fmt.Errorf("invalid active_witnesses row length %d", len(raw))
	}
	seen := map[string]bool{}
	for i := 0; i < len(raw); i += 21 {
		w := raw[i : i+21]
		if w[0] != 0x41 || seen[string(w)] {
			return nil, fmt.Errorf("invalid or repeated active witness at %d", i/21)
		}
		seen[string(w)] = true
	}
	if parentMS < 0 || childMS < 0 || (optimized && childMS%mainnetSlotMS != 0) {
		return nil, fmt.Errorf("invalid DPoS slot time %d after %d", childMS, parentMS)
	}
	parent, child := parentMS/mainnetSlotMS, childMS/mainnetSlotMS
	if child <= parent {
		return nil, fmt.Errorf("DPoS slot has not advanced")
	}
	slot := child - parent
	if afterMaintenance {
		slot = max(int64(0), slot-2)
	}
	if optimized && slot == 0 {
		return nil, fmt.Errorf("DPoS child falls in a skipped maintenance slot")
	}
	// DposSlot casts currentSlot to signed Java int before the modulo.
	index := int(int32(parent+slot)) % (len(raw) / 21)
	if index < 0 {
		return nil, fmt.Errorf("negative native witness index")
	}
	return raw[21*index : 21*(index+1)], nil
}
