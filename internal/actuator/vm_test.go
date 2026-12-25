package actuator

import (
	"bytes"
	"encoding/hex"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// addr21 builds a 21-byte 0x41-prefixed TRON address filled with b.
func addr21(b byte) []byte {
	a := make([]byte, 21)
	a[0] = 0x41
	for i := 1; i < 21; i++ {
		a[i] = b
	}
	return a
}

// deployer wraps runtime code in a minimal init/deployer: CODECOPY the runtime (which the
// prefix places at code offset 0x0c) into memory and RETURN it. Works for runtime < 256 B.
func deployer(runtime []byte) []byte {
	n := byte(len(runtime))
	prefix := []byte{
		0x60, n, // PUSH1 len
		0x60, 0x0c, // PUSH1 0x0c (runtime offset in this init code)
		0x60, 0x00, // PUSH1 0x00 (dest mem offset)
		0x39,    // CODECOPY
		0x60, n, // PUSH1 len
		0x60, 0x00, // PUSH1 0x00
		0xf3, // RETURN
	}
	return append(prefix, runtime...)
}

func newState(t *testing.T, owner []byte, balance int64) (*state.State, *db.Database) {
	t.Helper()
	d := db.NewDatabase(db.NewMemKV())
	st := state.New(d)
	if err := st.Accounts.Put(&core.Account{Address: owner, Balance: balance}); err != nil {
		t.Fatal(err)
	}
	return st, d
}

func createTx(t *testing.T, owner, initCode []byte) *core.Transaction {
	t.Helper()
	param, err := anypb.New(&core.CreateSmartContract{
		OwnerAddress: owner,
		NewContract: &core.SmartContract{
			OriginAddress:              owner,
			Bytecode:                   initCode,
			ConsumeUserResourcePercent: 100,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type:      core.Transaction_Contract_CreateSmartContract,
			Parameter: param,
		}},
		FeeLimit: 1_000_000_000,
	}}
}

func triggerTx(t *testing.T, owner, contract, data []byte) *core.Transaction {
	t.Helper()
	param, err := anypb.New(&core.TriggerSmartContract{
		OwnerAddress:    owner,
		ContractAddress: contract,
		Data:            data,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type:      core.Transaction_Contract_TriggerSmartContract,
			Parameter: param,
		}},
		FeeLimit: 1_000_000_000,
	}}
}

// applyInSession mirrors the Manager: open a revoking session, apply, commit.
func applyInSession(t *testing.T, st *state.State, d *db.Database, tx *core.Transaction, num int64) ApplyResult {
	t.Helper()
	d.BuildSession()
	// Version 35 (tvm.LatestForkVersion) → all fork gates on, matching the modern era
	// these VM vectors were written for (the prior hardcoded tvm.LatestVMConfig()).
	res, err := Apply(st, tx, BlockContext{Number: num, Timestamp: num * 3000, Version: 35})
	if err != nil {
		d.Revoke()
		t.Fatalf("apply: %v", err)
	}
	if _, err := d.Commit(); err != nil {
		t.Fatal(err)
	}
	return res
}

var slot0 [32]byte // the all-zero storage key

// TestVMDeployAndTriggerPersists deploys a contract that stores 42 at slot 0 on trigger,
// then triggers it in a later block, and checks the code + storage persisted across the
// two separate transactions (each with its own StateDB adapter).
func TestVMDeployAndTriggerPersists(t *testing.T) {
	owner := addr21(0x11)
	st, d := newState(t, owner, 1_000_000_000_000)

	runtime := []byte{0x60, 0x2a, 0x60, 0x00, 0x55, 0x00} // PUSH1 42; PUSH1 0; SSTORE; STOP
	dep := applyInSession(t, st, d, createTx(t, owner, deployer(runtime)), 1)
	if len(dep.Receipts) != 1 {
		t.Fatalf("deploy receipts = %d, want 1", len(dep.Receipts))
	}
	addr := dep.Receipts[0].ContractAddress
	if dep.Receipts[0].Reverted {
		t.Fatal("deploy reverted")
	}

	code, err := st.Contracts.GetCode(addr)
	if err != nil {
		t.Fatalf("deployed code missing: %v", err)
	}
	if !bytes.Equal(code, runtime) {
		t.Fatalf("deployed code = %x, want %x", code, runtime)
	}

	// Storage is untouched until the contract is triggered.
	if _, present, _ := st.Storage.Get(addr, slot0); present {
		t.Fatal("slot 0 set before trigger")
	}

	trig := applyInSession(t, st, d, triggerTx(t, owner, addr, nil), 2)
	if trig.Receipts[0].Reverted {
		t.Fatalf("trigger reverted: %s", trig.Receipts[0].VMError)
	}
	if got := trig.Receipts[0].StorageWrites[hex.EncodeToString(addr)][hex.EncodeToString(slot0[:])]; got != "000000000000000000000000000000000000000000000000000000000000002a" {
		t.Fatalf("storage receipt delta = %q, want slot 0 -> 42", got)
	}

	v, present, err := st.Storage.Get(addr, slot0)
	if err != nil {
		t.Fatal(err)
	}
	if !present || v[31] != 0x2a {
		t.Fatalf("slot 0 = %x present=%v, want ...2a present=true", v, present)
	}
}

// TestVMRevertRollsBack triggers a contract that writes storage then REVERTs: the write
// must not persist, but the caller must still be charged for the consumed energy.
func TestVMRevertRollsBack(t *testing.T) {
	owner := addr21(0x22)
	st, d := newState(t, owner, 1_000_000_000_000)

	// PUSH1 42; PUSH1 0; SSTORE; PUSH1 0; PUSH1 0; REVERT
	runtime := []byte{0x60, 0x2a, 0x60, 0x00, 0x55, 0x60, 0x00, 0x60, 0x00, 0xfd}
	addr := applyInSession(t, st, d, createTx(t, owner, deployer(runtime)), 1).Receipts[0].ContractAddress

	before, _ := st.Accounts.Get(owner)
	trig := applyInSession(t, st, d, triggerTx(t, owner, addr, nil), 2)
	rec := trig.Receipts[0]

	if !rec.Reverted {
		t.Fatal("expected reverted trigger")
	}
	if len(rec.StorageWrites) != 0 || rec.StorageChanges == nil || len(rec.StorageChanges) != 0 {
		t.Fatalf("reverted receipt reported storage writes: %v", rec.StorageWrites)
	}
	if _, present, _ := st.Storage.Get(addr, slot0); present {
		t.Fatal("storage write survived a revert")
	}
	if rec.Energy.EnergyFee <= 0 {
		t.Fatalf("reverted tx charged no energy: %+v", rec.Energy)
	}
	after, _ := st.Accounts.Get(owner)
	if got := before.GetBalance() - after.GetBalance(); got != rec.Energy.EnergyFee {
		t.Fatalf("owner debited %d, want energy_fee %d", got, rec.Energy.EnergyFee)
	}
}

func TestVMTransactionStoragePreimages(t *testing.T) {
	owner := addr21(0x23)
	st, d := newState(t, owner, 1_000_000_000_000)
	// Write slot 1 twice, then delete slot 0. Report net changes in key
	// order, including the value left by the preceding transaction.
	runtime := []byte{0x60, 7, 0x60, 1, 0x55, 0x60, 8, 0x60, 1, 0x55, 0x60, 0, 0x60, 0, 0x55, 0}
	addr := applyInSession(t, st, d, createTx(t, owner, deployer(runtime)), 1).Receipts[0].ContractAddress
	word := func(n byte) (x [32]byte) { x[31] = n; return }
	if err := st.Storage.Put(addr, slot0, word(9)); err != nil {
		t.Fatal(err)
	}
	r := applyInSession(t, st, d, triggerTx(t, owner, addr, nil), 2).Receipts[0]
	hexWord := func(n byte) string { w := word(n); return hex.EncodeToString(w[:]) }
	id := hex.EncodeToString(addr)
	if !bytes.Equal(r.Origin, owner) || len(r.StorageChanges) != 2 ||
		r.StorageChanges[0] != (StorageChange{id, hexWord(0), hexWord(9), hexWord(0)}) ||
		r.StorageChanges[1] != (StorageChange{id, hexWord(1), hexWord(0), hexWord(8)}) {
		t.Fatalf("unexpected net changes: %+v", r)
	}
	again := applyInSession(t, st, d, triggerTx(t, owner, addr, nil), 3).Receipts[0]
	if again.StorageChanges == nil || len(again.StorageChanges) != 0 || again.Reverted {
		t.Fatal("a slot restored to its original value must not be a net change")
	}
}

// TestVMReceiptMatchesBill checks the receipt is the M3.3 energy Bill: with no staked
// energy (M3.5a), the caller burns the whole bill as TRX at the 100-sun floor price.
func TestVMReceiptMatchesBill(t *testing.T) {
	owner := addr21(0x33)
	st, d := newState(t, owner, 1_000_000_000_000)

	runtime := []byte{0x60, 0x2a, 0x60, 0x00, 0x55, 0x00}
	addr := applyInSession(t, st, d, createTx(t, owner, deployer(runtime)), 1).Receipts[0].ContractAddress

	rec := applyInSession(t, st, d, triggerTx(t, owner, addr, nil), 2).Receipts[0]
	e := rec.Energy
	if e.EnergyUsageTotal <= 0 {
		t.Fatalf("no energy consumed: %+v", e)
	}
	if e.EnergyUsage != 0 || e.OriginEnergyUsage != 0 {
		t.Fatalf("expected all-burned bill, got %+v", e)
	}
	if e.EnergyFee != e.EnergyUsageTotal*100 {
		t.Fatalf("energy_fee = %d, want total(%d) * 100", e.EnergyFee, e.EnergyUsageTotal)
	}
}

func TestVMTriggerSplitsEnergyUsingContractOriginMetadata(t *testing.T) {
	origin := addr21(0x44)
	caller := addr21(0x55)
	contract := addr21(0x66)
	st, d := newState(t, origin, 1_000_000_000_000)
	originAccount, err := st.Accounts.Get(origin)
	if err != nil {
		t.Fatal(err)
	}
	originAccount.AccountResource = &core.Account_AccountResource{
		FrozenBalanceForEnergy: &core.Account_Frozen{FrozenBalance: 1_000_000_000},
	}
	if err := st.Accounts.Put(originAccount); err != nil {
		t.Fatal(err)
	}
	if err := st.Accounts.Put(&core.Account{Address: caller, Balance: 1_000_000_000_000}); err != nil {
		t.Fatal(err)
	}
	if err := st.Accounts.Put(&core.Account{
		Address: contract,
		Type:    core.AccountType_Contract,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Contracts.PutCode(contract, []byte{0x60, 0x01, 0x60, 0x00, 0x55, 0x00}); err != nil {
		t.Fatal(err)
	}
	if err := st.Contracts.PutMetadata(&core.SmartContract{
		OriginAddress:              origin,
		ContractAddress:            contract,
		ConsumeUserResourcePercent: 50,
		OriginEnergyLimit:          1_000_000_000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.SeedGenesisDefaults(); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.PutInt64([]byte("TOTAL_ENERGY_WEIGHT"), 1); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.PutInt64([]byte("TOTAL_ENERGY_CURRENT_LIMIT"), 1_000_000_000); err != nil {
		t.Fatal(err)
	}

	beforeOrigin, err := st.Accounts.Get(origin)
	if err != nil {
		t.Fatal(err)
	}
	beforeCaller, err := st.Accounts.Get(caller)
	if err != nil {
		t.Fatal(err)
	}
	beforeOriginBalance := beforeOrigin.GetBalance()
	beforeCallerBalance := beforeCaller.GetBalance()
	trig := applyInSession(t, st, d, triggerTx(t, caller, contract, nil), 2)
	if len(trig.Receipts) != 1 {
		t.Fatalf("receipts = %d, want one", len(trig.Receipts))
	}
	bill := trig.Receipts[0].Energy
	if bill.OriginEnergyUsage <= 0 || bill.EnergyFee <= 0 {
		t.Fatalf("split bill = %+v, want origin usage and caller burn", bill)
	}
	afterOrigin, err := st.Accounts.Get(origin)
	if err != nil {
		t.Fatal(err)
	}
	afterCaller, err := st.Accounts.Get(caller)
	if err != nil {
		t.Fatal(err)
	}
	if afterOrigin.GetBalance() != beforeOriginBalance {
		t.Fatalf("origin balance changed from %d to %d", beforeOriginBalance, afterOrigin.GetBalance())
	}
	if got := beforeCallerBalance - afterCaller.GetBalance(); got != bill.EnergyFee {
		t.Fatalf("caller debit = %d, want energy fee %d", got, bill.EnergyFee)
	}
}

// TestVMTimestampSecondsAndCreateNoTrxHash verifies that TIMESTAMP (0x42)
// exposes block header seconds (ms / 1000) and top-level CreateSmartContract
// does not populate SmartContract.TrxHash (matching java-tron VMActuator +
// ProgramInvokeFactory).
func TestVMTimestampSecondsAndCreateNoTrxHash(t *testing.T) {
	owner := addr21(0x77)
	st, d := newState(t, owner, 1_000_000_000_000)

	// TIMESTAMP; PUSH1 0; MSTORE; PUSH1 32; PUSH1 0; RETURN
	runtime := []byte{0x42, 0x60, 0x00, 0x52, 0x60, 0x20, 0x60, 0x00, 0xf3}
	dep := applyInSession(t, st, d, createTx(t, owner, deployer(runtime)), 1)
	addr := dep.Receipts[0].ContractAddress

	meta, err := st.Contracts.GetMetadata(addr)
	if err != nil {
		t.Fatalf("read deployed metadata: %v", err)
	}
	if len(meta.GetTrxHash()) != 0 {
		t.Fatalf("CreateSmartContract unexpectedly set trx_hash = %x", meta.GetTrxHash())
	}

	d.BuildSession()
	res, err := Apply(st, triggerTx(t, owner, addr, nil), BlockContext{
		Number:    2,
		Timestamp: 1_798_145_877_000,
		Version:   37,
	})
	if err != nil {
		d.Revoke()
		t.Fatalf("trigger: %v", err)
	}
	if _, err := d.Commit(); err != nil {
		t.Fatal(err)
	}
	ret := res.Receipts[0].Return
	if len(ret) != 32 {
		t.Fatalf("return len = %d, want 32", len(ret))
	}
	var got uint64
	for _, b := range ret[24:32] {
		got = (got << 8) | uint64(b)
	}
	if got != 1_798_145_877 {
		t.Fatalf("TIMESTAMP = %d, want 1798145877 (seconds)", got)
	}
}
