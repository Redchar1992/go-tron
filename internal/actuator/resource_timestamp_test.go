package actuator

import (
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// ReceiptCapsule.payEnergyBill returns immediately for zero TOTAL energy.
// For a positive bill, both a distinct origin's zero share and a fully burned
// caller share still go through EnergyProcessor.useEnergy(0, headSlot).
func TestEnergyOperationAndConsumeClocks(t *testing.T) {
	for _, test := range []struct {
		name   string
		code   []byte
		energy int64
	}{{"zero total", []byte{0x00}, 0}, {"zero shares but positive total", []byte{0x60, 1, 0x00}, 3}} {
		t.Run(test.name, func(t *testing.T) {
			const parentMS = int64(1_790_157_948_000)
			caller, origin, contract := addr21(10), addr21(11), addr21(12)
			st, _ := newState(t, caller, 1_000_000)
			for _, a := range [][]byte{caller, origin} {
				if e := st.Accounts.Put(&core.Account{Address: a, Balance: 1_000_000, LatestOprationTime: 25, AccountResource: &core.Account_AccountResource{LatestConsumeTimeForEnergy: 7}}); e != nil {
					t.Fatal(e)
				}
			}
			if e := st.Properties.SaveLatestBlockHeaderTimestamp(parentMS); e != nil {
				t.Fatal(e)
			}
			if e := st.Accounts.Put(&core.Account{Address: contract, Type: core.AccountType_Contract}); e != nil {
				t.Fatal(e)
			}
			if e := st.Contracts.PutCode(contract, test.code); e != nil {
				t.Fatal(e)
			}
			if e := st.Contracts.PutMetadata(&core.SmartContract{ContractAddress: contract, OriginAddress: origin, ConsumeUserResourcePercent: 100, OriginEnergyLimit: 1}); e != nil {
				t.Fatal(e)
			}
			out, e := Apply(st, triggerTx(t, caller, contract, nil), BlockContext{Number: 86495208, Version: 37, Timestamp: parentMS + 3000})
			if e != nil || len(out.Receipts) != 1 {
				t.Fatalf("%+v %v", out, e)
			}
			bill := out.Receipts[0].Energy
			if bill.EnergyUsageTotal != test.energy || bill.OriginEnergyUsage != 0 || bill.EnergyUsage != 0 {
				t.Fatalf("wrong controlled energy %+v", bill)
			}
			op, slot := int64(25), int64(7)
			if test.energy > 0 {
				op, slot = parentMS, parentMS/3000
			}
			for _, addr := range [][]byte{caller, origin} {
				a, e := st.Accounts.Get(addr)
				if e != nil || a.LatestOprationTime != op || a.AccountResource.LatestConsumeTimeForEnergy != slot {
					t.Fatalf("payer %x clock %v want %d ms/%d slots", addr, a, op, slot)
				}
			}
		})
	}
}
