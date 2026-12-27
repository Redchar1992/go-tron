package actuator

import (
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func TestExchangeLifecycleCreateInjectSwapWithdraw(t *testing.T) {
	d := db.NewDatabase(db.NewMemKV())
	st := state.New(d)
	owner := transferTestAddress(0x31)
	if err := st.Accounts.Put(&core.Account{
		Address: owner,
		Balance: 2_000_000_000, // 2000 TRX (covers 1024 TRX create fee + deposits)
		AssetV2: map[string]int64{"1005057": 10_000},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. ExchangeCreateContract matching Nile block #73934361 tx 6 shape ("_" + TRC10 "1005057")
	createParam, err := anypb.New(&core.ExchangeCreateContract{
		OwnerAddress:       owner,
		FirstTokenId:       []byte("_"),
		FirstTokenBalance:  1000,
		SecondTokenId:      []byte("1005057"),
		SecondTokenBalance: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	createTx := &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type:      core.Transaction_Contract_ExchangeCreateContract,
			Parameter: createParam,
		}},
	}}
	if _, err := Apply(st, createTx, BlockContext{Timestamp: 1000}); err != nil {
		t.Fatalf("ExchangeCreateContract failed: %v", err)
	}
	ex, err := st.Exchanges.Get(1)
	if err != nil {
		t.Fatalf("load exchange #1: %v", err)
	}
	if ex.GetFirstTokenBalance() != 1000 || ex.GetSecondTokenBalance() != 100 {
		t.Fatalf("exchange #1 balances = %d/%d, want 1000/100", ex.GetFirstTokenBalance(), ex.GetSecondTokenBalance())
	}
	acct, _ := st.Accounts.Get(owner)
	wantTRX := int64(2_000_000_000 - state.DefaultExchangeCreateFee - 1000)
	if acct.GetBalance() != wantTRX || acct.GetAssetV2()["1005057"] != 9900 {
		t.Fatalf("owner after create = trx:%d token:%d, want trx:%d token:9900", acct.GetBalance(), acct.GetAssetV2()["1005057"], wantTRX)
	}

	// 2. ExchangeInjectContract (+1000 TRX -> +100 token)
	injectParam, _ := anypb.New(&core.ExchangeInjectContract{
		OwnerAddress: owner,
		ExchangeId:   1,
		TokenId:      []byte("_"),
		Quant:        1000,
	})
	injectTx := &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type:      core.Transaction_Contract_ExchangeInjectContract,
			Parameter: injectParam,
		}},
	}}
	if _, err := Apply(st, injectTx, BlockContext{Timestamp: 2000}); err != nil {
		t.Fatalf("ExchangeInjectContract failed: %v", err)
	}
	ex, _ = st.Exchanges.Get(1)
	if ex.GetFirstTokenBalance() != 2000 || ex.GetSecondTokenBalance() != 200 {
		t.Fatalf("after inject balances = %d/%d, want 2000/200", ex.GetFirstTokenBalance(), ex.GetSecondTokenBalance())
	}

	// 3. ExchangeTransactionContract (sell 2000 TRX -> receive floor(200*2000/4000) = 100 token)
	swapParam, _ := anypb.New(&core.ExchangeTransactionContract{
		OwnerAddress: owner,
		ExchangeId:   1,
		TokenId:      []byte("_"),
		Quant:        2000,
		Expected:     100,
	})
	swapTx := &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type:      core.Transaction_Contract_ExchangeTransactionContract,
			Parameter: swapParam,
		}},
	}}
	if _, err := Apply(st, swapTx, BlockContext{Timestamp: 3000}); err != nil {
		t.Fatalf("ExchangeTransactionContract failed: %v", err)
	}
	ex, _ = st.Exchanges.Get(1)
	if ex.GetFirstTokenBalance() != 4000 || ex.GetSecondTokenBalance() != 100 {
		t.Fatalf("after swap balances = %d/%d, want 4000/100", ex.GetFirstTokenBalance(), ex.GetSecondTokenBalance())
	}

	// 4. ExchangeWithdrawContract (withdraw 2000 TRX -> 50 token)
	wdrParam, _ := anypb.New(&core.ExchangeWithdrawContract{
		OwnerAddress: owner,
		ExchangeId:   1,
		TokenId:      []byte("_"),
		Quant:        2000,
	})
	wdrTx := &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type:      core.Transaction_Contract_ExchangeWithdrawContract,
			Parameter: wdrParam,
		}},
	}}
	if _, err := Apply(st, wdrTx, BlockContext{Timestamp: 4000}); err != nil {
		t.Fatalf("ExchangeWithdrawContract failed: %v", err)
	}
	ex, _ = st.Exchanges.Get(1)
	if ex.GetFirstTokenBalance() != 2000 || ex.GetSecondTokenBalance() != 50 {
		t.Fatalf("after withdraw balances = %d/%d, want 2000/50", ex.GetFirstTokenBalance(), ex.GetSecondTokenBalance())
	}

	// 5. Full ExchangeWithdrawContract draining pool to 0/0 (matches Nile block #73934364 tx 40)
	fullWdrParam, _ := anypb.New(&core.ExchangeWithdrawContract{
		OwnerAddress: owner,
		ExchangeId:   1,
		TokenId:      []byte("1005057"),
		Quant:        50,
	})
	fullWdrTx := &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type:      core.Transaction_Contract_ExchangeWithdrawContract,
			Parameter: fullWdrParam,
		}},
	}}
	if _, err := Apply(st, fullWdrTx, BlockContext{Timestamp: 5000}); err != nil {
		t.Fatalf("full ExchangeWithdrawContract failed: %v", err)
	}
	ex, _ = st.Exchanges.Get(1)
	if ex.GetFirstTokenBalance() != 0 || ex.GetSecondTokenBalance() != 0 {
		t.Fatalf("after full withdraw balances = %d/%d, want 0/0", ex.GetFirstTokenBalance(), ex.GetSecondTokenBalance())
	}
}
