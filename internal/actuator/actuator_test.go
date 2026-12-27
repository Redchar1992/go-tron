package actuator

import (
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func transferTx(t *testing.T, owner, to []byte, amount int64) *core.Transaction {
	t.Helper()
	param, err := anypb.New(&core.TransferContract{OwnerAddress: owner, ToAddress: to, Amount: amount})
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type:      core.Transaction_Contract_TransferContract,
			Parameter: param,
		}},
	}}
}

func accountCreateTx(t *testing.T, owner, account []byte) *core.Transaction {
	t.Helper()
	param, err := anypb.New(&core.AccountCreateContract{
		OwnerAddress: owner, AccountAddress: account, Type: core.AccountType_Normal,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type: core.Transaction_Contract_AccountCreateContract, Parameter: param,
		}},
	}}
}

func accountUpdateTx(t *testing.T, owner, name []byte) *core.Transaction {
	t.Helper()
	param, err := anypb.New(&core.AccountUpdateContract{OwnerAddress: owner, AccountName: name})
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type: core.Transaction_Contract_AccountUpdateContract, Parameter: param,
		}},
	}}
}

func transferTestAddress(last byte) []byte {
	a := make([]byte, 21)
	a[0], a[20] = 0x41, last
	return a
}

// Retain the old miniature wire forms as negative controls. In particular
// a short owner must not make the insufficient-funds test pass accidentally.
func TestTransferRejectsShortFixtures(t *testing.T) {
	st := state.New(db.NewDatabase(db.NewMemKV()))
	owner := []byte{0x41, 1, 2, 3}
	for _, tc := range []struct {
		tx   *core.Transaction
		want string
	}{
		{transferTx(t, owner, []byte{0x41, 9, 9, 9}, 300), "TransferContract invalid owner address: want 21 bytes, got 4"},
		{transferTx(t, transferTestAddress(1), []byte{0x41, 5}, 500), "TransferContract invalid to address: want 21 bytes, got 2"},
	} {
		if _, err := Apply(st, tc.tx, BlockContext{}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("want %q; got %v", tc.want, err)
		}
	}
}

func TestTransferApplyAndRollback(t *testing.T) {
	owner, to := transferTestAddress(1), transferTestAddress(9)
	d := db.NewDatabase(db.NewMemKV())
	st := state.New(d)
	if err := st.Accounts.Put(&core.Account{Address: owner, Balance: 1000}); err != nil {
		t.Fatal(err)
	}

	// Apply inside a revoking session, then revoke — state must be unchanged.
	d.BuildSession()
	if _, err := Apply(st, transferTx(t, owner, to, 300), BlockContext{}); err != nil {
		t.Fatal(err)
	}
	if a, _ := st.Accounts.Get(owner); a.GetBalance() != 700 {
		t.Fatalf("in-session owner balance = %d, want 700", a.GetBalance())
	}
	if a, _ := st.Accounts.Get(to); a.GetBalance() != 300 {
		t.Fatalf("in-session recipient balance = %d, want 300", a.GetBalance())
	}
	d.Revoke()
	if a, _ := st.Accounts.Get(owner); a.GetBalance() != 1000 {
		t.Fatalf("after revoke owner balance = %d, want 1000", a.GetBalance())
	}
	if has, _ := st.Accounts.Has(to); has {
		t.Fatal("recipient must not exist after revoke")
	}

	// Apply and commit — state persists.
	d.BuildSession()
	if _, err := Apply(st, transferTx(t, owner, to, 300), BlockContext{}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Commit(); err != nil {
		t.Fatal(err)
	}
	if a, _ := st.Accounts.Get(owner); a.GetBalance() != 700 {
		t.Fatalf("after commit owner balance = %d, want 700", a.GetBalance())
	}
	if a, _ := st.Accounts.Get(to); a.GetBalance() != 300 {
		t.Fatalf("after commit recipient balance = %d, want 300", a.GetBalance())
	}
}

func TestTransferInsufficientBalance(t *testing.T) {
	owner := transferTestAddress(1)
	st := state.New(db.NewDatabase(db.NewMemKV()))
	if err := st.Accounts.Put(&core.Account{Address: owner, Balance: 100}); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(st, transferTx(t, owner, transferTestAddress(5), 500), BlockContext{}); !errors.Is(err, ErrInsufficientBalance) {
		t.Fatalf("expected insufficient-balance error, got %v", err)
	}
}

func TestAccountCreateApplyAndValidation(t *testing.T) {
	owner := []byte{0x41, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20}
	account := []byte{0x41, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 40}
	st := state.New(db.NewDatabase(db.NewMemKV()))
	if err := st.Accounts.Put(&core.Account{Address: owner, Balance: 2_000_000}); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(st, accountCreateTx(t, owner, account), BlockContext{Timestamp: 1234}); err != nil {
		t.Fatal(err)
	}
	created, err := st.Accounts.Get(account)
	if err != nil {
		t.Fatal(err)
	}
	// This unseeded local store has the initial clock, not the incoming 1234.
	if created.GetCreateTime() != 0 || created.GetLatestOprationTime() != 0 {
		t.Fatalf("created account timestamps = %d/%d, want 0/0", created.GetCreateTime(), created.GetLatestOprationTime())
	}
	if _, err := Apply(st, accountCreateTx(t, owner, account), BlockContext{Timestamp: 1235}); err == nil {
		t.Fatal("duplicate account creation unexpectedly accepted")
	}
	if _, err := Apply(st, accountCreateTx(t, owner, []byte{0x42, 1}), BlockContext{}); err == nil {
		t.Fatal("non-TRON account address unexpectedly accepted")
	}
}

func TestAccountUpdateApplyAndValidation(t *testing.T) {
	owner := []byte{0x41, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20}
	st := state.New(db.NewDatabase(db.NewMemKV()))
	if err := st.Accounts.Put(&core.Account{Address: owner}); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(st, accountUpdateTx(t, owner, []byte("alice")), BlockContext{Timestamp: 1234}); err != nil {
		t.Fatal(err)
	}
	updated, err := st.Accounts.Get(owner)
	if err != nil || string(updated.GetAccountName()) != "alice" || updated.GetLatestOprationTime() != 1234 {
		t.Fatalf("updated account = name=%q time=%d err=%v", updated.GetAccountName(), updated.GetLatestOprationTime(), err)
	}
	if _, err := Apply(st, accountUpdateTx(t, owner, nil), BlockContext{}); err == nil {
		t.Fatal("empty account name unexpectedly accepted")
	}
	// Real Nile block #73933381 tx 0 used a 46-byte account name; java-tron permits up to 200 bytes.
	long46 := []byte("nile-active-TLvyPzzaFHmMomhwuTQDuqBcAEktE2esQ3")
	if _, err := Apply(st, accountUpdateTx(t, owner, long46), BlockContext{Timestamp: 1235}); err != nil {
		t.Fatalf("46-byte account name rejected: %v", err)
	}
	max200 := []byte(strings.Repeat("a", 200))
	if _, err := Apply(st, accountUpdateTx(t, owner, max200), BlockContext{Timestamp: 1236}); err != nil {
		t.Fatalf("200-byte account name rejected: %v", err)
	}
	over201 := []byte(strings.Repeat("a", 201))
	if _, err := Apply(st, accountUpdateTx(t, owner, over201), BlockContext{Timestamp: 1237}); err == nil {
		t.Fatal("201-byte account name unexpectedly accepted")
	}
}

func TestUnhandledContractIsNoOp(t *testing.T) {
	st := state.New(db.NewDatabase(db.NewMemKV()))
	// ShieldedTransferContract has no actuator yet -> counted as unhandled (no-op).
	param, _ := anypb.New(&core.ShieldedTransferContract{})
	tx := &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type:      core.Transaction_Contract_ShieldedTransferContract,
			Parameter: param,
		}},
	}}
	res, err := Apply(st, tx, BlockContext{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Unhandled != 1 {
		t.Fatalf("unhandled count = %d, want 1", res.Unhandled)
	}
}

func TestTransactionOwnerExchangeAndMarketContracts(t *testing.T) {
	owner := transferTestAddress(0x2a)
	cases := []struct {
		typ core.Transaction_Contract_ContractType
		msg interface{ GetOwnerAddress() []byte }
		any *anypb.Any
	}{}
	add := func(typ core.Transaction_Contract_ContractType, msg *anypb.Any) {
		cases = append(cases, struct {
			typ core.Transaction_Contract_ContractType
			msg interface{ GetOwnerAddress() []byte }
			any *anypb.Any
		}{typ: typ, any: msg})
	}
	mustAny := func(m *anypb.Any, err error) *anypb.Any {
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	add(core.Transaction_Contract_VoteAssetContract, mustAny(anypb.New(&core.VoteAssetContract{OwnerAddress: owner})))
	add(core.Transaction_Contract_ExchangeCreateContract, mustAny(anypb.New(&core.ExchangeCreateContract{OwnerAddress: owner})))
	add(core.Transaction_Contract_ExchangeInjectContract, mustAny(anypb.New(&core.ExchangeInjectContract{OwnerAddress: owner})))
	add(core.Transaction_Contract_ExchangeWithdrawContract, mustAny(anypb.New(&core.ExchangeWithdrawContract{OwnerAddress: owner})))
	add(core.Transaction_Contract_ExchangeTransactionContract, mustAny(anypb.New(&core.ExchangeTransactionContract{OwnerAddress: owner})))
	add(core.Transaction_Contract_MarketSellAssetContract, mustAny(anypb.New(&core.MarketSellAssetContract{OwnerAddress: owner})))
	add(core.Transaction_Contract_MarketCancelOrderContract, mustAny(anypb.New(&core.MarketCancelOrderContract{OwnerAddress: owner})))

	for _, tc := range cases {
		tx := &core.Transaction{RawData: &core.TransactionRaw{
			Contract: []*core.Transaction_Contract{{Type: tc.typ, Parameter: tc.any}},
		}}
		got, err := TransactionOwner(tx)
		if err != nil {
			t.Fatalf("%v TransactionOwner error: %v", tc.typ, err)
		}
		if string(got) != string(owner) {
			t.Fatalf("%v owner = %x, want %x", tc.typ, got, owner)
		}
	}
}
