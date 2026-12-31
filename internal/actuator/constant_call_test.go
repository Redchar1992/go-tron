package actuator

import (
	"errors"
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

func TestConstantCallVersionAndBalances(t *testing.T) {
	from, to := addr21(7), addr21(8)
	st, _ := newState(t, from, 100)
	checkVMError(t, st.Accounts.Put(&core.Account{Address: to, Balance: 10, Type: core.AccountType_Contract}))
	checkVMError(t, st.Contracts.PutMetadata(&core.SmartContract{ContractAddress: to, Version: 1}))
	checkVMError(t, st.Properties.PutInt64([]byte("ALLOW_TVM_COMPATIBLE_EVM"), 1))
	checkVMError(t, st.Properties.PutInt64([]byte("ENERGY_FEE"), 123))
	// GASPRICE, SELFBALANCE, BALANCE(CALLER) and CALLVALUE.
	checkVMError(t, st.Contracts.PutCode(to, []byte{0x3a, 0x60, 0, 0x52, 0x47, 0x60, 32, 0x52, 0x33, 0x31, 0x60, 64, 0x52, 0x34, 0x60, 96, 0x52, 0x60, 128, 0x60, 0, 0xf3}))
	blk := BlockContext{Version: tvm.LatestForkVersion}
	out, reverted, err := ConstantCall(st, blk, from, to, nil, 25)
	if err != nil || reverted || len(out) != 128 {
		t.Fatal(err, reverted, out)
	}
	for i, want := range []byte{123, 35, 75, 25} {
		if out[32*i+31] != want {
			t.Fatalf("word %d got %x", i, out)
		}
	}
	if _, _, err := ConstantCall(st, blk, from, to, nil, 101); !errors.Is(err, ErrInsufficientBalance) {
		t.Fatal(err)
	}
	for addr, want := range map[string]int64{string(from): 100, string(to): 10} {
		a, err := st.Accounts.Get([]byte(addr))
		if err != nil || a.Balance != want {
			t.Fatal(a, err)
		}
	}
}
