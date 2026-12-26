package consensus

import (
	"bytes"
	"sort"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	// MaxActiveWitnesses is java-tron's current active SR set size.
	MaxActiveWitnesses = 27
	// MaxStandbyWitnesses is the top standby set retained for election diagnostics.
	MaxStandbyWitnesses = 127
)

// ElectActiveWitnesses deterministically selects the highest-vote witnesses, breaking
// equal-vote ties by address bytes. It mirrors the ranking boundary used by maintenance;
// proposal-driven vote tally and standby incentives still belong to Manager maintenance.
func ElectActiveWitnesses(witnesses []*core.Witness) [][]byte {
	ordered := make([]*core.Witness, 0, len(witnesses))
	for _, witness := range witnesses {
		if witness != nil && len(witness.GetAddress()) > 0 {
			ordered = append(ordered, witness)
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].GetVoteCount() != ordered[j].GetVoteCount() {
			return ordered[i].GetVoteCount() > ordered[j].GetVoteCount()
		}
		return bytes.Compare(ordered[i].GetAddress(), ordered[j].GetAddress()) < 0
	})
	if len(ordered) > MaxActiveWitnesses {
		ordered = ordered[:MaxActiveWitnesses]
	}
	out := make([][]byte, len(ordered))
	for i, witness := range ordered {
		out[i] = append([]byte(nil), witness.GetAddress()...)
	}
	return out
}

// SortNativeWitnesses implements WitnessStore.sortWitness. The opt-in
// comparison is descending hex address. Legacy ties use the signed Java
// protobuf ByteString hash and stable store order.
func SortNativeWitnesses(ranked []*core.Witness, optimized bool) {
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if a.VoteCount != b.VoteCount {
			return a.VoteCount > b.VoteCount
		}
		if optimized {
			return bytes.Compare(a.Address, b.Address) > 0
		}
		return ByteStringHash(a.Address) > ByteStringHash(b.Address)
	})
}

// ByteStringHash is protobuf-java's signed-byte hash used for witness
// ranking and the bucket order of TVM VoteWitnessProcessor.
func ByteStringHash(addr []byte) int32 {
	h := int32(len(addr))
	for _, b := range addr {
		h = 31*h + int32(int8(b))
	}
	if h == 0 {
		return 1
	}
	return h
}

// ScheduledWitness returns the active witness assigned to a non-negative slot. A slot is
// intentionally separate from wall-clock time so callers can apply java-tron's genesis/
// maintenance offset before asking for the producer.
func ScheduledWitness(active [][]byte, slot int64) []byte {
	if len(active) == 0 || slot < 0 {
		return nil
	}
	return append([]byte(nil), active[int(slot%int64(len(active)))]...)
}
