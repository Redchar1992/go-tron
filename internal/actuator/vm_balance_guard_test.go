package actuator

import (
	"math"
	"strings"
	"testing"

	"github.com/holiman/uint256"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestVMStateDBRejectsOutOfRangeBalanceFlush(t *testing.T) {
	addr := addr21(0x0b)
	st, _ := newState(t, addr, 100)

	sdb := newVMStateDB(st, nil)
	// Simulate an unguarded uint256 subtraction wraparound (100 - 200 mod 2^256).
	sdb.SubBalance(addr, uint256.NewInt(200))
	err := sdb.Flush()
	if err == nil || !strings.Contains(err.Error(), "out of int64 range") {
		t.Fatalf("expected flush to reject uint256 underflow, got %v", err)
	}

	// Also reject values > math.MaxInt64 that would flip sign on int64 cast.
	sdb2 := newVMStateDB(st, nil)
	sdb2.AddBalance(addr, uint256.NewInt(uint64(math.MaxInt64)))
	if err := sdb2.Flush(); err == nil || !strings.Contains(err.Error(), "out of int64 range") {
		t.Fatalf("expected flush to reject int64 overflow, got %v", err)
	}

	// Original stored balance must remain intact and non-negative.
	acct, err := st.Accounts.Get(addr)
	if err != nil {
		t.Fatal(err)
	}
	if acct.GetBalance() != 100 {
		t.Fatalf("stored balance mutated on rejected flush: got %d, want 100", acct.GetBalance())
	}
}

func TestVMStateDBClampsNegativeStoredBalanceOutsideCheckpoint(t *testing.T) {
	addr := addr21(0x0c)
	st, _ := newState(t, addr, 0)
	// Pre-fix legacy DB could hold a negative balance from an earlier uint256 underflow.
	if err := st.Accounts.Put(&core.Account{Address: addr, Balance: -8_230_254_205}); err != nil {
		t.Fatal(err)
	}

	sdb := newVMStateDB(st, nil)
	if got := sdb.GetBalance(addr); !got.IsZero() {
		t.Fatalf("expected negative stored balance to load as 0, got %s", got.Dec())
	}
}
