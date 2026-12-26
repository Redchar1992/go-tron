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
	// Pre-existing state cannot be deleted by this narrow implementation.
	if err := st.Accounts.Put(&core.Account{Address: child, Balance: 10}); err != nil {
		t.Fatal(err)
	}
	d.BuildSession()
	_, err := Apply(st, triggerTx(t, owner, addr, nil), BlockContext{Number: 5, Timestamp: 15000, Version: 35})
	d.Revoke()
	if err == nil {
		t.Fatal("unsupported child state turned into a billable result")
	}
	if a, e := st.Accounts.Get(child); e != nil || a.Balance != 10 {
		t.Fatal("changed a pre-existing child")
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
