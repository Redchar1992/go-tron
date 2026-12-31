package actuator

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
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
	if _, err := world.TVMSelfDestruct(child, owner); err != nil {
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

func TestVMZeroBalanceSelfDestructCreatesBeneficiarySolidity059(t *testing.T) {
	owner := addr21(0x61)
	missingNoFlag := addr21(0x62)
	missingWithFlag := addr21(0x63)
	st, d := newState(t, owner, 2_000_000_000)
	if err := st.Properties.PutInt64([]byte("ALLOW_TVM_SELFDESTRUCT_RESTRICTION"), 1); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.PutInt64([]byte("ALLOW_MULTI_SIGN"), 1); err != nil {
		t.Fatal(err)
	}
	if err := d.Put([]byte("p/ACTIVE_DEFAULT_OPERATIONS"), bytes.Repeat([]byte{0xff}, 32)); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.SaveLatestBlockHeaderTimestamp(1_798_271_370_000); err != nil {
		t.Fatal(err)
	}

	makeSweeper := func(target []byte) []byte {
		// Constructor: PUSH20 target, SELFDESTRUCT (0 TRX held in child)
		init := append([]byte{0x73}, target[1:]...)
		init = append(init, 0xff)
		n := byte(len(init))
		parent := []byte{0x60, n, 0x60, 0, 0x60, 0, 0x39, 0x60, 1, 0x60, n, 0x60, 0, 0x60, 0, 0xf5, 0x00}
		parent[3] = byte(len(parent))
		return deployer(append(parent, init...))
	}

	// Without ALLOW_TVM_SOLIDITY_059, 0-balance SELFDESTRUCT does not create beneficiary.
	d1 := applyInSession(t, st, d, createTx(t, owner, makeSweeper(missingNoFlag)), 1)
	r1 := applyInSession(t, st, d, triggerTx(t, owner, d1.Receipts[0].ContractAddress, nil), 2).Receipts[0]
	if r1.Reverted {
		t.Fatalf("without solidity059 reverted: %s", r1.Result)
	}
	if _, err := st.Accounts.Get(missingNoFlag); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("without solidity059 unexpectedly created beneficiary: err=%v", err)
	}

	// With ALLOW_TVM_SOLIDITY_059=1, 0-balance SELFDESTRUCT creates Normal beneficiary
	// with CreateTime and default owner/active permissions (matching Mainnet #89198777 tx 251).
	if err := st.Properties.PutInt64([]byte("ALLOW_TVM_SOLIDITY_059"), 1); err != nil {
		t.Fatal(err)
	}
	d2 := applyInSession(t, st, d, createTx(t, owner, makeSweeper(missingWithFlag)), 3)
	r2 := applyInSession(t, st, d, triggerTx(t, owner, d2.Receipts[0].ContractAddress, nil), 4).Receipts[0]
	if r2.Reverted {
		t.Fatalf("with solidity059 reverted: %s", r2.Result)
	}
	acct, err := st.Accounts.Get(missingWithFlag)
	if err != nil {
		t.Fatalf("with solidity059 missing beneficiary not created: %v", err)
	}
	if acct.Type != core.AccountType_Normal || acct.Balance != 0 || acct.CreateTime != 1_798_271_370_000 {
		t.Fatalf("unexpected beneficiary account: %+v", acct)
	}
	if acct.OwnerPermission == nil || len(acct.ActivePermission) != 1 || acct.ActivePermission[0].Id != 2 {
		t.Fatalf("beneficiary missing default multi-sign permissions: owner=%v active=%v", acct.OwnerPermission, acct.ActivePermission)
	}
}

func TestSelfDestructBlackholeLiquidAndStake(t *testing.T) {
	for _, tokens := range []int64{0, 1} {
		owner, hole := addr21(80), addr21(81)
		a := &core.Account{Address: owner, Balance: 30, Allowance: 12, AssetV2: map[string]int64{"1000001": 9}, UnfrozenV2: []*core.Account_UnFreezeV2{{UnfreezeAmount: 7, UnfreezeExpireTime: 3000}}}
		w := tip944World(t, a, 1, 1, 14)
		w.ctx.Block.BlackHoleAddress = hole
		checkVMError(t, w.st.Properties.PutInt64([]byte("ALLOW_TVM_SELFDESTRUCT_RESTRICTION"), 0))
		checkVMError(t, w.st.Properties.PutInt64([]byte("ALLOW_TVM_TRANSFER_TRC10"), tokens))
		checkVMError(t, w.st.Accounts.Put(&core.Account{Address: hole, Balance: -100, AssetV2: map[string]int64{"1000001": 4}}))
		if n, err := w.TVMSelfDestruct(owner, owner); err != nil || n != 7 {
			t.Fatal(n, err)
		}
		if !w.load(owner).selfDestructed || !w.load(owner).destroyChild {
			t.Fatal("missing destructive marker")
		}
		checkVMError(t, w.Flush())
		got, err := w.st.Accounts.Get(hole)
		checkVMError(t, err)
		if got.Balance != -100+7+42*tokens || got.AssetV2["1000001"] != 4+9*tokens {
			t.Fatalf("transfer=%d received %v", tokens, got)
		}
		if _, err := w.st.Accounts.Get(owner); !errors.Is(err, db.ErrNotFound) {
			t.Fatal("owner survived", err)
		}
	}
}

func TestSelfDestructMarkerForkAndRevert(t *testing.T) {
	for _, active := range []byte{0, 1} {
		owner, other := addr21(71), addr21(72)
		w := tip944World(t, &core.Account{Address: owner, Balance: 3e6}, 1, 1, 14)
		checkVMError(t, w.st.Accounts.Put(&core.Account{Address: other, Balance: 1}))
		checkVMError(t, w.st.Properties.SaveLatestBlockHeaderTimestamp(1_700_000_000_000))
		checkVMError(t, w.st.DB.Put([]byte("p/FORK_VERSION_37"), []byte{active}))
		snap := w.Snapshot()
		if _, err := w.TVMSelfDestruct(owner, owner); err != nil {
			t.Fatal(err)
		}
		if !w.load(owner).selfDestructed || w.load(owner).destroyChild {
			t.Fatal("restricted self marker")
		}
		ok, err := w.TVMFreezeBalanceV2(owner, 1e6, 0)
		if ok != (active == 0) || errors.Is(err, tvm.ErrOutOfTime) != (active == 1) {
			t.Fatal(active, ok, err)
		}
		if _, err := w.TVMSelfDestruct(other, owner); errors.Is(err, tvm.ErrOutOfTime) != (active == 1) {
			t.Fatal(active, err)
		}
		if w.load(other).selfDestructed != (active == 0) {
			t.Fatal("wrong beneficiary failure state")
		}
		w.RevertToSnapshot(snap)
		if ok, err := w.TVMFreezeBalanceV2(owner, 1e6, 0); !ok || err != nil {
			t.Fatal("reverted marker remained", err)
		}
	}
}

type suicideCheckpoint struct{ *db.MemKV }

func (*suicideCheckpoint) CheckpointView() {}

func TestSelfDestructSignedCheckpointBalance(t *testing.T) {
	st := state.New(db.NewDatabase(&suicideCheckpoint{db.NewMemKV()}))
	owner, hole, other := addr21(91), addr21(92), addr21(93)
	for key, value := range map[string]int64{"ALLOW_HIGHER_LIMIT_FOR_MAX_CPU_TIME_OF_ONE_TX": 1, "ALLOW_TVM_SELFDESTRUCT_RESTRICTION": 0, "ALLOW_TVM_FREEZE": 0, "ALLOW_TVM_VOTE": 0, "UNFREEZE_DELAY_DAYS": 0, "ALLOW_TVM_TRANSFER_TRC10": 1} {
		checkVMError(t, st.Properties.PutInt64([]byte(key), value))
	}
	for addr, bal := range map[string]int64{string(owner): 15, string(hole): -20, string(other): -20} {
		checkVMError(t, st.Accounts.Put(&core.Account{Address: []byte(addr), Balance: bal}))
	}
	w := voteWorld(st)
	w.ctx.Block.BlackHoleAddress = hole
	if _, err := w.TVMSelfDestruct(owner, owner); err != nil {
		t.Fatal(err)
	}
	// Read the working balance before Flush. DataWord(long) zero-extends
	// the low eight bytes even for a negative Java long.
	code := append(vmPushBytes(hole[1:]), byte(tvm.BALANCE), 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3)
	r := tvm.NewEVM(w, tvm.BlockContext{}, tvm.LatestVMConfig()).Execute(&tvm.Contract{Self: other, Code: code}, nil, 10000)
	want := make([]byte, 32)
	binary.BigEndian.PutUint64(want[24:], ^uint64(4))
	if r.Err != nil || !bytes.Equal(r.Return, want) {
		t.Fatalf("BALANCE after self-destruction = %x, %v, want %x", r.Return, r.Err, want)
	}
	self, err := w.TVMSelfBalance(hole, 0)
	if err != nil || self.Bytes32() != [32]byte(want) {
		t.Fatalf("SELFBALANCE = %v, %v", self, err)
	}
	if w.load(other).balanceErr == nil {
		t.Fatal("negative non-Blackhole balance accepted")
	}
	checkVMError(t, w.Flush())
	a, err := st.Accounts.Get(hole)
	if err != nil || a.Balance != -5 {
		t.Fatal(a, err)
	}
}

func TestBlackholeCreditsCrossZero(t *testing.T) {
	hole, first, second := addr21(81), addr21(82), addr21(83)
	st, _ := newState(t, hole, math.MinInt64)
	checkVMError(t, st.Properties.PutInt64([]byte("ALLOW_TVM_TRANSFER_TRC10"), 1))
	checkVMError(t, st.Accounts.Put(&core.Account{Address: first, Balance: math.MaxInt64, Type: core.AccountType_Contract}))
	checkVMError(t, st.Accounts.Put(&core.Account{Address: second, Balance: 6, Type: core.AccountType_Contract}))
	checkVMError(t, st.Contracts.PutCode(second, []byte{byte(tvm.STOP)}))
	w := voteWorld(st)
	w.ctx.Block.BlackHoleAddress = hole
	if _, _, err := ConstantCall(st, w.ctx.Block, hole, second, nil, 1); !errors.Is(err, ErrInsufficientBalance) {
		t.Fatalf("negative Blackhole funding a call: %v", err)
	}
	if _, err := w.TVMSelfDestruct(first, first); err != nil {
		t.Fatal(err)
	}
	if got := w.GetBalance(hole); !got.IsUint64() || got.Uint64() != math.MaxUint64 || !w.TVMSpendableBalance(hole).IsZero() {
		t.Fatalf("expected observable -1 and no spendable balance, got %v", got)
	}
	if _, err := w.TVMSelfDestruct(second, second); err != nil {
		t.Fatal(err)
	}
	checkVMError(t, w.Flush())
	got, err := st.Accounts.Get(hole)
	if err != nil || got.Balance != 5 {
		t.Fatal(got, err)
	}
}

func TestBlackholeTokenSweepAfterRevertedChild(t *testing.T) {
	owner, hole, child := addr21(61), addr21(62), addr21(63)
	st, _ := newState(t, owner, 0)
	checkVMError(t, st.Properties.PutInt64([]byte("ALLOW_TVM_TRANSFER_TRC10"), 1))
	checkVMError(t, st.Accounts.Put(&core.Account{Address: owner, Type: core.AccountType_Contract, AssetV2: map[string]int64{"1000001": 9}}))
	checkVMError(t, st.Accounts.Put(&core.Account{Address: hole}))
	checkVMError(t, st.Contracts.PutCode(child, []byte{0x60, 0, 0x60, 0, 0xfd}))
	w := voteWorld(st)
	w.ctx.Block.BlackHoleAddress = hole
	if n, err := w.TVMTokenBalance(hole, 1000001); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	// CALL a reverting child, then ADDRESS SELFDESTRUCT in the parent.
	code := bytes.Repeat([]byte{0x60, 0}, 5)
	code = append(code, vmPushBytes(child[1:])...)
	code = append(code, 0x61, 0x80, 0, byte(tvm.CALL), byte(tvm.POP), byte(tvm.ADDRESS), byte(tvm.SELFDESTRUCT))
	evm := tvm.NewEVM(w, tvm.BlockContext{}, tvm.LatestVMConfig())
	reverted := false
	evm.SetBaseEnergyTracer(func(depth, pc int, op tvm.OpCode, _ uint64) {
		if depth == 1 && op == tvm.REVERT {
			reverted = true
		}
	})
	r := evm.Execute(&tvm.Contract{Self: owner, Code: code}, nil, 100000)
	if r.Err != nil || !reverted {
		t.Fatalf("child REVERT=%t, execution=%+v", reverted, r)
	}
	checkVMError(t, w.Flush())
	got, err := st.Accounts.Get(hole)
	if err != nil || got.AssetV2["1000001"] != 9 {
		t.Fatal(got, err)
	}
}
