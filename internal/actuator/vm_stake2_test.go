package actuator

import (
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func TestVMStake2DelegateAndRevertSafety(t *testing.T) {
	d := db.NewDatabase(db.NewMemKV())
	st := state.New(d)
	_ = st.Properties.PutInt64([]byte("UNFREEZE_DELAY_DAYS"), 14)
	_ = st.Properties.PutInt64([]byte("ALLOW_DELEGATE_RESOURCE"), 1)
	_ = st.Properties.PutInt64([]byte("ALLOW_CANCEL_ALL_UNFREEZE_V2"), 1)
	_ = st.Properties.PutInt64([]byte("LATEST_BLOCK_HEADER_TIMESTAMP"), 1_700_000_000_000)

	contractAddr := transferTestAddress(0x51)
	receiverAddr := transferTestAddress(0x52)
	if err := st.Accounts.Put(&core.Account{
		Address:  contractAddr,
		Type:     core.AccountType_Contract,
		Balance:  10_000_000,
		FrozenV2: []*core.Account_FreezeV2{{Type: core.ResourceCode_ENERGY, Amount: 5_000_000}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Accounts.Put(&core.Account{
		Address: receiverAddr,
		Type:    core.AccountType_Normal,
		Balance: 1_000_000,
	}); err != nil {
		t.Fatal(err)
	}

	d.BuildSession()
	defer d.Revoke()

	vmdb := &vmExecutionState{chainIDState: &chainIDState{vmStateDB: newVMStateDB(st, nil)}}

	// 1. Snapshot + delegate + revert must leave zero staged ops and untouched receiver.
	snap := vmdb.Snapshot()
	ok, err := vmdb.TVMDelegateResource(contractAddr, receiverAddr, 2_000_000, byte(core.ResourceCode_ENERGY))
	if err != nil || !ok {
		t.Fatalf("TVMDelegateResource failed: ok=%v err=%v", ok, err)
	}
	vmdb.RevertToSnapshot(snap)
	if len(vmdb.stake2Ops) != 0 {
		t.Fatalf("expected 0 staged ops after revert, got %d", len(vmdb.stake2Ops))
	}

	// 2. Delegate 2 TRX energy, then undelegate 1 TRX energy in same tx, then Flush.
	ok, err = vmdb.TVMDelegateResource(contractAddr, receiverAddr, 2_000_000, byte(core.ResourceCode_ENERGY))
	if err != nil || !ok {
		t.Fatalf("TVMDelegateResource failed: ok=%v err=%v", ok, err)
	}
	ok, err = vmdb.TVMUnDelegateResource(contractAddr, receiverAddr, 1_000_000, byte(core.ResourceCode_ENERGY))
	if err != nil || !ok {
		t.Fatalf("TVMUnDelegateResource failed: ok=%v err=%v", ok, err)
	}
	if err := vmdb.Flush(); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}

	recv, err := st.Accounts.Get(receiverAddr)
	if err != nil {
		t.Fatal(err)
	}
	if got := acquiredDelegatedV2(recv, core.ResourceCode_ENERGY); got != 1_000_000 {
		t.Fatalf("receiver acquired energy = %d, want 1000000", got)
	}
	owner, _ := st.Accounts.Get(contractAddr)
	if got := frozenV2Amount(owner, core.ResourceCode_ENERGY); got != 4_000_000 {
		t.Fatalf("owner remaining frozen energy = %d, want 4000000", got)
	}
}
