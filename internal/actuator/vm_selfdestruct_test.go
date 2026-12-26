package actuator

import (
	"bytes"
	"errors"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// An outer success alone cannot distinguish an executed constructor from
// an invalid opcode that consumes all of the child frame's energy.
func TestVMConstructorSelfDestruct(t *testing.T) {
	owner := addr21(0x51)
	st, d := newState(t, owner, 2_000_000_000)
	// The constructor ends at FF. A bad opcode after it must not run.
	init := append([]byte{0x73}, owner[1:]...)
	init = append(init, 0xff, 0xfe)
	n := byte(len(init))
	// Copy the init code, CREATE2 with salt 1 and return its address.
	parent := []byte{0x60, n, 0x60, 0, 0x60, 0, 0x39, 0x60, 1, 0x60, n, 0x60, 0, 0x60, 0, 0xf5, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3}
	parent[3] = byte(len(parent))
	deploy := applyInSession(t, st, d, createTx(t, owner, deployer(append(parent, init...))), 1)
	addr := deploy.Receipts[0].ContractAddress
	var costs []int64
	var child []byte
	for i, restricted := range []int64{0, 1, 1} {
		if err := st.Properties.PutInt64([]byte("ALLOW_TVM_SELFDESTRUCT_RESTRICTION"), restricted); err != nil {
			t.Fatal(err)
		}
		r := applyInSession(t, st, d, triggerTx(t, owner, addr, nil), int64(i+2)).Receipts[0]
		if r.Reverted || len(r.Return) != 32 || r.Return[11] != 0x41 {
			t.Fatalf("failed creation: result=%s return=%x", r.Result, r.Return)
		}
		if i == 0 {
			child = bytes.Clone(r.Return[11:])
		}
		if !bytes.Equal(child, r.Return[11:]) {
			t.Fatal("CREATE2 changed address")
		}
		if _, e := st.Accounts.Get(child); !errors.Is(e, db.ErrNotFound) {
			t.Fatalf("child account remains: %v", e)
		}
		if _, e := st.Contracts.GetCode(child); !errors.Is(e, db.ErrNotFound) {
			t.Fatalf("child code remains: %v", e)
		}
		if _, e := st.Contracts.GetMetadata(child); !errors.Is(e, db.ErrNotFound) {
			t.Fatalf("child metadata remains: %v", e)
		}
		costs = append(costs, r.Energy.EnergyUsageTotal)
	}
	if costs[1]-costs[0] != 5000 || costs[1] != costs[2] || costs[1] > 40000 {
		t.Fatalf("unexpected charges %v", costs)
	}
	// Pre-funded CREATE2 address (TRX + TRC10) must sweep balances to beneficiary
	// and delete the destroyed child account (matching Nile block #73892500 tx 7).
	if err := st.Accounts.Put(&core.Account{
		Address: child,
		Balance: 3_000_000,
		AssetV2: map[string]int64{"1007488": 88_888_888, "1007445": 1_000_000},
	}); err != nil {
		t.Fatal(err)
	}
	ownerBefore, err := st.Accounts.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	rSweep := applyInSession(t, st, d, triggerTx(t, owner, addr, nil), 5).Receipts[0]
	if rSweep.Reverted {
		t.Fatalf("pre-funded CREATE2 selfdestruct reverted: result=%s", rSweep.Result)
	}
	if _, e := st.Accounts.Get(child); !errors.Is(e, db.ErrNotFound) {
		t.Fatalf("pre-funded destroyed child still exists: %v", e)
	}
	ownerAfter, err := st.Accounts.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	// Owner paid energy+net fee (< 3,000,000 SUN) and received +3,000,000 SUN + TRC10 tokens.
	if ownerAfter.AssetV2["1007488"] != 88_888_888 || ownerAfter.AssetV2["1007445"] != 1_000_000 {
		t.Fatalf("beneficiary TRC10 mismatch: %+v", ownerAfter.AssetV2)
	}
	wantMinBal := ownerBefore.Balance + 3_000_000 - rSweep.Energy.EnergyFee - 500_000
	if ownerAfter.Balance < wantMinBal {
		t.Fatalf("beneficiary TRX sweep missing: before=%d after=%d energyFee=%d", ownerBefore.Balance, ownerAfter.Balance, rSweep.Energy.EnergyFee)
	}
}

func TestVMPreExistingContractSelfDestructTIP650(t *testing.T) {
	owner := addr21(0x52)
	beneficiary := addr21(0x53)
	st, d := newState(t, owner, 2_000_000_000)
	if err := st.Accounts.Put(&core.Account{Address: beneficiary, Balance: 100}); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.PutInt64([]byte("ALLOW_TVM_SELFDESTRUCT_RESTRICTION"), 1); err != nil {
		t.Fatal(err)
	}
	// Runtime code: PUSH20 beneficiary, SELFDESTRUCT
	runtime := append([]byte{0x73}, beneficiary[1:]...)
	runtime = append(runtime, 0xff)
	deploy := applyInSession(t, st, d, createTx(t, owner, deployer(runtime)), 1)
	contractAddr := deploy.Receipts[0].ContractAddress
	if err := st.Accounts.Put(&core.Account{
		Address: contractAddr,
		Type:    core.AccountType_Contract,
		Balance: 5_000_000,
		AssetV2: map[string]int64{"1000001": 777},
	}); err != nil {
		t.Fatal(err)
	}
	res := applyInSession(t, st, d, triggerTx(t, owner, contractAddr, nil), 2).Receipts[0]
	if res.Reverted {
		t.Fatalf("TIP-650 selfdestruct reverted: %s", res.Result)
	}
	// Under TIP-650, pre-existing contract keeps account & code, but sweeps TRX + TRC10 to beneficiary.
	cAcct, err := st.Accounts.Get(contractAddr)
	if err != nil {
		t.Fatalf("TIP-650 deleted pre-existing contract account: %v", err)
	}
	if cAcct.Balance != 0 || len(cAcct.AssetV2) != 0 {
		t.Fatalf("contract balances not swept: bal=%d assets=%v", cAcct.Balance, cAcct.AssetV2)
	}
	if code, err := st.Contracts.GetCode(contractAddr); err != nil || len(code) == 0 {
		t.Fatalf("TIP-650 deleted pre-existing contract code: err=%v len=%d", err, len(code))
	}
	bAcct, err := st.Accounts.Get(beneficiary)
	if err != nil {
		t.Fatal(err)
	}
	if bAcct.Balance != 5_000_100 || bAcct.AssetV2["1000001"] != 777 {
		t.Fatalf("beneficiary did not receive TIP-650 sweep: bal=%d assets=%v", bAcct.Balance, bAcct.AssetV2)
	}
}

func TestVMChildDeletionRestoresOnRevert(t *testing.T) {
	owner, child := addr21(1), addr21(2)
	st, _ := newState(t, owner, 10)
	world := &vmExecutionState{chainIDState: &chainIDState{vmStateDB: newVMStateDB(st, nil)}}
	world.CreateAccount(child)
	world.load(child).childMetadata = &core.SmartContract{ContractAddress: child}
	before := world.Snapshot()
	if err := world.TVMSelfDestruct(child, owner); err != nil {
		t.Fatal(err)
	}
	after := world.Snapshot()
	world.RevertToSnapshot(after)
	if !world.load(child).destroyChild {
		t.Fatal("nested revert forgot earlier deletion")
	}
	world.RevertToSnapshot(before)
	if world.load(child).destroyChild {
		t.Fatal("deletion leaked through parent revert")
	}
}
