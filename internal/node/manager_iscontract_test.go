package node

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
)

const solidity059Proposal = "ALLOW_TVM_SOLIDITY_059"

func isContractCode(word []byte) []byte {
	code := append([]byte{0x5f + byte(len(word))}, word...)
	return append(code, 0xd4, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3)
}

func isContractManager(t *testing.T, kv db.KV, code []byte) *Manager {
	t.Helper()
	m := priceManager(t, "nile", kv, code)
	putMemoTestProperty(t, m.state.Properties, "ENERGY_FEE", 100)
	putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
	return m
}

func isContractMeta(addr []byte) *core.SmartContract {
	return &core.SmartContract{ContractAddress: addr, OriginAddress: addrA, ConsumeUserResourcePercent: 100}
}

func putISContractMeta(t *testing.T, m *Manager, addr []byte) {
	t.Helper()
	if err := m.state.Contracts.PutMetadata(isContractMeta(addr)); err != nil {
		t.Fatal(err)
	}
}

func isContractRows(t *testing.T, m *Manager) []db.KVPair {
	t.Helper()
	var rows []db.KVPair
	for _, prefix := range []string{"c/", "m/", "s/"} {
		pairs, err := m.db.Scan([]byte(prefix))
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, pairs...)
	}
	return rows
}

// An observing instruction must not manufacture or change a code, metadata
// or storage row. The receipt helper also checks full pre-execution state,
// net fee debit, empty storage changes and the exact committed head.
func unchangedISContractRows(t *testing.T, m *Manager) func() {
	t.Helper()
	before := isContractRows(t, m)
	return func() {
		t.Helper()
		if !reflect.DeepEqual(before, isContractRows(t, m)) {
			t.Fatal("unexpected contract write set")
		}
	}
}

func TestManagerIsContractMatrix(t *testing.T) {
	for _, on := range []int64{0, 1} {
		for _, kind := range []string{"account", "meta_only", "both"} {
			t.Run(fmt.Sprintf("solidity%d-%s", on, kind), func(t *testing.T) {
				m := isContractManager(t, db.NewMemKV(), isContractCode(addrB[1:]))
				acct := &core.Account{Address: addrB, Balance: 1}
				want := int64(0)
				if kind != "account" {
					acct.Type, want = core.AccountType_Contract, 1
					putISContractMeta(t, m, addrB)
				}
				if err := m.state.Accounts.Put(acct); err != nil {
					t.Fatal(err)
				}
				if kind == "both" {
					if err := m.state.Contracts.PutCode(addrB, []byte{0}); err != nil {
						t.Fatal(err)
					}
				}
				putMemoTestProperty(t, m.state.Properties, solidity059Proposal, on)
				b := chainIDTrigger(t, m, 37)
				defer unchangedISContractRows(t, m)()
				if on == 0 {
					blobRun(t, m, b, "ILLEGAL_OPERATION", 21, 0xd4, nil, 100_000)
				} else {
					// Four pushes, Balance tier, one memory word and the adjusted tier.
					blobRun(t, m, b, "SUCCESS", -1, 0, priceWord(want), 4*3+20+3+1)
				}
			})
		}
	}
}

func TestManagerIsContractRecords(t *testing.T) {
	for _, tc := range []struct {
		name         string
		record       bool
		contractType bool
		code         []byte // a non-nil zero-length slice is a stored empty code row
		wide         bool
		want         int64
	}{
		{"neither", false, false, nil, false, 0},
		{"record-no-account", true, false, nil, false, 1},
		{"type-only", false, true, nil, false, 0},
		{"code-only", false, false, []byte{0}, false, 0},
		{"type-and-code", false, true, []byte{0}, false, 0},
		{"record-empty-code", true, false, []byte{}, false, 1},
		{"high-bits-ignored", true, false, nil, true, 1},
		{"high-bits-no-record", false, true, []byte{0}, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			operand := addrB[1:]
			if tc.wide {
				operand = append(bytes.Repeat([]byte{0xa5}, 12), operand...)
			}
			m := isContractManager(t, db.NewMemKV(), isContractCode(operand))
			if tc.contractType {
				if err := m.state.Accounts.Put(&core.Account{Address: addrB, Type: core.AccountType_Contract}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.code != nil {
				if err := m.state.Contracts.PutCode(addrB, tc.code); err != nil {
					t.Fatal(err)
				}
			}
			if tc.record {
				putISContractMeta(t, m, addrB)
			}
			t.Logf("operand=%x normalized=%x metadata=%t code=%d typed=%t", operand, addrB, tc.record, len(tc.code), tc.contractType)
			putMemoTestProperty(t, m.state.Properties, solidity059Proposal, 1)
			defer unchangedISContractRows(t, m)()
			blobRun(t, m, chainIDTrigger(t, m, 37), "SUCCESS", -1, 0, priceWord(tc.want), 36)
		})
	}
}

func TestManagerIsContractSwitches(t *testing.T) {
	m := isContractManager(t, db.NewMemKV(), isContractCode(addrB[1:]))
	putISContractMeta(t, m, addrB)
	defer unchangedISContractRows(t, m)()
	for _, tc := range []struct {
		name    string
		version int32
		on      int64 // -1 is the ordinary local default with no key
	}{
		{"local-default-v37", 37, -1},
		{"on-v8", 8, 1},
		{"off-v37", 37, 0},
		{"on-v37", 37, 1},
		{"off-v8", 8, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.on >= 0 {
				putMemoTestProperty(t, m.state.Properties, solidity059Proposal, tc.on)
			}
			b := chainIDTrigger(t, m, tc.version)
			if tc.on == 1 {
				blobRun(t, m, b, "SUCCESS", -1, 0, priceWord(1), 36)
			} else {
				blobRun(t, m, b, "ILLEGAL_OPERATION", 21, 0xd4, nil, 100_000)
			}
		})
	}
}

func TestManagerIsContractBudget(t *testing.T) {
	for _, cap := range []int64{2299, 2300, 2301} {
		t.Run(fmt.Sprint(cap), func(t *testing.T) {
			addr := isContractTarget()
			p := newISContractPoints(addr)
			code := append([]byte{0x73}, addr[1:]...)
			m := isContractManager(t, p, append(code, 0xd4))
			p.switchValue(t, 1)
			if cap >= 2300 {
				p.record(t, isContractMeta(addr))
			}
			defer unchangedISContractRows(t, m)()
			if cap < 2300 {
				// If the metadata is read before the budget check, the
				// transaction would be rejected instead of billable OOE.
				memoryBill(t, m, cap, 22, 0, nil, 21, 0xd4)
				checkISContractReads(t, p, 2, 0)
			} else {
				memoryBill(t, m, cap, 23, 0, nil, -1, 0)
				checkISContractReads(t, p, 2, 2)
			}
		})
	}
}

func TestManagerIsContractDynamic(t *testing.T) {
	for _, tier := range []int64{0, 1} {
		t.Run(fmt.Sprint(tier), func(t *testing.T) {
			m := isContractManager(t, db.NewMemKV(), isContractCode(addrB[1:]))
			putISContractMeta(t, m, addrB)
			putMemoTestProperty(t, m.state.Properties, solidity059Proposal, 1)
			putMemoTestProperty(t, m.state.Properties, memoryProposal, tier)
			params := resource.DynamicEnergyParams{CurrentCycle: 7, Threshold: 100, IncreaseFactor: 2000, MaxFactor: 34000}
			if err := m.state.Properties.SaveDynamicEnergy(params); err != nil {
				t.Fatal(err)
			}
			initial := resource.ContractEnergyState{EnergyUsage: 10, EnergyFactor: 5000, UpdateCycle: 7}
			if err := m.state.Contracts.PutEnergyState(addrC, initial); err != nil {
				t.Fatal(err)
			}
			defer unchangedISContractRows(t, m)()
			base, penalty := 4*3+20+3+tier, 4+10+(3+tier)/2
			memoryBill(t, m, (base+penalty)*100, base, penalty, priceWord(1), -1, 0)
			got, err := m.state.Contracts.GetEnergyState(addrC)
			initial.EnergyUsage += base
			t.Logf("usage=%d factor=%d", got.EnergyUsage, got.EnergyFactor)
			if err != nil || got != initial {
				t.Fatalf("context energy %v want %v: %v", got, initial, err)
			}
		})
	}
}
