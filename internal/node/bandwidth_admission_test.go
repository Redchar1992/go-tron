package node

import (
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// With no energy stake, paying the wire fee leaves only five energy. Two PUSH1s
// cost six: the tx must be included as OUT_OF_ENERGY, not admitted to the VM at
// the original balance and subsequently rejected when billing bandwidth.
func TestManagerChargesBandwidthBeforeVMAdmission(t *testing.T) {
	m, gid := feeManager(t, 0)
	st := m.State()
	for key, val := range map[string]int64{"ALLOW_CREATION_OF_CONTRACTS": 1, "FREE_NET_LIMIT": 0, "TRANSACTION_FEE": 1000, "ENERGY_FEE": 100} {
		if e := st.Properties.PutInt64([]byte(key), val); e != nil {
			t.Fatal(e)
		}
	}
	target := signoffAddr(99)
	if e := st.Accounts.Put(&core.Account{Address: target, Type: core.AccountType_Contract}); e != nil {
		t.Fatal(e)
	}
	if e := st.Contracts.PutCode(target, []byte{0x60, 0x01, 0x60, 0x02, 0x00}); e != nil {
		t.Fatal(e)
	}
	p, e := anypb.New(&core.TriggerSmartContract{OwnerAddress: addrA, ContractAddress: target})
	if e != nil {
		t.Fatal(e)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{Expiration: shortFixtureExpirationMS, FeeLimit: 10_000_000, Contract: []*core.Transaction_Contract{{Type: core.Transaction_Contract_TriggerSmartContract, Parameter: p}}}}
	size, e := bandwidth.BillableSize(tx, true)
	if e != nil {
		t.Fatal(e)
	}
	if e = st.Accounts.Put(&core.Account{Address: addrA, Balance: int64(size)*1000 + 500}); e != nil {
		t.Fatal(e)
	}
	var fees []bandwidth.Receipt
	var execution []*actuator.Receipt
	m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = r })
	m.SetReceiptSink(func(_ int64, r []*actuator.Receipt) { execution = r })
	b := mkBlock(t, 1, gid, 3000, tx)
	b.BlockHeader.RawData.Version = 35
	if e = m.PushBlock(b); e != nil {
		t.Fatal(e)
	}
	if len(fees) != 1 || fees[0].NetFee != int64(size)*1000 || len(execution) != 1 {
		t.Fatalf("fees %+v, VM receipts %+v", fees, execution)
	}
	r := execution[0]
	if r.Result != "OUT_OF_ENERGY" || r.EnergyLimit != 5 || r.Energy.EnergyFee != 500 || bal(t, m, addrA) != 0 {
		t.Fatalf("VM %+v; balance %d", r, bal(t, m, addrA))
	}
}

func TestManagerChargesActivationSurchargeWithStakedBandwidth(t *testing.T) {
	m, gid := feeManager(t, 0)
	st := m.State()
	for key, val := range map[string]int64{"CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT": 1_000_000, "CREATE_NEW_ACCOUNT_BANDWIDTH_RATE": 2, "TOTAL_NET_WEIGHT": 1, "TOTAL_NET_LIMIT": 1_000_000} {
		if e := st.Properties.PutInt64([]byte(key), val); e != nil {
			t.Fatal(e)
		}
	}
	if e := st.Accounts.Put(&core.Account{Address: addrA, Balance: 1_000_123, Frozen: []*core.Account_Frozen{{FrozenBalance: 1_000_000}}}); e != nil {
		t.Fatal(e)
	}
	tx := timedTransfer(t, addrA, addrC, 123)
	var fees []bandwidth.Receipt
	m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = r })
	if e := m.PushBlock(mkBlock(t, 1, gid, 3000, tx)); e != nil {
		t.Fatal(e)
	}
	size, e := bandwidth.Size(tx)
	if e != nil {
		t.Fatal(e)
	}
	if len(fees) != 1 || fees[0].NetUsage != 2*int64(size) || fees[0].FreeNetUsage != 0 || fees[0].NetFee != 0 || fees[0].Fee != 1_000_000 || bal(t, m, addrA) != 0 || bal(t, m, addrC) != 123 {
		t.Fatalf("covered activation: %+v, balances %d/%d", fees, bal(t, m, addrA), bal(t, m, addrC))
	}
}
