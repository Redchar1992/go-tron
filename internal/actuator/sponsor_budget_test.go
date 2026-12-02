package actuator

import (
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Two PUSH1s followed by STOP cost exactly six. These are different contracts
// with identical code; only the signed caller / immutable deployer terms vary.
func TestTriggerAdmitsEnergyFromContractDeployer(t *testing.T) {
	for _, tc := range []struct {
		name                                            string
		percent, cap, balance, stake, fee, used, origin int64
		status                                          string
	}{
		{"origin pays with empty caller", 0, 6, 0, 6, 0, 6, 6, "SUCCESS"},
		{"cap one short", 0, 5, 0, 6, 0, 5, 5, "OUT_OF_ENERGY"},
		{"cap one over", 0, 7, 0, 6, 0, 6, 6, "SUCCESS"},
		{"proto default cap", 0, 0, 0, 6, 0, 6, 6, "SUCCESS"},
		{"ratio bound below", 50, 10, 299, 10, 1000, 4, 2, "OUT_OF_ENERGY"},
		{"ratio bound exact", 50, 10, 300, 10, 1000, 6, 3, "SUCCESS"},
		{"fee cap below liquid", 50, 10, 1000, 10, 299, 4, 2, "OUT_OF_ENERGY"},
		{"no origin share", 100, 10, 300, 10, 1000, 3, 0, "OUT_OF_ENERGY"},
		{"insufficient stake", 50, 10, 300, 2, 1000, 5, 2, "OUT_OF_ENERGY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from, origin, contract := addr21(0x12), addr21(0x13), addr21(0x14)
			st, _ := newState(t, from, tc.balance)
			if err := st.Accounts.Put(&core.Account{Address: origin, AccountResource: &core.Account_AccountResource{FrozenBalanceForEnergy: &core.Account_Frozen{FrozenBalance: tc.stake * 1_000_000}}}); err != nil {
				t.Fatal(err)
			}
			if err := st.Accounts.Put(&core.Account{Address: contract, Type: core.AccountType_Contract}); err != nil {
				t.Fatal(err)
			}
			if err := st.Properties.PutInt64([]byte("TOTAL_ENERGY_WEIGHT"), 1); err != nil {
				t.Fatal(err)
			}
			if err := st.Properties.PutInt64([]byte("TOTAL_ENERGY_CURRENT_LIMIT"), 1); err != nil {
				t.Fatal(err)
			}
			if err := st.Contracts.PutCode(contract, []byte{0x60, 1, 0x60, 2, 0}); err != nil {
				t.Fatal(err)
			}
			if err := st.Contracts.PutMetadata(&core.SmartContract{ContractAddress: contract, OriginAddress: origin, ConsumeUserResourcePercent: tc.percent, OriginEnergyLimit: tc.cap}); err != nil {
				t.Fatal(err)
			}
			tx := triggerTx(t, from, contract, nil)
			tx.RawData.FeeLimit = tc.fee
			got, err := Apply(st, tx, BlockContext{Number: 86_495_208, Version: 32})
			if err != nil || len(got.Receipts) != 1 {
				t.Fatalf("no receipt: %v", err)
			}
			r := got.Receipts[0]
			if r.Result != tc.status || r.Energy.EnergyUsageTotal != tc.used || r.Energy.OriginEnergyUsage != tc.origin || r.Energy.EnergyFee != (tc.used-tc.origin)*100 {
				t.Fatalf("got %s %+v, want %s total=%d deployer=%d", r.Result, r.Energy, tc.status, tc.used, tc.origin)
			}
			callerAfter, err := st.Accounts.Get(from)
			if err != nil || callerAfter.GetBalance() != tc.balance-(tc.used-tc.origin)*100 {
				t.Fatal("caller debit", callerAfter, err)
			}
		})
	}
}
