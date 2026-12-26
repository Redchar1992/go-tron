package actuator

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func wrapContractTx(t *testing.T, typ core.Transaction_Contract_ContractType, msg proto.Message) *core.Transaction {
	t.Helper()
	p, err := anypb.New(msg)
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{
		RawData: &core.TransactionRaw{
			Contract: []*core.Transaction_Contract{{Type: typ, Parameter: p}},
		},
	}
}

func TestContractAdminActuators(t *testing.T) {
	owner := addr21(0x41)
	other := addr21(0x42)
	contractAddr := addr21(0x55)
	st, _ := newChainState(t, owner, 20_000_000_000, 10_000)
	_ = st.Accounts.Put(&core.Account{Address: other, Balance: 5_000_000})
	_ = st.Properties.PutInt64([]byte("CHANGE_DELEGATION"), 1)
	_ = st.Properties.PutInt64([]byte("ALLOW_SAME_TOKEN_NAME"), 1)

	if err := st.Contracts.PutMetadata(&core.SmartContract{
		OriginAddress:              owner,
		ContractAddress:            contractAddr,
		ConsumeUserResourcePercent: 100,
		OriginEnergyLimit:          10_000,
		Abi:                        &core.SmartContract_ABI{Entrys: []*core.SmartContract_ABI_Entry{{Name: "foo"}}},
	}); err != nil {
		t.Fatal(err)
	}

	// UpdateSettingContract
	txSet := wrapContractTx(t, core.Transaction_Contract_UpdateSettingContract, &core.UpdateSettingContract{
		OwnerAddress: owner, ContractAddress: contractAddr, ConsumeUserResourcePercent: 50,
	})
	if res, err := Apply(st, txSet, BlockContext{Number: 1, Timestamp: 10_000}); err != nil || res.Unhandled != 0 {
		t.Fatalf("UpdateSetting: res=%+v err=%v", res, err)
	}
	meta, _ := st.Contracts.GetMetadata(contractAddr)
	if meta.ConsumeUserResourcePercent != 50 {
		t.Fatalf("ConsumeUserResourcePercent = %d, want 50", meta.ConsumeUserResourcePercent)
	}

	// UpdateEnergyLimitContract
	txLim := wrapContractTx(t, core.Transaction_Contract_UpdateEnergyLimitContract, &core.UpdateEnergyLimitContract{
		OwnerAddress: owner, ContractAddress: contractAddr, OriginEnergyLimit: 99_000,
	})
	if res, err := Apply(st, txLim, BlockContext{Number: 1, Timestamp: 10_000}); err != nil || res.Unhandled != 0 {
		t.Fatalf("UpdateEnergyLimit: res=%+v err=%v", res, err)
	}
	meta, _ = st.Contracts.GetMetadata(contractAddr)
	if meta.OriginEnergyLimit != 99_000 {
		t.Fatalf("OriginEnergyLimit = %d, want 99000", meta.OriginEnergyLimit)
	}

	// ClearABIContract
	txClear := wrapContractTx(t, core.Transaction_Contract_ClearABIContract, &core.ClearABIContract{
		OwnerAddress: owner, ContractAddress: contractAddr,
	})
	if res, err := Apply(st, txClear, BlockContext{Number: 1, Timestamp: 10_000}); err != nil || res.Unhandled != 0 {
		t.Fatalf("ClearABI: res=%+v err=%v", res, err)
	}
	meta, _ = st.Contracts.GetMetadata(contractAddr)
	if meta.Abi != nil {
		t.Fatalf("expected Abi cleared, got %+v", meta.Abi)
	}

	// WitnessCreate + WitnessUpdate + UpdateBrokerage
	txWCreate := wrapContractTx(t, core.Transaction_Contract_WitnessCreateContract, &core.WitnessCreateContract{
		OwnerAddress: owner, Url: []byte("https://nile.example"),
	})
	if _, err := Apply(st, txWCreate, BlockContext{Number: 2, Timestamp: 13_000}); err != nil {
		t.Fatalf("WitnessCreate: %v", err)
	}
	txWUpd := wrapContractTx(t, core.Transaction_Contract_WitnessUpdateContract, &core.WitnessUpdateContract{
		OwnerAddress: owner, UpdateUrl: []byte("https://nile-v2.example"),
	})
	if _, err := Apply(st, txWUpd, BlockContext{Number: 2, Timestamp: 13_000}); err != nil {
		t.Fatalf("WitnessUpdate: %v", err)
	}
	w, _ := st.Witnesses.Get(owner)
	if w.Url != "https://nile-v2.example" {
		t.Fatalf("witness url = %q", w.Url)
	}
	txBrk := wrapContractTx(t, core.Transaction_Contract_UpdateBrokerageContract, &core.UpdateBrokerageContract{
		OwnerAddress: owner, Brokerage: 15,
	})
	if _, err := Apply(st, txBrk, BlockContext{Number: 2, Timestamp: 13_000}); err != nil {
		t.Fatalf("UpdateBrokerage: %v", err)
	}
	if b, _ := st.Delegation.GetBrokerage(owner); b != 15 {
		t.Fatalf("brokerage = %d, want 15", b)
	}

	// SetAccountIdContract
	txID := wrapContractTx(t, core.Transaction_Contract_SetAccountIdContract, &core.SetAccountIdContract{
		OwnerAddress: owner, AccountId: []byte("nile-owner-1"),
	})
	if _, err := Apply(st, txID, BlockContext{Number: 3, Timestamp: 16_000}); err != nil {
		t.Fatalf("SetAccountId: %v", err)
	}
	acc, _ := st.Accounts.Get(owner)
	if !bytes.Equal(acc.AccountId, []byte("nile-owner-1")) {
		t.Fatalf("AccountId = %q", acc.AccountId)
	}

	// AssetIssue + UpdateAsset + ParticipateAssetIssue
	txIssue := wrapContractTx(t, core.Transaction_Contract_AssetIssueContract, &core.AssetIssueContract{
		OwnerAddress: owner, Name: []byte("NILET"), Abbr: []byte("NLT"),
		TotalSupply: 1_000_000, TrxNum: 10, Num: 1, StartTime: 5_000, EndTime: 50_000,
	})
	if _, err := Apply(st, txIssue, BlockContext{Number: 4, Timestamp: 19_000}); err != nil {
		t.Fatalf("AssetIssue: %v", err)
	}
	txUpdAsset := wrapContractTx(t, core.Transaction_Contract_UpdateAssetContract, &core.UpdateAssetContract{
		OwnerAddress: owner, Description: []byte("desc"), Url: []byte("https://tok.example"), NewLimit: 500, NewPublicLimit: 1000,
	})
	if _, err := Apply(st, txUpdAsset, BlockContext{Number: 4, Timestamp: 19_000}); err != nil {
		t.Fatalf("UpdateAsset: %v", err)
	}
	txPart := wrapContractTx(t, core.Transaction_Contract_ParticipateAssetIssueContract, &core.ParticipateAssetIssueContract{
		OwnerAddress: other, ToAddress: owner, AssetName: []byte("1000001"), Amount: 1000,
	})
	if _, err := Apply(st, txPart, BlockContext{Number: 4, Timestamp: 19_000}); err != nil {
		t.Fatalf("ParticipateAssetIssue: %v", err)
	}
	otherAcc, _ := st.Accounts.Get(other)
	if otherAcc.AssetV2["1000001"] != 100 {
		t.Fatalf("participant AssetV2[1000001] = %d, want 100", otherAcc.AssetV2["1000001"])
	}
}

func TestAssetIssueUsesJavaTronTokenIDNumProperty(t *testing.T) {
	issuer := addr21(0x81)
	receiver := addr21(0x82)
	st, _ := newState(t, issuer, 5_000_000_000)
	_ = st.Properties.PutInt64([]byte("ALLOW_SAME_TOKEN_NAME"), 1)
	_ = st.Properties.PutInt64([]byte("TOKEN_ID_NUM"), 1007543)

	txIssue := wrapContractTx(t, core.Transaction_Contract_AssetIssueContract, &core.AssetIssueContract{
		OwnerAddress: issuer, Name: []byte("Coin"), Abbr: []byte("COIN"),
		TotalSupply: 1_000_000_000_000_000, TrxNum: 5_000_000, Num: 1_000_000,
		StartTime: 10_000, EndTime: 70_000, Precision: 6,
	})
	if _, err := Apply(st, txIssue, BlockContext{Number: 10, Timestamp: 15_000}); err != nil {
		t.Fatalf("AssetIssue: %v", err)
	}
	gotNum, ok, err := st.Properties.GetInt64([]byte("TOKEN_ID_NUM"))
	if err != nil || !ok || gotNum != 1007544 {
		t.Fatalf("TOKEN_ID_NUM = (%d, %v, %v), want 1007544", gotNum, ok, err)
	}
	issue, err := st.AssetIssues.Get([]byte("1007544"), true)
	if err != nil || issue.Id != "1007544" {
		t.Fatalf("AssetIssues.Get(1007544): issue=%+v err=%v", issue, err)
	}
	txXfer := wrapContractTx(t, core.Transaction_Contract_TransferAssetContract, &core.TransferAssetContract{
		AssetName: []byte("1007544"), OwnerAddress: issuer, ToAddress: receiver, Amount: 10_000_000,
	})
	if _, err := Apply(st, txXfer, BlockContext{Number: 11, Timestamp: 18_000}); err != nil {
		t.Fatalf("TransferAsset 1007544: %v", err)
	}
	recvAcc, err := st.Accounts.Get(receiver)
	if err != nil || recvAcc.AssetV2["1007544"] != 10_000_000 {
		t.Fatalf("receiver AssetV2[1007544] = %+v err=%v", recvAcc, err)
	}
}
