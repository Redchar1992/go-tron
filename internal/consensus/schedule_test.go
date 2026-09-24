package consensus

import (
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestElectActiveWitnessesRanksVotesAndTiesByAddress(t *testing.T) {
	active := ElectActiveWitnesses([]*core.Witness{
		{Address: []byte{0x41, 0x03}, VoteCount: 5},
		{Address: []byte{0x41, 0x01}, VoteCount: 5},
		{Address: []byte{0x41, 0x02}, VoteCount: 9},
	})
	if len(active) != 3 || active[0][1] != 0x02 || active[1][1] != 0x01 || active[2][1] != 0x03 {
		t.Fatalf("active schedule = %x, want vote-desc/address-asc", active)
	}
	if got := ScheduledWitness(active, 4); got[1] != 0x01 {
		t.Fatalf("slot 4 witness = %x, want active[1]", got)
	}
}

func TestElectActiveWitnessesCapsAt27(t *testing.T) {
	witnesses := make([]*core.Witness, MaxActiveWitnesses+5)
	for i := range witnesses {
		witnesses[i] = &core.Witness{Address: []byte{0x41, byte(i)}, VoteCount: int64(i)}
	}
	if got := len(ElectActiveWitnesses(witnesses)); got != MaxActiveWitnesses {
		t.Fatalf("active witness count = %d, want %d", got, MaxActiveWitnesses)
	}
}
