package actuator

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func newMarketTestState(t *testing.T, enabled bool) (*state.State, []byte, []byte) {
	t.Helper()
	st := state.New(db.NewDatabase(db.NewMemKV()))
	if err := st.Properties.PutInt64([]byte("ALLOW_SAME_TOKEN_NAME"), 1); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.PutInt64([]byte("ALLOW_BLACKHOLE_OPTIMIZATION"), 1); err != nil {
		t.Fatal(err)
	}
	if enabled {
		if err := st.Properties.PutInt64([]byte("ALLOW_MARKET_TRANSACTION"), 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Properties.PutInt64([]byte("MARKET_SELL_FEE"), 1_000_000); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.PutInt64([]byte("MARKET_CANCEL_FEE"), 500_000); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.SaveLatestBlockHeaderTimestamp(1_700_000_000_000); err != nil {
		t.Fatal(err)
	}

	maker := append([]byte{0x41}, bytes.Repeat([]byte{0x11}, 20)...)
	taker := append([]byte{0x41}, bytes.Repeat([]byte{0x22}, 20)...)

	if err := st.AssetIssues.Put(&core.AssetIssueContract{
		Id:           "1000001",
		Name:         []byte("TKN"),
		OwnerAddress: maker,
		TotalSupply:  1_000_000,
	}, true); err != nil {
		t.Fatal(err)
	}
	if err := st.Accounts.Put(&core.Account{
		Address: maker,
		Balance: 50_000_000,
		AssetV2: map[string]int64{"1000001": 10_000},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Accounts.Put(&core.Account{
		Address: taker,
		Balance: 50_000_000,
		AssetV2: map[string]int64{"1000001": 0},
	}); err != nil {
		t.Fatal(err)
	}
	return st, maker, taker
}

func wrapMarketContract(t *testing.T, ct core.Transaction_Contract_ContractType, p *anypb.Any) *core.Transaction {
	t.Helper()
	return &core.Transaction{
		RawData: &core.TransactionRaw{
			Contract: []*core.Transaction_Contract{{Type: ct, Parameter: p}},
		},
	}
}

func TestMarketDisabledGate(t *testing.T) {
	st, maker, _ := newMarketTestState(t, false)
	p, err := anypb.New(&core.MarketSellAssetContract{
		OwnerAddress:      maker,
		SellTokenId:       []byte("1000001"),
		SellTokenQuantity: 100,
		BuyTokenId:        []byte("_"),
		BuyTokenQuantity:  1_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	tx := wrapMarketContract(t, core.Transaction_Contract_MarketSellAssetContract, p)
	if _, err := Apply(st, tx, BlockContext{Number: 10, Timestamp: 1_700_000_003_000}); err == nil {
		t.Fatal("expected MarketSellAssetContract to fail when ALLOW_MARKET_TRANSACTION == 0")
	}
}

func TestMarketOrderMatchAndCancelLifecycle(t *testing.T) {
	st, maker, taker := newMarketTestState(t, true)
	blk := BlockContext{Number: 10, Timestamp: 1_700_000_003_000}

	// 1. Maker places order: sell 100 TKN for 2_000_000 sun (price = 20_000 sun/TKN).
	p1, _ := anypb.New(&core.MarketSellAssetContract{
		OwnerAddress:      maker,
		SellTokenId:       []byte("1000001"),
		SellTokenQuantity: 100,
		BuyTokenId:        []byte("_"),
		BuyTokenQuantity:  2_000_000,
	})
	res, err := Apply(st, wrapMarketContract(t, core.Transaction_Contract_MarketSellAssetContract, p1), blk)
	if err != nil || res.Unhandled != 0 {
		t.Fatalf("maker sell failed: res=%+v err=%v", res, err)
	}

	makerOrderID := state.MarketCalculateOrderID(maker, []byte("1000001"), []byte("_"), 0)
	mo, err := st.Market.GetOrder(makerOrderID)
	if err != nil || mo.GetState() != core.MarketOrder_ACTIVE || mo.GetSellTokenQuantityRemain() != 100 {
		t.Fatalf("maker order = %+v, err=%v", mo, err)
	}

	// 2. Taker partially fills: sell 1_000_000 sun to buy >= 40 TKN (matches at maker's better price: gets 50 TKN).
	p2, _ := anypb.New(&core.MarketSellAssetContract{
		OwnerAddress:      taker,
		SellTokenId:       []byte("_"),
		SellTokenQuantity: 1_000_000,
		BuyTokenId:        []byte("1000001"),
		BuyTokenQuantity:  40,
	})
	if _, err := Apply(st, wrapMarketContract(t, core.Transaction_Contract_MarketSellAssetContract, p2), blk); err != nil {
		t.Fatalf("taker partial fill failed: %v", err)
	}

	mo, err = st.Market.GetOrder(makerOrderID)
	if err != nil || mo.GetState() != core.MarketOrder_ACTIVE || mo.GetSellTokenQuantityRemain() != 50 {
		t.Fatalf("after partial fill maker order = %+v, err=%v", mo, err)
	}
	takerAcct, _ := st.Accounts.Get(taker)
	if takerAcct.GetAssetV2()["1000001"] != 50 {
		t.Fatalf("taker TKN = %d, want 50", takerAcct.GetAssetV2()["1000001"])
	}
	// Taker started 50M - 1M fee - 1M sell = 48M
	if takerAcct.GetBalance() != 48_000_000 {
		t.Fatalf("taker TRX = %d, want 48000000", takerAcct.GetBalance())
	}
	makerAcct, _ := st.Accounts.Get(maker)
	// Maker started 50M - 1M fee + 1M received = 50M
	if makerAcct.GetBalance() != 50_000_000 {
		t.Fatalf("maker TRX = %d, want 50000000", makerAcct.GetBalance())
	}

	// 3. Maker cancels remaining 50 TKN.
	p3, _ := anypb.New(&core.MarketCancelOrderContract{
		OwnerAddress: maker,
		OrderId:      makerOrderID,
	})
	if _, err := Apply(st, wrapMarketContract(t, core.Transaction_Contract_MarketCancelOrderContract, p3), blk); err != nil {
		t.Fatalf("cancel order failed: %v", err)
	}

	mo, err = st.Market.GetOrder(makerOrderID)
	if err != nil || mo.GetState() != core.MarketOrder_CANCELED || mo.GetSellTokenQuantityRemain() != 0 {
		t.Fatalf("canceled order = %+v, err=%v", mo, err)
	}
	makerAcct, _ = st.Accounts.Get(maker)
	// Maker had 10_000 - 100 + 50 refunded = 9_950 TKN; TRX = 50M - 500k cancel fee = 49.5M
	if makerAcct.GetAssetV2()["1000001"] != 9_950 || makerAcct.GetBalance() != 49_500_000 {
		t.Fatalf("maker after cancel: TKN=%d TRX=%d", makerAcct.GetAssetV2()["1000001"], makerAcct.GetBalance())
	}
	// Pair price count must be cleaned up to 0.
	pairKey := state.MarketCreatePairKey([]byte("1000001"), []byte("_"))
	if n, err := st.Market.GetPriceNum(pairKey); err != nil || n != 0 {
		t.Fatalf("price num after cancel = %d, err=%v; want 0", n, err)
	}
	// Total burned fees: 1M + 1M + 500k = 2.5M sun
	burned, ok, err := st.Properties.GetInt64([]byte("BURN_TRX_AMOUNT"))
	if err != nil || !ok || burned != 2_500_000 {
		t.Fatalf("BURN_TRX_AMOUNT = %d (ok=%v, err=%v), want 2500000", burned, ok, err)
	}
}
