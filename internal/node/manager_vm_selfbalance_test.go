package node

import (
	"fmt"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func selfBalanceSeed(t *testing.T, m *Manager, address []byte, balance int64) {
	t.Helper()
	if err := m.state.Accounts.Put(&core.Account{Address: address, Type: core.AccountType_Contract, Balance: balance}); err != nil {
		t.Fatal(err)
	}
}

func TestManagerSelfBalanceMatrix(t *testing.T) {
	root, _ := chainIDRoot(t, "nile")
	// The block version selects memory pricing, not an explicit proposal.
	// SELFBALANCE 5 + 3 PUSH1 * 3 + one memory word 3 (+1 modern MSTORE).
	for _, v := range []int32{18, 37} {
		for _, on := range []int64{0, 1} {
			t.Run(fmt.Sprintf("v%d-istanbul%d", v, on), func(t *testing.T) {
				m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
				if err := m.Start(root); err != nil {
					t.Fatal(err)
				}
				seedChainIDContract(t, m, priceCode(0x47))
				selfBalanceSeed(t, m, addrC, 1_234_567)
				putChainIDFlags(t, m, on, 0, 0)
				putMemoTestProperty(t, m.state.Properties, "ENERGY_FEE", 100)
				b := chainIDTrigger(t, m, v)
				if on == 0 {
					priceRun(t, m, b, nil, 0x47, 0, 100_000, 100_000, 100)
				} else {
					blockUsed := int64(17)
					if v == 37 {
						blockUsed = 18
					}
					priceRun(t, m, b, priceWord(1_234_567), 0, -1, 17, blockUsed, 100)
				}
				if got := bal(t, m, addrC); got != 1_234_567 {
					t.Fatalf("changed contract balance: %d", got)
				}
			})
		}
	}
}
