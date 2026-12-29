package actuator

import (
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

func vmPushBytes(b []byte) []byte {
	op := byte(tvm.PUSH1) + byte(len(b)-1)
	out := make([]byte, 0, 1+len(b))
	out = append(out, op)
	out = append(out, b...)
	return out
}

// TestTriggerSmartContractCallTokenAndTransferAsset reproduces the Mainnet
// #89216124 -> #89216248 scenario: a TriggerSmartContract sends TRC10 tokens
// into a batch airdropper contract which uses CALLTOKEN (0xd0) to airdrop the
// tokens to a brand-new EOA, and a subsequent TransferAssetContract spends them.
func TestTriggerSmartContractCallTokenAndTransferAsset(t *testing.T) {
	const tokenID = 1005212
	owner := addr21(0x61)
	contractAddr := addr21(0x62)
	recipient := addr21(0x63)
	finalDst := addr21(0x64)

	st, d := newState(t, owner, 100_000_000)

	// Seed chain properties matching live Mainnet.
	for k, v := range map[string]int64{
		"ALLOW_SAME_TOKEN_NAME":    1,
		"ALLOW_TVM_TRANSFER_TRC10": 1,
		"ALLOW_MULTI_SIGN":         1,
		"ALLOW_TVM_SOLIDITY_059":   1,
		"ENERGY_FEE":               210,
	} {
		if err := st.Properties.PutInt64([]byte(k), v); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Properties.SaveLatestBlockHeaderTimestamp(1_700_000_000_000); err != nil {
		t.Fatal(err)
	}
	if err := d.Put(append([]byte("p/"), []byte("ACTIVE_DEFAULT_OPERATIONS")...), make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	if err := st.AssetIssues.Put(&core.AssetIssueContract{
		Id:           "1005212",
		Name:         []byte("TEST10"),
		OwnerAddress: owner,
		TotalSupply:  1_000_000_000,
	}, true); err != nil {
		t.Fatal(err)
	}
	if err := st.Accounts.Put(&core.Account{
		Address: owner,
		Balance: 100_000_000,
		AssetV2: map[string]int64{"1005212": 20_000_000},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Accounts.Put(&core.Account{
		Address: contractAddr,
		Type:    core.AccountType_Contract,
	}); err != nil {
		t.Fatal(err)
	}

	// Contract bytecode: forwards CALLTOKENVALUE of CALLTOKENID to `recipient` via CALLTOKEN (0xd0).
	var code []byte
	code = append(code, byte(tvm.PUSH1), 0)            // outSize
	code = append(code, byte(tvm.PUSH1), 0)            // outOff
	code = append(code, byte(tvm.PUSH1), 0)            // inSize
	code = append(code, byte(tvm.PUSH1), 0)            // inOff
	code = append(code, byte(tvm.CALLTOKENID))         // tokenId
	code = append(code, byte(tvm.CALLTOKENVALUE))      // tokenValue
	code = append(code, vmPushBytes(recipient[1:])...) // to
	code = append(code, byte(tvm.PUSH1)+1, 0x80, 0x00) // PUSH2 0x8000 gas
	code = append(code, byte(tvm.CALLTOKEN))
	code = append(code, byte(tvm.POP), byte(tvm.STOP))
	if err := st.Contracts.PutCode(contractAddr, code); err != nil {
		t.Fatal(err)
	}

	// 1) TriggerSmartContract with CallTokenValue=8888888, TokenId=1005212
	param, err := anypb.New(&core.TriggerSmartContract{
		OwnerAddress:    owner,
		ContractAddress: contractAddr,
		CallTokenValue:  8_888_888,
		TokenId:         tokenID,
	})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{
		RawData: &core.TransactionRaw{
			FeeLimit: 10_000_000,
			Contract: []*core.Transaction_Contract{{
				Type:      core.Transaction_Contract_TriggerSmartContract,
				Parameter: param,
			}},
		},
	}
	res := applyInSession(t, st, d, tx, 89216124)
	if len(res.Receipts) != 1 || res.Receipts[0].Result != "SUCCESS" {
		t.Fatalf("receipt = %+v, want SUCCESS", res.Receipts)
	}

	recAcct, err := st.Accounts.Get(recipient)
	if err != nil {
		t.Fatalf("recipient account missing after CALLTOKEN: %v", err)
	}
	if got := recAcct.AssetV2["1005212"]; got != 8_888_888 {
		t.Fatalf("recipient AssetV2[1005212] = %d, want 8888888", got)
	}
	ownerAcct, err := st.Accounts.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	if got := ownerAcct.AssetV2["1005212"]; got != 20_000_000-8_888_888 {
		t.Fatalf("owner AssetV2[1005212] = %d, want %d", got, 20_000_000-8_888_888)
	}

	// 2) Subsequent TransferAssetContract spends those airdropped tokens cleanly.
	tacParam, err := anypb.New(&core.TransferAssetContract{
		AssetName:    []byte("1005212"),
		OwnerAddress: recipient,
		ToAddress:    finalDst,
		Amount:       8_888_888,
	})
	if err != nil {
		t.Fatal(err)
	}
	tx2 := &core.Transaction{
		RawData: &core.TransactionRaw{
			Contract: []*core.Transaction_Contract{{
				Type:      core.Transaction_Contract_TransferAssetContract,
				Parameter: tacParam,
			}},
		},
	}
	applyInSession(t, st, d, tx2, 89216248)
	dstAcct, err := st.Accounts.Get(finalDst)
	if err != nil {
		t.Fatalf("finalDst missing: %v", err)
	}
	if got := dstAcct.AssetV2["1005212"]; got != 8_888_888 {
		t.Fatalf("finalDst AssetV2[1005212] = %d, want 8888888", got)
	}
}

// TestTriggerSmartContractCallTokenRevertAndSelfDestruct verifies:
// (a) top-level REVERT rolls back CallTokenValue TRC10 transfers cleanly;
// (b) receiving TRC10 via CallTokenValue and SELFDESTRUCTing in the same tx
// sweeps the newly received TRC10 tokens to the beneficiary.
func TestTriggerSmartContractCallTokenRevertAndSelfDestruct(t *testing.T) {
	const tokenID = 1005212
	owner := addr21(0x71)
	revertAddr := addr21(0x72)
	suicideAddr := addr21(0x73)
	beneficiary := addr21(0x74)

	st, d := newState(t, owner, 100_000_000)
	for k, v := range map[string]int64{
		"ALLOW_SAME_TOKEN_NAME":            1,
		"ALLOW_TVM_TRANSFER_TRC10":         1,
		"ALLOW_MULTI_SIGN":                 1,
		"ALLOW_TVM_SOLIDITY_059":           1,
		"ALLOW_TVM_SELFDESTRUCT_RESTRICTION": 1,
		"ENERGY_FEE":                       210,
	} {
		_ = st.Properties.PutInt64([]byte(k), v)
	}
	_ = st.Properties.SaveLatestBlockHeaderTimestamp(1_700_000_000_000)
	_ = st.AssetIssues.Put(&core.AssetIssueContract{
		Id: "1005212", Name: []byte("TEST10"), OwnerAddress: owner, TotalSupply: 1_000_000_000,
	}, true)
	_ = st.Accounts.Put(&core.Account{
		Address: owner, Balance: 100_000_000, AssetV2: map[string]int64{"1005212": 5000},
	})
	_ = st.Accounts.Put(&core.Account{Address: revertAddr, Type: core.AccountType_Contract})
	_ = st.Contracts.PutCode(revertAddr, []byte{byte(tvm.PUSH1), 0, byte(tvm.PUSH1), 0, byte(tvm.REVERT)})

	// (a) Top-level REVERT rolls back CallTokenValue
	param, _ := anypb.New(&core.TriggerSmartContract{
		OwnerAddress: owner, ContractAddress: revertAddr, CallTokenValue: 1000, TokenId: tokenID,
	})
	tx := &core.Transaction{
		RawData: &core.TransactionRaw{
			FeeLimit: 10_000_000,
			Contract: []*core.Transaction_Contract{{
				Type: core.Transaction_Contract_TriggerSmartContract, Parameter: param,
			}},
		},
	}
	res := applyInSession(t, st, d, tx, 10)
	if !res.Receipts[0].Reverted {
		t.Fatalf("expected REVERT receipt")
	}
	ownerAcct, _ := st.Accounts.Get(owner)
	cAcct, _ := st.Accounts.Get(revertAddr)
	if ownerAcct.AssetV2["1005212"] != 5000 || cAcct.AssetV2["1005212"] != 0 {
		t.Fatalf("reverted CallTokenValue leaked: owner=%d contract=%d", ownerAcct.AssetV2["1005212"], cAcct.AssetV2["1005212"])
	}

	// (b) Same-tx CallTokenValue + SELFDESTRUCT sweeps the newly received TRC10 to beneficiary
	_ = st.Accounts.Put(&core.Account{Address: suicideAddr, Type: core.AccountType_Contract})
	suicideCode := append(vmPushBytes(beneficiary[1:]), byte(tvm.SELFDESTRUCT))
	_ = st.Contracts.PutCode(suicideAddr, suicideCode)
	param2, _ := anypb.New(&core.TriggerSmartContract{
		OwnerAddress: owner, ContractAddress: suicideAddr, CallTokenValue: 1234, TokenId: tokenID,
	})
	tx2 := &core.Transaction{
		RawData: &core.TransactionRaw{
			FeeLimit: 10_000_000,
			Contract: []*core.Transaction_Contract{{
				Type: core.Transaction_Contract_TriggerSmartContract, Parameter: param2,
			}},
		},
	}
	res2 := applyInSession(t, st, d, tx2, 11)
	if res2.Receipts[0].Reverted {
		t.Fatalf("selfdestruct tx reverted: %+v", res2.Receipts[0])
	}
	benAcct, err := st.Accounts.Get(beneficiary)
	if err != nil {
		t.Fatalf("beneficiary missing after TRC10 selfdestruct sweep: %v", err)
	}
	if benAcct.AssetV2["1005212"] != 1234 {
		t.Fatalf("beneficiary AssetV2[1005212] = %d, want 1234", benAcct.AssetV2["1005212"])
	}
	sAcct, _ := st.Accounts.Get(suicideAddr)
	if sAcct.AssetV2["1005212"] != 0 {
		t.Fatalf("suicideAddr AssetV2[1005212] = %d, want 0", sAcct.AssetV2["1005212"])
	}
}
