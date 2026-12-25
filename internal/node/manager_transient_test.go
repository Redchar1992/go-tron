package node

import (
	"fmt"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
)

func transientProgram(write bool) []byte {
	code := []byte{0x60, 0, 0x5c, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3}
	if write {
		code = append([]byte{0x60, 42, 0x60, 0, 0x5d}, code...)
	}
	return code
}

func TestManagerTransientMatrix(t *testing.T) {
	root, _ := chainIDRoot(t, "nile")
	for _, on := range []int64{0, 1} {
		for _, write := range []bool{false, true} {
			t.Run(fmt.Sprintf("v37-cancun%d-write%t", on, write), func(t *testing.T) {
				m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
				if err := m.Start(root); err != nil {
					t.Fatal(err)
				}
				seedChainIDContract(t, m, transientProgram(write))
				putMemoTestProperty(t, m.state.Properties, mcopyProposal, on)
				putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
				putMemoTestProperty(t, m.state.Properties, "ENERGY_FEE", 100)
				b := chainIDTrigger(t, m, 37)
				op, pc, value, units := byte(0x5c), 2, int64(0), int64(4*3+100+3+1)
				if write {
					op, pc, value, units = 0x5d, 4, 42, units+2*3+100
				}
				if on == 0 {
					priceRun(t, m, b, nil, op, pc, 100_000, 100_000, 100)
					return
				}
				priceRun(t, m, b, priceWord(value), 0, -1, units, units, 100)
			})
		}
	}
}
