package node

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const driftOwnerKey = 11

func driftBlock(t *testing.T, m *Manager, kind core.Transaction_Contract_ContractType, body proto.Message, result core.Transaction_ResultContractResult) *core.Block {
	t.Helper()
	parent := m.HeadBlock()
	id := localBlockID(t, parent)
	p, err := anypb.New(body)
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{
		RefBlockBytes: id[6:8], RefBlockHash: id[8:16],
		Expiration: parent.BlockHeader.RawData.Timestamp + 60_000,
		Contract:   []*core.Transaction_Contract{{Type: kind, Parameter: p}},
	}}
	if result != core.Transaction_Result_DEFAULT {
		tx.Ret = []*core.Transaction_Result{{ContractRet: result}}
	}
	signCheckpointTx(t, tx, driftOwnerKey)
	if m.nileLedger {
		return nileChild(t, m, parent, 1, tx)
	}
	return mkBlock(t, block.Number(parent)+1, id, parent.BlockHeader.RawData.Timestamp+3000, tx)
}

// The drift helpers classify actuator errors. Their opt-in and network
// guards live at the call site, so exercise them through signed blocks.
func TestNileRewardDriftRequiresOptIn(t *testing.T) {
	const amount = 2_000_000
	owner := checkpointTestKey(t, driftOwnerKey).Address()
	modes := []struct {
		name   string
		open   func(*testing.T) *Manager
		warn   bool
		result core.Transaction_ResultContractResult
		accept bool
	}{
		{"default strict", nileChildManager, false, core.Transaction_Result_SUCCESS, false},
		{"warn", nileChildManager, true, core.Transaction_Result_SUCCESS, true},
		{"missing receipt", nileChildManager, true, core.Transaction_Result_DEFAULT, false},
		{"failed receipt", nileChildManager, true, core.Transaction_Result_REVERT, false},
		{"outside Nile", newSeededManager, true, core.Transaction_Result_SUCCESS, false},
	}
	for _, tc := range []struct {
		kind   core.Transaction_Contract_ContractType
		body   proto.Message
		reason string
	}{
		{core.Transaction_Contract_WithdrawBalanceContract,
			&core.WithdrawBalanceContract{OwnerAddress: owner},
			"witnessAccount does not have any reward"},
		{core.Transaction_Contract_TransferContract,
			&core.TransferContract{OwnerAddress: owner, ToAddress: addrB, Amount: amount},
			actuator.ErrInsufficientBalance.Error()},
		{core.Transaction_Contract_FreezeBalanceV2Contract,
			&core.FreezeBalanceV2Contract{OwnerAddress: owner, FrozenBalance: amount, Resource: core.ResourceCode_ENERGY},
			"frozenBalance must be less than or equal to accountBalance"},
	} {
		for _, mode := range modes {
			t.Run(tc.kind.String()+"/"+mode.name, func(t *testing.T) {
				m := mode.open(t)
				if mode.warn {
					m.SetNileWarnVMMismatch(true)
				}
				putMemoTestProperty(t, m.state.Properties, "TOTAL_SIGN_NUM", 5)
				putMemoTestProperty(t, m.state.Properties, "MAINTENANCE_TIME_INTERVAL", 21_600_000)
				putMemoTestProperty(t, m.state.Properties, "UNFREEZE_DELAY_DAYS", 14)
				initial := &core.Account{Address: owner, Balance: amount - 7}
				if err := m.state.Accounts.Put(initial); err != nil {
					t.Fatal(err)
				}
				if err := m.state.Accounts.Put(&core.Account{Address: addrB, Balance: 13}); err != nil {
					t.Fatal(err)
				}

				b := driftBlock(t, m, tc.kind, tc.body, mode.result)
				id := m.Head().ID
				before := trcState(t, m)
				err := m.PushBlock(b)
				if !mode.accept {
					if err == nil || !strings.Contains(err.Error(), tc.reason) {
						t.Fatalf("expected rejection for %q, got %v", tc.reason, err)
					}
					if !bytes.Equal(m.Head().ID, id) || !reflect.DeepEqual(before, trcState(t, m)) {
						t.Fatal("rejection changed head or ledger")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(m.Head().ID, localBlockID(t, b)) || indexRaw(t, m, b.Transactions[0]) != fmt.Sprintf("%016x", block.Number(b)) {
					t.Fatal("accepted transaction missing from canonical head or index")
				}
				got, err := m.state.Accounts.Get(owner)
				if err != nil {
					t.Fatal(err)
				}
				switch tc.kind {
				case core.Transaction_Contract_WithdrawBalanceContract:
					// Admission consumes bandwidth even for a no-op withdrawal.
					if got.Balance != initial.Balance || got.Allowance != 0 || got.LatestWithdrawTime != 0 {
						t.Fatal("zero-reward withdrawal changed funds or withdrawal time")
					}
				case core.Transaction_Contract_TransferContract:
					if got.Balance != 0 || bal(t, m, addrB) != 13+amount {
						t.Fatal("transfer was not applied exactly once")
					}
				case core.Transaction_Contract_FreezeBalanceV2Contract:
					if got.Balance != 0 || len(got.FrozenV2) != 1 || got.FrozenV2[0].Type != core.ResourceCode_ENERGY || got.FrozenV2[0].Amount != amount {
						t.Fatal("wrong post-reconciliation stake")
					}
					if w, err := m.state.Properties.TotalEnergyWeight(); err != nil || w != 2 {
						t.Fatalf("energy weight = %d, %v", w, err)
					}
				}
			})
		}
	}
}

func TestNileRewardDriftRejectsOtherErrors(t *testing.T) {
	m := nileChildManager(t)
	m.SetNileWarnVMMismatch(true)
	putMemoTestProperty(t, m.state.Properties, "TOTAL_SIGN_NUM", 5)
	putMemoTestProperty(t, m.state.Properties, "MAINTENANCE_TIME_INTERVAL", 21_600_000)
	putMemoTestProperty(t, m.state.Properties, "UNFREEZE_DELAY_DAYS", 14)
	owner := checkpointTestKey(t, driftOwnerKey).Address()
	if err := m.state.Accounts.Put(&core.Account{
		Address: owner, Balance: 1_999_993,
		LatestWithdrawTime: m.HeadBlock().BlockHeader.RawData.Timestamp,
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind   core.Transaction_Contract_ContractType
		body   proto.Message
		reason string
	}{
		{core.Transaction_Contract_WithdrawBalanceContract,
			&core.WithdrawBalanceContract{OwnerAddress: owner}, "less than 24 hours"},
		{core.Transaction_Contract_TransferContract,
			&core.TransferContract{OwnerAddress: owner, ToAddress: owner, Amount: 2_000_000}, "cannot transfer to self"},
		// The initial shortfall is eligible, but the retry fails resource
		// validation. Neither the top-up nor the bandwidth charge may stick.
		{core.Transaction_Contract_FreezeBalanceV2Contract,
			&core.FreezeBalanceV2Contract{OwnerAddress: owner, FrozenBalance: 2_000_000, Resource: core.ResourceCode_TRON_POWER}, "ResourceCode error"},
	} {
		b := driftBlock(t, m, tc.kind, tc.body, core.Transaction_Result_SUCCESS)
		before := trcState(t, m)
		if err := m.PushBlock(b); err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("%v: want %q, got %v", tc.kind, tc.reason, err)
		}
		if !reflect.DeepEqual(before, trcState(t, m)) {
			t.Fatalf("%v: failed transaction changed ledger", tc.kind)
		}
	}
}
