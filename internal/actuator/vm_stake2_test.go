package actuator

import (
	"encoding/binary"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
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
	if len(vmdb.stakeOps) != 0 {
		t.Fatalf("expected 0 staged ops after revert, got %d", len(vmdb.stakeOps))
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

func TestTVMStake2Precompiles0x0bTo0x12(t *testing.T) {
	d := db.NewDatabase(db.NewMemKV())
	st := state.New(d)
	nowMs := int64(1_700_000_000_000)
	nowSlot := nowMs / 3000
	_ = st.Properties.PutInt64([]byte("UNFREEZE_DELAY_DAYS"), 14)
	_ = st.Properties.PutInt64([]byte("ALLOW_DELEGATE_RESOURCE"), 1)
	_ = st.Properties.PutInt64([]byte("ALLOW_CANCEL_ALL_UNFREEZE_V2"), 1)
	_ = st.Properties.PutInt64([]byte("TOTAL_NET_LIMIT"), 43_200_000_000)
	_ = st.Properties.PutInt64([]byte("TOTAL_NET_WEIGHT"), 20_000_000_000)
	_ = st.Properties.PutInt64([]byte("TOTAL_ENERGY_CURRENT_LIMIT"), 180_000_000_000)
	_ = st.Properties.PutInt64([]byte("TOTAL_ENERGY_WEIGHT"), 18_000_000_000)
	_ = st.Properties.PutInt64([]byte("LATEST_BLOCK_HEADER_TIMESTAMP"), nowMs)

	owner := transferTestAddress(0x61)
	recv := transferTestAddress(0x62)
	if err := st.Accounts.Put(&core.Account{
		Address:  owner,
		Type:     core.AccountType_Contract,
		Balance:  10_000_000,
		FrozenV2: []*core.Account_FreezeV2{{Type: core.ResourceCode_ENERGY, Amount: 10_000_000}},
		UnfrozenV2: []*core.Account_UnFreezeV2{
			{Type: core.ResourceCode_ENERGY, UnfreezeAmount: 2_000_000, UnfreezeExpireTime: nowMs - 1000},
			{Type: core.ResourceCode_ENERGY, UnfreezeAmount: 3_000_000, UnfreezeExpireTime: nowMs + 60_000},
		},
		AccountResource: &core.Account_AccountResource{
			EnergyUsage:                50, // 50 energy at 180e9/18e9 = 10 energy/TRX -> 5 TRX used
			LatestConsumeTimeForEnergy: nowSlot,
			EnergyWindowSize:           28_800_000,
			EnergyWindowOptimized:      true,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Accounts.Put(&core.Account{
		Address: recv,
		Type:    core.AccountType_Normal,
	}); err != nil {
		t.Fatal(err)
	}

	d.BuildSession()
	defer d.Revoke()
	vmdb := &vmExecutionState{chainIDState: &chainIDState{vmStateDB: newVMStateDB(st, nil)}}

	// Dispatch each precompile via real TVM STATICCALL.
	wordAddr := func(a []byte) []byte {
		w := make([]byte, 32)
		copy(w[12:], a[1:])
		return w
	}
	wordInt := func(v int64) []byte {
		w := make([]byte, 32)
		binary.BigEndian.PutUint64(w[24:], uint64(v))
		return w
	}
	callPrecompile := func(low byte, input []byte, outLen int) []byte {
		// Copy calldata to mem[0..len), STATICCALL(gas, 0x01000000+low, 0, len, 0, outLen), RETURN(0, outLen)
		code := []byte{
			0x36, 0x60, 0, 0x60, 0, 0x37, // CALLDATASIZE, PUSH1 0, PUSH1 0, CALLDATACOPY
			0x60, byte(outLen), // retSize
			0x60, 0, // retOffset
			0x36,    // argSize
			0x60, 0, // argOffset
			0x63, 0x01, 0x00, 0x00, low, // addr
			0x5a,                              // GAS
			0xfa,                              // STATICCALL
			0x50,                              // POP
			0x60, byte(outLen), 0x60, 0, 0xf3, // RETURN
		}
		evm := tvm.NewEVM(vmdb, tvm.BlockContext{Number: 100, Timestamp: nowMs / 1000}, tvm.LatestVMConfig())
		res := evm.Execute(&tvm.Contract{Self: owner, CodeAddr: owner, Caller: owner, Origin: owner, Code: code}, input, 100_000)
		if res.Err != nil || res.Reverted {
			t.Fatalf("precompile 0x%02x failed: err=%v reverted=%v", low, res.Err, res.Reverted)
		}
		if len(res.Return) != outLen {
			t.Fatalf("precompile 0x%02x len=%d, want %d", low, len(res.Return), outLen)
		}
		return res.Return
	}
	wordVal := func(b []byte, idx int) int64 {
		return int64(binary.BigEndian.Uint64(b[idx*32+24 : (idx+1)*32]))
	}

	// 0x0b GetChainParameter
	if got := wordVal(callPrecompile(0x0b, wordInt(3), 32), 0); got != 180_000_000_000 {
		t.Fatalf("GetChainParameter(TOTAL_ENERGY_CURRENT_LIMIT) = %d, want 180000000000", got)
	}
	if got := wordVal(callPrecompile(0x0b, wordInt(4), 32), 0); got != 18_000_000_000 {
		t.Fatalf("GetChainParameter(TOTAL_ENERGY_WEIGHT) = %d, want 18000000000", got)
	}
	if got := wordVal(callPrecompile(0x0b, wordInt(5), 32), 0); got != 14 {
		t.Fatalf("GetChainParameter(UNFREEZE_DELAY_DAYS) = %d, want 14", got)
	}

	// 0x0c AvailableUnfreezeV2Size: 1 entry still unfreezing -> 32 - 1 = 31
	if got := wordVal(callPrecompile(0x0c, wordAddr(owner), 32), 0); got != 31 {
		t.Fatalf("AvailableUnfreezeV2Size = %d, want 31", got)
	}

	// 0x0e ExpireUnfreezeBalanceV2 at nowMs/1000: only the 2_000_000 expired entry
	if got := wordVal(callPrecompile(0x0e, append(wordAddr(owner), wordInt(nowMs/1000)...), 32), 0); got != 2_000_000 {
		t.Fatalf("ExpireUnfreezeBalanceV2 = %d, want 2000000", got)
	}

	// 0x12 ResourceUsage: 50 energy * (18e9/180e9) * 1e6 = 5_000_000 sun, restore = 28800*3 = 86400s
	ru := callPrecompile(0x12, append(wordAddr(owner), wordInt(1)...), 64)
	if bal, sec := wordVal(ru, 0), wordVal(ru, 1); bal != 5_000_000 || sec != 86_400 {
		t.Fatalf("ResourceUsage = (%d, %d), want (5000000, 86400)", bal, sec)
	}

	// 0x0f DelegatableResource: 10_000_000 - 5_000_000 = 5_000_000
	if got := wordVal(callPrecompile(0x0f, append(wordAddr(owner), wordInt(1)...), 32), 0); got != 5_000_000 {
		t.Fatalf("DelegatableResource = %d, want 5000000", got)
	}

	// Delegate 4 TRX via TVMDelegateResource and confirm 0x10 ResourceV2 & 0x11 CheckUnDelegateResource reflect staged ops.
	ok, err := vmdb.TVMDelegateResource(owner, recv, 4_000_000, byte(core.ResourceCode_ENERGY))
	if err != nil || !ok {
		t.Fatalf("TVMDelegateResource failed: ok=%v err=%v", ok, err)
	}
	inResV2 := append(append(wordAddr(recv), wordAddr(owner)...), wordInt(1)...)
	if got := wordVal(callPrecompile(0x10, inResV2, 32), 0); got != 4_000_000 {
		t.Fatalf("ResourceV2(recv, owner, ENERGY) = %d, want 4000000", got)
	}
	inCheck := append(append(wordAddr(owner), wordInt(6_000_000)...), wordInt(1)...)
	chk := callPrecompile(0x11, inCheck, 96)
	// owner now has 6_000_000 frozen, 5_000_000 used -> clean = 1_000_000, used = 5_000_000, restore = 86400
	if clean, used, sec := wordVal(chk, 0), wordVal(chk, 1), wordVal(chk, 2); clean != 1_000_000 || used != 5_000_000 || sec != 86_400 {
		t.Fatalf("CheckUnDelegateResource = (%d, %d, %d), want (1000000, 5000000, 86400)", clean, used, sec)
	}
}
