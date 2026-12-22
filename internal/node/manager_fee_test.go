package node

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	gotroncrypto "github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func feeManager(t *testing.T, balance int64) (*Manager, []byte) {
	t.Helper()
	m, gid := newManagerWithA(t)
	m.EnableFeeAccounting()
	if err := m.State().Accounts.Put(&core.Account{Address: addrA, Balance: balance}); err != nil {
		t.Fatal(err)
	}
	return m, gid
}

func TestManagerChargesBandwidthAfterFreeAllowance(t *testing.T) {
	m, gid := feeManager(t, 2_000_000)
	if err := m.State().Accounts.Put(&core.Account{Address: addrB}); err != nil {
		t.Fatal(err)
	}
	var got bandwidth.Receipt
	m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) {
		if len(rs) == 1 {
			got = rs[0]
		}
	})
	tx := timedTransfer(t, addrA, addrB, 100)
	tx.RawData.Data = bytes.Repeat([]byte{0x7f}, 6_000)
	size, err := bandwidth.Size(tx)
	if err != nil {
		t.Fatal(err)
	}
	b := mkBlock(t, 1, gid, 1000, tx)
	if err := m.PushBlock(b); err != nil {
		t.Fatal(err)
	}
	wantFee := int64(size) * bandwidth.Rate
	if got.Size != size || got.FreeNetUsage != 0 || got.NetUsage != 0 || got.NetFee != wantFee || got.Fee != wantFee {
		t.Fatalf("fee receipt = %+v, want size=%d free=0 fee=%d", got, size, wantFee)
	}
	if gotBal := bal(t, m, addrA); gotBal != 2_000_000-100-wantFee {
		t.Fatalf("sender balance = %d, want %d", gotBal, 2_000_000-100-wantFee)
	}
}

func TestManagerChargesAccountCreationFee(t *testing.T) {
	m, gid := feeManager(t, 2_000_000)
	// The post-proposal-67 system surcharge is separate from activation bandwidth.
	if err := m.State().Properties.PutInt64([]byte("CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT"), 1_000_000); err != nil {
		t.Fatal(err)
	}
	var got bandwidth.Receipt
	m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) {
		if len(rs) == 1 {
			got = rs[0]
		}
	})
	b := mkBlock(t, 1, gid, 1000, timedTransfer(t, addrA, addrC, 100))
	if err := m.PushBlock(b); err != nil {
		t.Fatal(err)
	}
	if got.AccountCreationFee != 1_000_000 || got.NetFee != 100_000 || got.Fee != 1_100_000 {
		t.Fatalf("fee receipt = %+v, want system 1M + bandwidth 100k", got)
	}
	if gotBal := bal(t, m, addrA); gotBal != 899_900 {
		t.Fatalf("sender balance = %d, want 899900", gotBal)
	}
	if gotBal := bal(t, m, addrC); gotBal != 100 {
		t.Fatalf("new receiver balance = %d, want 100", gotBal)
	}
}

func TestManagerChargesAccountCreateContractFee(t *testing.T) {
	m, gid := feeManager(t, 2_000_000)
	// The post-proposal-67 system surcharge is separate from activation bandwidth.
	if err := m.State().Properties.PutInt64([]byte("CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT"), 1_000_000); err != nil {
		t.Fatal(err)
	}
	var got bandwidth.Receipt
	m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) {
		if len(rs) == 1 {
			got = rs[0]
		}
	})
	param, err := anypb.New(&core.AccountCreateContract{
		OwnerAddress: addrA, AccountAddress: addrC, Type: core.AccountType_Normal,
	})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{Expiration: shortFixtureExpirationMS, Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_AccountCreateContract, Parameter: param,
	}}}}
	if err := m.PushBlock(mkBlock(t, 1, gid, 1000, tx)); err != nil {
		t.Fatal(err)
	}
	if got.AccountCreationFee != 1_000_000 || got.NetFee != 100_000 || got.Fee != 1_100_000 {
		t.Fatalf("fee receipt = %+v, want system 1M + bandwidth 100k", got)
	}
	if gotBal := bal(t, m, addrA); gotBal != 900_000 {
		t.Fatalf("creator balance = %d, want 900000", gotBal)
	}
	created, err := m.State().Accounts.Get(addrC)
	// feeManager starts at genesis (time 0); the child timestamp is not yet visible.
	if err != nil || created.GetCreateTime() != 0 || created.GetLatestOprationTime() != 0 {
		t.Fatalf("created account = %+v, err=%v", created, err)
	}
}

func TestManagerProcessesHighFrequencyTRC10Transfer(t *testing.T) {
	m, gid := feeManager(t, 2_000_000)
	if err := m.State().Accounts.Put(&core.Account{
		Address: addrA, Balance: 2_000_000, AssetV2: map[string]int64{"1002000": 100},
	}); err != nil {
		t.Fatal(err)
	}
	p, err := anypb.New(&core.TransferAssetContract{
		AssetName: []byte("1002000"), OwnerAddress: addrA, ToAddress: addrC, Amount: 40,
	})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{Expiration: shortFixtureExpirationMS, Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_TransferAssetContract, Parameter: p,
	}}}}
	requireMissingTRC10Issue(t, m, gid, tx)
	putMemoTestProperty(t, m.state.Properties, "ALLOW_SAME_TOKEN_NAME", 1)
	if err := m.state.AssetIssues.Put(&core.AssetIssueContract{Id: "1002000", Name: []byte("X"), OwnerAddress: addrB}, true); err != nil {
		t.Fatal(err)
	}
	if err := m.PushBlock(mkBlock(t, 1, gid, 1000, tx)); err != nil {
		t.Fatal(err)
	}
	owner, err := m.State().Accounts.Get(addrA)
	if err != nil {
		t.Fatal(err)
	}
	if owner.GetAssetV2()["1002000"] != 60 || owner.GetBalance() >= 2_000_000 {
		t.Fatalf("owner after TRC10 transfer = %+v", owner)
	}
	receiver, err := m.State().Accounts.Get(addrC)
	if err != nil {
		t.Fatal(err)
	}
	if receiver.GetAssetV2()["1002000"] != 40 {
		t.Fatalf("receiver asset = %d, want 40", receiver.GetAssetV2()["1002000"])
	}
}

func TestManagerFallsBackToFullFreeBandwidth(t *testing.T) {
	m, gid := feeManager(t, 2_000_000)
	if err := m.State().Accounts.Put(&core.Account{
		Address: addrB,
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.State().Properties.PutInt64([]byte("TOTAL_NET_LIMIT"), 100); err != nil {
		t.Fatal(err)
	}
	if err := m.State().Properties.PutInt64([]byte("TOTAL_NET_WEIGHT"), 1); err != nil {
		t.Fatal(err)
	}
	if err := m.State().Accounts.Put(&core.Account{
		Address: addrA,
		Balance: 2_000_000,
		Frozen:  []*core.Account_Frozen{{FrozenBalance: 1_000_000}},
	}); err != nil {
		t.Fatal(err)
	}
	var got bandwidth.Receipt
	m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { got = rs[0] })
	if err := m.PushBlock(mkBlock(t, 1, gid, 1000, timedTransfer(t, addrA, addrB, 100))); err != nil {
		t.Fatal(err)
	}
	if got.NetUsage != 0 || got.NetFee != 0 || got.FreeNetUsage != int64(got.Size) {
		t.Fatalf("fee receipt = %+v, want full free coverage with no stake consumed", got)
	}
}

func TestManagerRejectsInsufficientBandwidthFeeWithoutStateChange(t *testing.T) {
	m, gid := feeManager(t, 10_100)
	if err := m.State().Accounts.Put(&core.Account{Address: addrB}); err != nil {
		t.Fatal(err)
	}
	tx := timedTransfer(t, addrA, addrB, 100)
	tx.RawData.Data = bytes.Repeat([]byte{0x01}, 6_000)
	if err := m.PushBlock(mkBlock(t, 1, gid, 1000, tx)); err == nil {
		t.Fatal("insufficient fee unexpectedly accepted")
	}
	if m.Head().Num != 0 || bal(t, m, addrA) != 10_100 || bal(t, m, addrB) != 0 {
		t.Fatalf("failed fee charge changed state: head=%d A=%d B=%d", m.Head().Num, bal(t, m, addrA), bal(t, m, addrB))
	}
}

func TestFeeManagerStartsEnabled(t *testing.T) {
	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	if !m.feeAccounting {
		t.Fatal("new Manager has fee accounting disabled")
	}
}

func TestManagerChargesMultiSignFeeOnce(t *testing.T) {
	m, gid := feeManager(t, 3_000_000)
	first, err := gotroncrypto.NewBlockSignerHex("0000000000000000000000000000000000000000000000000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	second, err := gotroncrypto.NewBlockSignerHex("0000000000000000000000000000000000000000000000000000000000000002")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.State().Accounts.Put(&core.Account{
		Address: first.Address(), Balance: 3_000_000,
		OwnerPermission: &core.Permission{Type: core.Permission_Owner, Threshold: 2, Keys: []*core.Key{
			{Address: first.Address(), Weight: 1}, {Address: second.Address(), Weight: 1},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.State().Accounts.Put(&core.Account{Address: addrB}); err != nil {
		t.Fatal(err)
	}
	p, err := anypb.New(&core.TransferContract{OwnerAddress: first.Address(), ToAddress: addrB, Amount: 1})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{Expiration: shortFixtureExpirationMS, Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_TransferContract, Parameter: p,
	}}}}
	id := actuator.TxID(tx)
	for _, signer := range []*gotroncrypto.BlockSigner{first, second} {
		sig, err := signer.Sign(id)
		if err != nil {
			t.Fatal(err)
		}
		tx.Signature = append(tx.Signature, sig)
	}
	var got bandwidth.Receipt
	m.SetFeeReceiptSink(func(_ int64, receipts []bandwidth.Receipt) { got = receipts[0] })
	if err := m.PushBlock(mkBlock(t, 1, gid, 1000, tx)); err != nil {
		t.Fatalf("multi-sign transfer: %v", err)
	}
	if got.MultiSignFee != state.DefaultMultiSignFee || got.Fee != state.DefaultMultiSignFee {
		t.Fatalf("multi-sign receipt = %+v, want one %d-sun surcharge", got, state.DefaultMultiSignFee)
	}
	if balance := bal(t, m, first.Address()); balance != 3_000_000-1-state.DefaultMultiSignFee {
		t.Fatalf("multi-sign payer balance = %d, want %d", balance, 3_000_000-1-state.DefaultMultiSignFee)
	}
}
