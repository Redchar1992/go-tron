package actuator

import (
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func TestTransferAssetV2CreatesReceiverAndMovesBalance(t *testing.T) {
	st := state.New(db.NewDatabase(db.NewMemKV()))
	owner := []byte{0x41, 1}
	receiver := []byte{0x41, 2}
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
