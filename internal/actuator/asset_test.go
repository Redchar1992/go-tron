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

func TestTransferAssetRejectsShortFixture(t *testing.T) {
	st := state.New(db.NewDatabase(db.NewMemKV()))
	p, err := anypb.New(&core.TransferAssetContract{
		OwnerAddress: []byte{0x41, 1}, ToAddress: []byte{0x41, 2}, AssetName: []byte("1002000"), Amount: 40,
	})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_TransferAssetContract, Parameter: p,
	}}}}
	if _, err := Apply(st, tx, BlockContext{}); err == nil || !strings.Contains(err.Error(), "TransferAssetContract invalid owner address: want 21 bytes, got 2") {
		t.Fatalf("short fixture: %v", err)
	}
}

func TestTransferAssetV2CreatesReceiverAndMovesBalance(t *testing.T) {
	st := state.New(db.NewDatabase(db.NewMemKV()))
	owner, receiver := transferTestAddress(1), transferTestAddress(2)
	if err := st.Accounts.Put(&core.Account{Address: owner, AssetV2: map[string]int64{"1002000": 99}}); err != nil {
		t.Fatal(err)
	}
	p, err := anypb.New(&core.TransferAssetContract{
		AssetName:    []byte("1002000"),
		OwnerAddress: owner,
		ToAddress:    receiver,
		Amount:       40,
	})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_TransferAssetContract, Parameter: p,
	}}}}
	// The original bare V2 map proves neither the mode nor the issuance.
	if _, err := Apply(st, tx, BlockContext{}); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("incomplete parent: %v", err)
	}
	if a, err := st.Accounts.Get(owner); err != nil || a.AssetV2["1002000"] != 99 {
		t.Fatalf("debited incomplete parent: %v %v", a, err)
	}
	if _, err := st.Accounts.Get(receiver); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("unexpected receiver: %v", err)
	}
	if err := st.Properties.PutInt64([]byte("ALLOW_SAME_TOKEN_NAME"), 1); err != nil {
		t.Fatal(err)
	}
	if err := st.AssetIssues.Put(&core.AssetIssueContract{
		Id: "1002000", Name: []byte("X"), OwnerAddress: append([]byte{0x41}, make([]byte, 20)...),
	}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(st, tx, BlockContext{}); err != nil {
		t.Fatal(err)
	}
	a, err := st.Accounts.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	if a.GetAssetV2()["1002000"] != 59 {
		t.Fatalf("owner asset = %d, want 59", a.GetAssetV2()["1002000"])
	}
	b, err := st.Accounts.Get(receiver)
	if err != nil {
		t.Fatal(err)
	}
	if b.GetType() != core.AccountType_Normal || b.GetAssetV2()["1002000"] != 40 {
		t.Fatalf("receiver = %+v, want normal account with 40 units", b)
	}
}

func TestTransactionOwnerRecognizesHighFrequencyAssetTransfer(t *testing.T) {
	owner := []byte{0x41, 1}
	p, err := anypb.New(&core.TransferAssetContract{OwnerAddress: owner})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_TransferAssetContract, Parameter: p,
	}}}}
	got, err := TransactionOwner(tx)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(owner) {
		t.Fatalf("owner = %x, want %x", got, owner)
	}
}
