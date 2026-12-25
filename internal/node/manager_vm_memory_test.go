package node

import (
	"fmt"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
)

const memoryProposal = "ALLOW_HIGHER_LIMIT_FOR_MAX_CPU_TIME_OF_ONE_TX"

func memoryProgram() []byte {
	// Word at 0 := 1; replace byte 31 with 42; read & discard; return word 0.
	return []byte{0x60, 1, 0x60, 0, 0x52, 0x60, 42, 0x60, 31, 0x53, 0x60, 0, 0x51, 0x50, 0x60, 32, 0x60, 0, 0xf3}
}

func TestManagerMemoryTierMatrix(t *testing.T) {
	root, _ := chainIDRoot(t, "nile")
	for _, v := range []int32{23, 24, 37} {
		for _, on := range []int64{0, 1} {
			t.Run(fmt.Sprintf("v%d-adjusted%d", v, on), func(t *testing.T) {
				m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
				if err := m.Start(root); err != nil {
					t.Fatal(err)
				}
				seedChainIDContract(t, m, memoryProgram())
				putMemoTestProperty(t, m.state.Properties, memoryProposal, on)
				putMemoTestProperty(t, m.state.Properties, "ENERGY_FEE", 100)
				// Seven PUSH1s, one word of expansion, POP, then one
				// optional unit per memory opcode. Same proposal on both runs.
				used := 7*3 + 3 + 2 + 3*on
				priceRun(t, m, chainIDTrigger(t, m, v), priceWord(42), 0, -1, used, used, 100)
			})
		}
	}
}
