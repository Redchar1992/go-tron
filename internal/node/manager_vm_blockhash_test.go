package node

import (
	"fmt"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
)

// PUSHn index; BLOCKHASH; PUSH1 0; MSTORE; PUSH1 32; PUSH1 0; RETURN.
func historyCode(index ...byte) []byte {
	c := append([]byte{0x5f + byte(len(index))}, index...)
	return append(c, 0x40, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3)
}

func TestManagerBlockHashMatrix(t *testing.T) {
	root, genesis := chainIDRoot(t, "nile") // expected ID from the independent block-zero capture
	for _, i := range []byte{0, 1, 2} {
		t.Run(fmt.Sprintf("index-%d", i), func(t *testing.T) {
			m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
			if err := m.Start(root); err != nil {
				t.Fatal(err)
			}
			seedChainIDContract(t, m, historyCode(i))
			want := make([]byte, 32)
			if i == 0 {
				copy(want, genesis)
			}
			// Four PUSH1 (12) + EXT_TIER (20) + one word (3) + v37 MSTORE (1).
			// As in the G27 control, the genesis parent has legacy MSTORE.
			priceRun(t, m, chainIDTrigger(t, m, 37), want, 0, -1, 35, 36, 100)
		})
	}
}
