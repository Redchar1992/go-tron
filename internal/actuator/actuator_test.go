package actuator

import (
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

func TestTransferApplyAndRollback(t *testing.T) {
	owner := []byte{0x41, 1, 2, 3}
	to := []byte{0x41, 9, 9, 9}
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
	owner := []byte{0x41, 1, 2, 3}
	st := state.New(db.NewDatabase(db.NewMemKV()))
	st.Accounts.Put(&core.Account{Address: owner, Balance: 100})
	if _, err := Apply(st, transferTx(t, owner, []byte{0x41, 5}, 500), BlockContext{}); err == nil {
		t.Fatal("expected insufficient-balance error")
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
	if created.GetCreateTime() != 1234 || created.GetLatestOprationTime() != 1234 {
		t.Fatalf("created account timestamps = %d/%d, want 1234", created.GetCreateTime(), created.GetLatestOprationTime())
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
}

func TestUnhandledContractIsNoOp(t *testing.T) {
	st := state.New(db.NewDatabase(db.NewMemKV()))
	// ProposalCreateContract has no actuator yet -> counted as unhandled (no-op).
	param, _ := anypb.New(&core.ProposalCreateContract{OwnerAddress: []byte{0x41, 1}})
	tx := &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type:      core.Transaction_Contract_ProposalCreateContract,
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
