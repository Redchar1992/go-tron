package node

import (
	"errors"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/consensus"
)

func TestManagerConsensusRulesGuardWitnessBlocks(t *testing.T) {
	m, gid := newManagerWithA(t)
	witness := []byte{0x41, 0x77}
	m.SetConsensusRules(&consensus.Rules{RequireWitness: true, MaxFutureDrift: 5 * time.Second, Witnesses: [][]byte{witness}})
	valid := mkBlock(t, 1, gid, 2000, timedTransfer(t, addrA, addrB, 1))
	valid.GetBlockHeader().GetRawData().WitnessAddress = append([]byte(nil), witness...)
	// mkBlock's header root remains valid after adding the witness address.
	if err := m.PushBlock(valid); err != nil {
		t.Fatalf("valid witness block rejected: %v", err)
	}

	parentID := append([]byte(nil), m.Head().ID...)
	bad := mkBlock(t, 2, parentID, time.Now().Add(time.Hour).UnixMilli(), timedTransfer(t, addrA, addrB, 1))
	bad.GetBlockHeader().GetRawData().WitnessAddress = append([]byte(nil), witness...)
	if err := m.PushBlock(bad); err == nil || !errors.Is(err, consensus.ErrTimestampInvalid) {
		t.Fatalf("future block error = %v, want timestamp validation", err)
	}
}
