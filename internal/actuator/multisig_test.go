package actuator

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	gotroncrypto "github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func testSigner(t *testing.T, value string) *gotroncrypto.BlockSigner {
	t.Helper()
	signer, err := gotroncrypto.NewBlockSignerHex(value)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func signedTransfer(t *testing.T, owner, to []byte, signers ...*gotroncrypto.BlockSigner) *core.Transaction {
	t.Helper()
	param, err := anypb.New(&core.TransferContract{OwnerAddress: owner, ToAddress: to, Amount: 1})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_TransferContract, Parameter: param,
	}}}}
	id := TxID(tx)
	for _, signer := range signers {
		signature, err := signer.Sign(id)
		if err != nil {
			t.Fatal(err)
		}
		tx.Signature = append(tx.Signature, signature)
	}
	return tx
}

func ownerPermission(keys ...*core.Key) *core.Permission {
	return &core.Permission{Type: core.Permission_Owner, Threshold: int64(len(keys)), Keys: keys}
}

func TestValidateTransactionSignaturesWeightsAndDuplicates(t *testing.T) {
	first := testSigner(t, "0000000000000000000000000000000000000000000000000000000000000001")
	second := testSigner(t, "0000000000000000000000000000000000000000000000000000000000000002")
	owner := first.Address()
	to := append([]byte{0x41}, make([]byte, 20)...)
	st := state.New(db.NewDatabase(db.NewMemKV()))
	if err := st.Accounts.Put(&core.Account{
		Address: owner,
		Balance: 10,
		OwnerPermission: ownerPermission(
			&core.Key{Address: first.Address(), Weight: 1},
			&core.Key{Address: second.Address(), Weight: 1},
		),
	}); err != nil {
		t.Fatal(err)
	}

	tx := signedTransfer(t, owner, to, first, second)
	if err := ValidateTransactionSignatures(st, tx); err != nil {
		t.Fatalf("two valid signatures rejected: %v", err)
	}
	duplicate := signedTransfer(t, owner, to, first, first)
	if err := ValidateTransactionSignatures(st, duplicate); err == nil || !strings.Contains(err.Error(), "more than once") {
		t.Fatalf("duplicate signature error = %v", err)
	}
	underweight := signedTransfer(t, owner, to, first)
	if err := ValidateTransactionSignatures(st, underweight); err == nil || !strings.Contains(err.Error(), "below threshold") {
		t.Fatalf("underweight signature error = %v", err)
	}
}

func TestValidateTransactionSignaturesActiveOperations(t *testing.T) {
	ownerSigner := testSigner(t, "0000000000000000000000000000000000000000000000000000000000000003")
	activeSigner := testSigner(t, "0000000000000000000000000000000000000000000000000000000000000004")
	owner := ownerSigner.Address()
	to := append([]byte{0x41, 0x22}, make([]byte, 19)...)
	operations := make([]byte, 32)
	operations[core.Transaction_Contract_TransferContract/8] |= 1 << uint(core.Transaction_Contract_TransferContract%8)
	st := state.New(db.NewDatabase(db.NewMemKV()))
	if err := st.Accounts.Put(&core.Account{
		Address: owner,
		Balance: 10,
		ActivePermission: []*core.Permission{{
			Id: 2, Type: core.Permission_Active, Threshold: 1, Operations: operations,
			Keys: []*core.Key{{Address: activeSigner.Address(), Weight: 1}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	param, err := anypb.New(&core.TransferContract{OwnerAddress: owner, ToAddress: to, Amount: 1})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_TransferContract, PermissionId: 2, Parameter: param,
	}}}}
	signature, err := activeSigner.Sign(TxID(tx))
	if err != nil {
		t.Fatal(err)
	}
	tx.Signature = [][]byte{signature}
	if err := ValidateTransactionSignatures(st, tx); err != nil {
		t.Fatalf("active permission signature rejected: %v", err)
	}
	// A permission that does not include this contract must fail before signature weight
	// is considered, matching TransactionCapsule.checkPermission.
	tx.RawData.Contract[0].PermissionId = 2
	stAccount, err := st.Accounts.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	stAccount.ActivePermission[0].Operations = make([]byte, 32)
	if err := st.Accounts.Put(stAccount); err != nil {
		t.Fatal(err)
	}
	if err := ValidateTransactionSignatures(st, tx); err == nil || !strings.Contains(err.Error(), "does not allow") {
		t.Fatalf("missing active operation error = %v", err)
	}
}

func TestAccountPermissionUpdateAppliesIDsAndFeeGate(t *testing.T) {
	owner := append([]byte{0x41, 0x33}, make([]byte, 19)...)
	key := append([]byte{0x41, 0x44}, make([]byte, 19)...)
	st := state.New(db.NewDatabase(db.NewMemKV()))
	if err := st.Accounts.Put(&core.Account{Address: owner, Balance: 200_000_000}); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.PutInt64([]byte("ALLOW_MULTI_SIGN"), 1); err != nil {
		t.Fatal(err)
	}
	operations := make([]byte, 32)
	operations[core.Transaction_Contract_TransferContract/8] |= 1 << uint(core.Transaction_Contract_TransferContract%8)
	contract, err := anypb.New(&core.AccountPermissionUpdateContract{
		OwnerAddress: owner,
		Owner: &core.Permission{Type: core.Permission_Owner, Threshold: 1,
			Keys: []*core.Key{{Address: owner, Weight: 1}}},
		Actives: []*core.Permission{{Type: core.Permission_Active, Threshold: 1,
			Operations: operations, Keys: []*core.Key{{Address: key, Weight: 1}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_AccountPermissionUpdateContract, Parameter: contract,
	}}}}
	if _, err := Apply(st, tx, BlockContext{Timestamp: 99}); err != nil {
		t.Fatalf("permission update: %v", err)
	}
	account, err := st.Accounts.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	if account.GetOwnerPermission().GetId() != 0 || len(account.GetActivePermission()) != 1 || account.GetActivePermission()[0].GetId() != 2 {
		t.Fatalf("permission IDs = owner %d active %+v", account.GetOwnerPermission().GetId(), account.GetActivePermission())
	}
}
