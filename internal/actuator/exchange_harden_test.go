package actuator

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

const exchangeTestToken = "1005057"

func newExchangeTestState(t *testing.T, owner []byte, trx, tokens, harden int64) *state.State {
	t.Helper()
	st := state.New(db.NewDatabase(db.NewMemKV()))
	if err := st.Properties.PutInt64([]byte("ALLOW_HARDEN_EXCHANGE_CALCULATION"), harden); err != nil {
		t.Fatal(err)
	}
	if err := st.Accounts.Put(&core.Account{
		Address: owner, Balance: 2_000_000_000, AssetV2: map[string]int64{exchangeTestToken: 2_000_000_000},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Exchanges.Put(&core.Exchange{
		ExchangeId: 1, CreatorAddress: owner,
		FirstTokenId: []byte("_"), FirstTokenBalance: trx,
		SecondTokenId: []byte(exchangeTestToken), SecondTokenBalance: tokens,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.SaveLatestExchangeNum(1); err != nil {
		t.Fatal(err)
	}
	return st
}

func checkExchangePool(t *testing.T, st *state.State, id, trx, tokens int64) {
	t.Helper()
	ex, err := st.Exchanges.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if ex.FirstTokenBalance != trx || ex.SecondTokenBalance != tokens {
		t.Fatalf("exchange %d reserves = %d/%d, want %d/%d", id, ex.FirstTokenBalance, ex.SecondTokenBalance, trx, tokens)
	}
}

func TestTIP836SafeExchangeOut(t *testing.T) {
	// Frozen outputs from java-tron GreatVoyage-v4.8.3 SafeExchangeProcessor.exchange.
	// Large buy reserves expose rounding in both StrictMath.pow calls and the
	// conversion back to decimal before truncation.
	for _, tc := range []struct {
		sell, buy, quantity, want int64
	}{
		{903, 737, 50, 38},
		{7, 1_000, 3, 299},
		{4_732_214, 2_202_692_725_330, 29_218, 13_516_579_895},
		{100_000_000_000_000, 137_438_953_472, 2_000_000_000_000, 2_694_881_440},
		{500_000_000_000_000, 1_000_000_000_000_000, 111, 0},
		{500_000_000_000_000, 1_000_000_000_000_000, 112, 444},
		{1, 1_000_000_000_000_000, 1, 500_000_000_000_172},
		{1, 1_000_000_000_000_000, 3, 749_999_999_999_993},
		{1, 10_140_000_000_000, 2_897_000_000_000, 10_140_000_000_000},
		{1, 1_000_000_000_000_000, 999_999_999_999_999, 1_000_000_000_000_098},
	} {
		got, err := safeExchangeOut(tc.sell, tc.buy, tc.quantity)
		if err != nil || got != tc.want {
			t.Errorf("safeExchangeOut(%d, %d, %d) = %d, %v, want %d", tc.sell, tc.buy, tc.quantity, got, err, tc.want)
		}
	}
	if _, err := safeExchangeOut(math.MaxInt64, 1, 1); !errors.Is(err, errExchangeOverflow) {
		t.Fatalf("sell reserve overflow: %v", err)
	}
}

func TestTIP836TransactionQuote(t *testing.T) {
	owner := addr21(0x31)
	const reserve = 10_000_000_000_000
	// Selling the second token yields one more unit with the hardened quote.
	for _, tc := range []struct{ harden, want int64 }{
		{0, 196_078_431_372},
		{1, 196_078_431_373},
	} {
		st := newExchangeTestState(t, owner, reserve, 50, tc.harden)
		swap := func(minimum int64) *core.Transaction {
			return wrapContractTx(t, core.Transaction_Contract_ExchangeTransactionContract, &core.ExchangeTransactionContract{
				OwnerAddress: owner, ExchangeId: 1, TokenId: []byte(exchangeTestToken), Quant: 1, Expected: minimum,
			})
		}
		if _, err := Apply(st, swap(tc.want+1), BlockContext{}); err == nil || !strings.Contains(err.Error(), "< expected") {
			t.Fatalf("harden=%d: minimum above quote: %v", tc.harden, err)
		}
		mustApply(t, st, swap(tc.want))
		checkExchangePool(t, st, 1, reserve-tc.want, 51)
		acct, err := st.Accounts.Get(owner)
		if err != nil || acct.GetBalance() != 2_000_000_000+tc.want || acct.GetAssetV2()[exchangeTestToken] != 1_999_999_999 {
			t.Fatalf("harden=%d: owner after swap = %v, %v", tc.harden, acct, err)
		}
	}
}

func TestTIP836WithdrawalPrecision(t *testing.T) {
	owner := addr21(0x31)
	// Withdrawing one unit pays floor(tokens / 100000) = 3. The permitted
	// remainder is 0.0003, after HALF_UP rounding to four decimal places.
	for _, tc := range []struct {
		harden, tokens int64
		accept         bool
	}{
		{0, 300_030, false}, // double(3.0003) - 3 exceeds the tolerance
		{1, 300_030, true},  // equality is allowed in decimal
		{1, 300_034, true},
		{1, 300_035, false}, // half rounds up to 3.0004
	} {
		st := newExchangeTestState(t, owner, 100_000, tc.tokens, tc.harden)
		tx := wrapContractTx(t, core.Transaction_Contract_ExchangeWithdrawContract, &core.ExchangeWithdrawContract{
			OwnerAddress: owner, ExchangeId: 1, TokenId: []byte("_"), Quant: 1,
		})
		_, err := Apply(st, tx, BlockContext{})
		if tc.accept {
			if err != nil {
				t.Fatalf("%+v: %v", tc, err)
			}
			checkExchangePool(t, st, 1, 99_999, tc.tokens-3)
		} else if err == nil || !strings.Contains(err.Error(), "not precise enough") {
			t.Fatalf("%+v: want precision rejection, got %v", tc, err)
		}
	}
}

func TestTIP836ExchangeOverflow(t *testing.T) {
	owner := addr21(0x31)
	trx, token := []byte("_"), []byte(exchangeTestToken)
	for _, tc := range []struct {
		name          string
		first, second int64
		kind          core.Transaction_Contract_ContractType
		contract      proto.Message
		phase         string
	}{
		{"createFee", 10, 10, core.Transaction_Contract_ExchangeCreateContract, &core.ExchangeCreateContract{
			OwnerAddress: owner, FirstTokenId: trx, FirstTokenBalance: 1, SecondTokenId: token, SecondTokenBalance: 1,
		}, "validate"},
		{"injectOtherReserve", 1, math.MaxInt64, core.Transaction_Contract_ExchangeInjectContract, &core.ExchangeInjectContract{
			OwnerAddress: owner, ExchangeId: 1, TokenId: trx, Quant: 1,
		}, "validate"},
		// The quotient fits in validation, but multiplyExact fails in execution.
		{"injectProduct", 10_000_000_000, 10_000_000_000, core.Transaction_Contract_ExchangeInjectContract, &core.ExchangeInjectContract{
			OwnerAddress: owner, ExchangeId: 1, TokenId: trx, Quant: 1_000_000_000,
		}, "execute"},
		{"withdrawCredit", 10, 10, core.Transaction_Contract_ExchangeWithdrawContract, &core.ExchangeWithdrawContract{
			OwnerAddress: owner, ExchangeId: 1, TokenId: token, Quant: 1,
		}, "execute"},
		{"swapReserve", math.MaxInt64, 10, core.Transaction_Contract_ExchangeTransactionContract, &core.ExchangeTransactionContract{
			OwnerAddress: owner, ExchangeId: 1, TokenId: trx, Quant: 1, Expected: 1,
		}, "validate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newExchangeTestState(t, owner, tc.first, tc.second, 1)
			if err := st.Properties.PutInt64([]byte("EXCHANGE_CREATE_FEE"), math.MaxInt64); err != nil {
				t.Fatal(err)
			}
			before := &core.Account{Address: owner, Balance: math.MaxInt64, AssetV2: map[string]int64{exchangeTestToken: 2_000_000_000}}
			if err := st.Accounts.Put(before); err != nil {
				t.Fatal(err)
			}
			_, err := Apply(st, wrapContractTx(t, tc.kind, tc.contract), BlockContext{})
			if !errors.Is(err, errExchangeOverflow) || !strings.Contains(err.Error(), tc.phase+":") {
				t.Fatalf("want overflow during %s, got %v", tc.phase, err)
			}
			checkExchangePool(t, st, 1, tc.first, tc.second)
			if after, err := st.Accounts.Get(owner); err != nil || !proto.Equal(before, after) {
				t.Fatalf("owner after rejection = %v, %v", after, err)
			}
		})
	}
}

func TestTIP836RejectNegativeReserve(t *testing.T) {
	const limit = 1_000_000_000_000_000
	owner := addr21(0x31)
	st := newExchangeTestState(t, owner, 1, limit, 1)
	if err := st.Accounts.Put(&core.Account{Address: owner, Balance: limit}); err != nil {
		t.Fatal(err)
	}
	// The raw quote exceeds the buy reserve by 98 units.
	tx := wrapContractTx(t, core.Transaction_Contract_ExchangeTransactionContract, &core.ExchangeTransactionContract{
		OwnerAddress: owner, ExchangeId: 1, TokenId: []byte("_"), Quant: limit - 1, Expected: 1,
	})
	if _, err := Apply(st, tx, BlockContext{}); err == nil || !strings.Contains(err.Error(), "negative exchange reserve") {
		t.Fatalf("want negative reserve rejection, got %v", err)
	}
	checkExchangePool(t, st, 1, 1, limit)
}

func TestTIP937ExchangeCloseLevels(t *testing.T) {
	owner := addr21(0x31)
	trx, token := []byte("_"), []byte(exchangeTestToken)
	for _, tc := range []struct {
		kind              core.Transaction_Contract_ContractType
		contract          proto.Message
		open              [3]bool
		id, first, second int64
	}{
		{core.Transaction_Contract_ExchangeCreateContract, &core.ExchangeCreateContract{
			OwnerAddress: owner, FirstTokenId: trx, FirstTokenBalance: 2000, SecondTokenId: token, SecondTokenBalance: 200,
		}, [3]bool{true, false, false}, 2, 2000, 200},
		{core.Transaction_Contract_ExchangeInjectContract, &core.ExchangeInjectContract{
			OwnerAddress: owner, ExchangeId: 1, TokenId: trx, Quant: 100,
		}, [3]bool{true, false, false}, 1, 1100, 1100},
		{core.Transaction_Contract_ExchangeWithdrawContract, &core.ExchangeWithdrawContract{
			OwnerAddress: owner, ExchangeId: 1, TokenId: token, Quant: 100,
		}, [3]bool{true, true, false}, 1, 900, 900},
		{core.Transaction_Contract_ExchangeTransactionContract, &core.ExchangeTransactionContract{
			OwnerAddress: owner, ExchangeId: 1, TokenId: trx, Quant: 100, Expected: 90,
		}, [3]bool{true, false, false}, 1, 1100, 910},
	} {
		for level, open := range tc.open {
			t.Run(fmt.Sprintf("%s/level%d", tc.kind, level), func(t *testing.T) {
				st := newExchangeTestState(t, owner, 1000, 1000, 1)
				if err := ApplyProposalParameters(st, &core.Proposal{Parameters: map[int64]int64{101: int64(level)}}); err != nil {
					t.Fatal(err)
				}
				tx := wrapContractTx(t, tc.kind, tc.contract)
				if open {
					mustApply(t, st, tx)
					checkExchangePool(t, st, tc.id, tc.first, tc.second)
					return
				}
				want := fmt.Sprintf("%s is rejected by exchange close level %d", tc.kind, level)
				if _, err := Apply(st, tx, BlockContext{}); err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("want %q, got %v", want, err)
				}
				checkExchangePool(t, st, 1, 1000, 1000)
				if id, err := st.Properties.LatestExchangeNum(); err != nil || id != 1 {
					t.Fatalf("latest exchange = %d, %v, want 1", id, err)
				}
			})
		}
	}
}
