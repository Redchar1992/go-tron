package actuator

import (
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

// TestVMSealedOutOfTimeHonorsTimeoutAndChargesFullBudget verifies that when a
// sealed block records ContractRet == OUT_OF_TIME (java-tron VMActuator.java:180-191),
// go-tron rolls back all VM state mutations (including callValue) and burns the full
// energy budget (e.g. Mainnet #89209675 tx 20 and #89218769 tx 10).
func TestVMSealedOutOfTimeHonorsTimeoutAndChargesFullBudget(t *testing.T) {
	owner := addr21(0x81)
	contractAddr := addr21(0x82)

	st, d := newState(t, owner, 50_000_000)
	_ = st.Properties.PutInt64([]byte("ENERGY_FEE"), 100)
	_ = st.Properties.SaveLatestBlockHeaderTimestamp(1_700_000_000_000)
	_ = st.Accounts.Put(&core.Account{Address: contractAddr, Type: core.AccountType_Contract})
	// Contract would store 0x42 at slot 0 and succeed if executed.
	code := []byte{byte(tvm.PUSH1), 0x42, byte(tvm.PUSH1), 0x00, byte(tvm.SSTORE), byte(tvm.STOP)}
	_ = st.Contracts.PutCode(contractAddr, code)

	param, err := anypb.New(&core.TriggerSmartContract{
		OwnerAddress:    owner,
		ContractAddress: contractAddr,
		CallValue:       1_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{
		RawData: &core.TransactionRaw{
			FeeLimit: 10_000_000, // 10 TRX -> 100,000 energy at 100 SUN/energy
			Contract: []*core.Transaction_Contract{{
				Type:      core.Transaction_Contract_TriggerSmartContract,
				Parameter: param,
			}},
		},
		Ret: []*core.Transaction_Result{{
			ContractRet: core.Transaction_Result_OUT_OF_TIME,
		}},
	}

	res := applyInSession(t, st, d, tx, 89218769)
	if len(res.Receipts) != 1 {
		t.Fatalf("receipts = %d, want 1", len(res.Receipts))
	}
	r := res.Receipts[0]
	if r.Result != "OUT_OF_TIME" || !r.Reverted {
		t.Fatalf("receipt = (result=%s reverted=%v), want (OUT_OF_TIME, true)", r.Result, r.Reverted)
	}
	if r.Energy.EnergyFee != 10_000_000 || r.Energy.EnergyUsageTotal != 100_000 {
		t.Fatalf("energy bill = %+v, want fee=10000000 usage=100000", r.Energy)
	}
	// Storage must NOT have been written, callValue must have been rolled back,
	// and owner paid only the 10 TRX energy fee.
	if val, present, err := st.Storage.Get(contractAddr, [32]byte{}); err != nil || present || val != ([32]byte{}) {
		t.Fatalf("OUT_OF_TIME mutated storage: val=%x present=%v err=%v", val, present, err)
	}
	ownerAcct, _ := st.Accounts.Get(owner)
	cAcct, _ := st.Accounts.Get(contractAddr)
	if ownerAcct.Balance != 40_000_000 || cAcct.Balance != 0 {
		t.Fatalf("balances = (owner=%d contract=%d), want (40000000, 0)", ownerAcct.Balance, cAcct.Balance)
	}
}

// TestVMEnforceBlockRevertPreventsCascade verifies that when EnforceBlockRevert
// is set (--warn-vm-mismatch live sync) and a sealed block recorded REVERT while
// local execution succeeded, storage/value writes are rolled back while preserving
// Receipt.Result == "SUCCESS" for mismatch observability.
func TestVMEnforceBlockRevertPreventsCascade(t *testing.T) {
	owner := addr21(0x83)
	contractAddr := addr21(0x84)

	st, d := newState(t, owner, 50_000_000)
	_ = st.Properties.PutInt64([]byte("ENERGY_FEE"), 100)
	_ = st.Properties.SaveLatestBlockHeaderTimestamp(1_700_000_000_000)
	_ = st.Accounts.Put(&core.Account{Address: contractAddr, Type: core.AccountType_Contract})
	code := []byte{byte(tvm.PUSH1), 0x99, byte(tvm.PUSH1), 0x00, byte(tvm.SSTORE), byte(tvm.STOP)}
	_ = st.Contracts.PutCode(contractAddr, code)

	param, _ := anypb.New(&core.TriggerSmartContract{
		OwnerAddress:    owner,
		ContractAddress: contractAddr,
		CallValue:       2_000_000,
	})
	tx := &core.Transaction{
		RawData: &core.TransactionRaw{
			FeeLimit: 10_000_000,
			Contract: []*core.Transaction_Contract{{
				Type:      core.Transaction_Contract_TriggerSmartContract,
				Parameter: param,
			}},
		},
		Ret: []*core.Transaction_Result{{
			ContractRet: core.Transaction_Result_REVERT,
		}},
	}

	d.BuildSession()
	res, err := Apply(st, tx, BlockContext{Number: 89213684, Timestamp: 1_700_000_003_000, Version: 35, EnforceBlockRevert: true})
	if err != nil {
		d.Revoke()
		t.Fatalf("apply: %v", err)
	}
	if _, err := d.Commit(); err != nil {
		t.Fatal(err)
	}
	r := res.Receipts[0]
	if r.Result != "SUCCESS" || r.Reverted {
		t.Fatalf("expected raw local SUCCESS preserved for warning, got result=%s reverted=%v", r.Result, r.Reverted)
	}
	if val, present, err := st.Storage.Get(contractAddr, [32]byte{}); err != nil || present || val != ([32]byte{}) {
		t.Fatalf("EnforceBlockRevert leaked storage write: val=%x present=%v err=%v", val, present, err)
	}
	cAcct, _ := st.Accounts.Get(contractAddr)
	if cAcct.Balance != 0 {
		t.Fatalf("EnforceBlockRevert leaked callValue: contract balance=%d", cAcct.Balance)
	}
}
