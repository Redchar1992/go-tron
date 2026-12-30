package actuator

import (
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

func TestPrecompileProposalsThroughStaticCall(t *testing.T) {
	owner, contract := addr21(8), addr21(9)
	st, d := newState(t, owner, 1_000_000_000)
	if err := st.Accounts.Put(&core.Account{Address: contract, Type: core.AccountType_Contract}); err != nil {
		t.Fatal(err)
	}
	call := func(target byte, data []byte, want int) *Receipt {
		t.Helper()
		// Copy calldata, STATICCALL target and return the entire result.
		code := []byte{0x36, 0x60, 0, 0x60, 0, 0x37, 0x60, 32, 0x60, 0, 0x36, 0x60, 0, 0x60, target, 0x61, 0xff, 0xff, 0xfa, 0x50, 0x3d, 0x60, 0, 0xf3}
		if err := st.Contracts.PutCode(contract, code); err != nil {
			t.Fatal(err)
		}
		out, rev, err := ConstantCall(st, BlockContext{Version: tvm.LatestForkVersion}, owner, contract, data, 0)
		if rev || err != nil || len(out) != want {
			t.Fatalf("constant %d: %x %t %v, want length %d", target, out, rev, err, want)
		}
		r := applyInSession(t, st, d, triggerTx(t, owner, contract, data), 81).Receipts[0]
		if r.Reverted || len(r.Return) != want {
			t.Fatalf("trigger %d: %+v, want length %d", target, r, want)
		}
		return r
	}
	mod := make([]byte, 96)
	mod[95] = 32
	inf := make([]byte, 128)
	inf[31], inf[63], inf[127] = 1, 27, 1
	secp256k1.Params().Gx.FillBytes(inf[64:96])
	before := call(5, mod, 0)
	call(9, nil, 32)
	call(10, nil, 32)
	if err := ApplyProposalParameters(st, &core.Proposal{Parameters: map[int64]int64{96: 1}}); err != nil {
		t.Fatal(err)
	}
	after := call(5, mod, 32)
	if diff := after.Energy.EnergyUsageTotal - before.Energy.EnergyUsageTotal; diff != 449 {
		t.Errorf("Osaka energy delta = %d, want 500 - 51", diff)
	}
	call(9, nil, 0)
	call(10, nil, 0)
	call(1, inf, 32)
	if err := ApplyProposalParameters(st, &core.Proposal{Parameters: map[int64]int64{100: 1}}); err != nil {
		t.Fatal(err)
	}
	call(1, inf, 0)
}
