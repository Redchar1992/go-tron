package actuator

import (
	"errors"
	"math"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// Use the real validator and executor, then simulate a successful but
// incorrect write before Apply returns. The input transaction stays intact.
type faultyTransfer struct {
	Actuator
	after func(*Context) error
}

func (f faultyTransfer) Execute(ctx *Context) error {
	if err := f.Actuator.Execute(ctx); err != nil {
		return err
	}
	return f.after(ctx)
}

func injectTransferFault(t *testing.T, tx *core.Transaction, after func(*Context) error) {
	t.Helper()
	kind := tx.RawData.Contract[0].Type
	original := registry[kind]
	registry[kind] = faultyTransfer{original, after}
	t.Cleanup(func() { registry[kind] = original })
}

func TestTransferStoredBalances(t *testing.T) {
	const sun = 1_000_000
	sender, recipient := transferTestAddress(1), transferTestAddress(2)
	tx := transferTx(t, sender, recipient, 100*sun)
	tx.Ret = []*core.Transaction_Result{{ContractRet: core.Transaction_Result_SUCCESS}}
	for _, tc := range []struct {
		name   string
		target []byte
		want   string
	}{
		{"normal", nil, ""},
		{"undercredit", recipient, "599000000 SUN, want 600000000"},
		{"extra debit", sender, "899000000 SUN, want 900000000"},
		{"lost account", recipient, "recipient: read account"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := state.New(db.NewDatabase(db.NewMemKV()))
			for _, a := range []*core.Account{{Address: sender, Balance: 1000 * sun}, {Address: recipient, Balance: 500 * sun}} {
				if err := st.Accounts.Put(a); err != nil {
					t.Fatal(err)
				}
			}
			if tc.target != nil {
				injectTransferFault(t, tx, func(ctx *Context) error {
					if tc.name == "lost account" {
						return ctx.State.Accounts.Delete(tc.target)
					}
					a, err := ctx.State.Accounts.Get(tc.target)
					if err != nil {
						return err
					}
					a.Balance -= sun
					return ctx.State.Accounts.Put(a)
				})
			}
			st.DB.BuildSession()
			_, err := Apply(st, tx, BlockContext{})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrTransferPostState) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected post-state failure %q, got %v", tc.want, err)
			}
			if !st.DB.Revoke() {
				t.Fatal("lost revocable block")
			}
			if a, err := st.Accounts.Get(recipient); err != nil || a.GetBalance() != 500*sun {
				t.Fatalf("receiver after rollback: %v, %v", a, err)
			}
		})
	}
}

func TestTransferStoredBalanceSignedRecipient(t *testing.T) {
	// The mainnet blackhole starts negative. Check the exact credit without
	// treating every negative recipient as an invalid account.
	st := state.New(db.NewDatabase(db.NewMemKV()))
	sender, receiver := transferTestAddress(1), transferTestAddress(0)
	for _, a := range []*core.Account{{Address: sender, Balance: 1}, {Address: receiver, Balance: math.MinInt64}} {
		if err := st.Accounts.Put(a); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Apply(st, transferTx(t, sender, receiver, 1), BlockContext{}); err != nil {
		t.Fatal(err)
	}
}

func TestTransferStoredTRC10Balances(t *testing.T) {
	const id, name = "1002000", "X"
	owner, receiver := transferTestAddress(1), transferTestAddress(2)
	for _, tc := range []struct {
		key, fault string
	}{
		{id, "id"}, {name, "name"}, {name, "id"}, {name, ""},
	} {
		t.Run(tc.key+"/"+tc.fault, func(t *testing.T) {
			st := state.New(db.NewDatabase(db.NewMemKV()))
			byID := tc.key == id
			mode := int64(0)
			if byID {
				mode = 1
			}
			if err := st.Properties.PutInt64([]byte("ALLOW_SAME_TOKEN_NAME"), mode); err != nil {
				t.Fatal(err)
			}
			if err := st.AssetIssues.Put(&core.AssetIssueContract{Id: id, Name: []byte(name), OwnerAddress: owner}, byID); err != nil {
				t.Fatal(err)
			}
			if err := st.Accounts.Put(&core.Account{Address: owner, Asset: map[string]int64{name: 70}, AssetV2: map[string]int64{id: 80}}); err != nil {
				t.Fatal(err)
			}
			p, err := anypb.New(&core.TransferAssetContract{AssetName: []byte(tc.key), OwnerAddress: owner, ToAddress: receiver, Amount: 40})
			if err != nil {
				t.Fatal(err)
			}
			tx := &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
				Type: core.Transaction_Contract_TransferAssetContract, Parameter: p,
			}}}}
			if tc.fault != "" {
				injectTransferFault(t, tx, func(ctx *Context) error {
					a, err := ctx.State.Accounts.Get(receiver)
					if err != nil {
						return err
					}
					if tc.fault == "id" {
						a.AssetV2[id]--
					} else {
						a.Asset[name]--
					}
					return ctx.State.Accounts.Put(a)
				})
			}
			_, err = Apply(st, tx, BlockContext{})
			if tc.fault == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrTransferPostState) || !strings.Contains(err.Error(), "post-state: recipient:") {
				t.Fatalf("undetected %s corruption: %v", tc.fault, err)
			}
		})
	}
}
