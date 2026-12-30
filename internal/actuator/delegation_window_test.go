package actuator

import (
	"encoding/hex"
	"strings"
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
	"github.com/Redchar1992/go-tron/internal/state"
	"google.golang.org/protobuf/proto"
)

func setWindowProperties(t *testing.T, st *state.State, values map[string]int64) {
	t.Helper()
	for k, v := range values {
		if err := st.Properties.PutInt64([]byte(k), v); err != nil {
			t.Fatal(err)
		}
	}
}

// Reconstruct a parent that yields the reported #89,308,507 post-recall
// energy snapshot. The two starting windows and the network rate are
// synthetic. A 19,249,251 window would still have 8,031,063 units of debt
// 1,000 slots later, enough to reject the following valid delegation.
func TestRecallThenRedelegateOptimizedWindow(t *testing.T) {
	owner, err := hex.DecodeString("41ab827b005a9cf03836400cc29272ebae40c80002")
	if err != nil {
		t.Fatal(err)
	}
	receiver := addr21(0x72)
	const slot = int64(596_719_316)
	const recall = int64(250_000_000_000)
	for _, kind := range []core.ResourceCode{core.ResourceCode_ENERGY, core.ResourceCode_BANDWIDTH} {
		t.Run(kind.String(), func(t *testing.T) {
			st, _ := newChainState(t, owner, 900_000_000_000, slot*3000)
			setWindowProperties(t, st, map[string]int64{
				"ALLOW_DELEGATE_RESOURCE": 1, "UNFREEZE_DELAY_DAYS": 14,
				"ALLOW_DELEGATE_OPTIMIZATION": 1, "ALLOW_CANCEL_ALL_UNFREEZE_V2": 1,
			})
			if err := st.Accounts.Put(&core.Account{Address: receiver}); err != nil {
				t.Fatal(err)
			}
			mustApply(t, st, freezeV2Tx(t, owner, 889_500_000_000, kind))
			mustApply(t, st, delegateTx(t, owner, receiver, recall, kind, false))
			setWindowProperties(t, st, map[string]int64{
				"TOTAL_ENERGY_CURRENT_LIMIT": 180_000_000_000, "TOTAL_ENERGY_WEIGHT": 15_000_000_000,
				"TOTAL_NET_LIMIT": 43_200_000_000, "TOTAL_NET_WEIGHT": 3_600_000_000,
			})
			seed := func(addr []byte, usage, age, window int64) {
				t.Helper()
				a, err := st.Accounts.Get(addr)
				if err != nil {
					t.Fatal(err)
				}
				saveDelegationWindow(a, kind, resource.UsageWindow{Usage: usage, LastSlot: slot - age, RawSize: window, Optimized: true})
				if err := st.Accounts.Put(a); err != nil {
					t.Fatal(err)
				}
			}
			seed(owner, 7_200_000, 1000, 6_000_111)
			seed(receiver, 2_633_688, 200, 11_281_527)
			mustApply(t, st, unDelegateTx(t, owner, receiver, recall, kind))
			o, err := st.Accounts.Get(owner)
			if err != nil {
				t.Fatal(err)
			}
			r, err := st.Accounts.Get(receiver)
			if err != nil {
				t.Fatal(err)
			}
			if got := delegationWindow(r, kind); got != (resource.UsageWindow{LastSlot: slot, RawSize: 11_081_527, Optimized: true}) || acquiredDelegatedV2(r, kind) != 0 {
				t.Fatalf("receiver after recall: %+v", r)
			}
			want := resource.UsageWindow{Usage: 8_586_995, LastSlot: slot, RawSize: 6_832_253, Optimized: true}
			if delegationWindow(o, kind) != want || frozenV2Amount(o, kind) != 889_500_000_000 || delegatedOutV2(o, kind) != 0 {
				t.Fatalf("owner after recall: %+v", o)
			}
			if err := st.Properties.SaveLatestBlockHeaderTimestamp((slot + 1000) * 3000); err != nil {
				t.Fatal(err)
			}
			// 7,330,116 units at 12 per TRX leave exactly this principal.
			const available = int64(278_657_000_000)
			tx := delegateTx(t, owner, receiver, available+1, kind, false)
			if _, err := Apply(st, tx, BlockContext{Number: 89_308_507}); err == nil || !strings.Contains(err.Error(), "available for delegate") {
				t.Fatalf("one SUN over the limit: %v", err)
			}
			if after, err := st.Accounts.Get(owner); err != nil || !proto.Equal(o, after) {
				t.Fatalf("rejected probe persisted: %v, %v", after, err)
			}
			mustApply(t, st, delegateTx(t, owner, receiver, available, kind, false))
			after, err := st.Accounts.Get(owner)
			if err != nil || delegationWindow(after, kind) != want || delegatedOutV2(after, kind) != available {
				t.Fatalf("delegate persisted its admission decay: %v, %v", after, err)
			}
		})
	}
}

func TestUnDelegateResourceCapEvaluationOrder(t *testing.T) {
	// The native cap truncates 7 * (61 / 7) to 60. The TVM processor
	// evaluates (7 * 61) / 7 and transfers all 61 units, even after TIP-833.
	const amount = 7_000_000
	const kind = core.ResourceCode_ENERGY
	owner, receiver := addr21(0x61), addr21(0x62)
	for _, tc := range []struct {
		name string
		want int64
	}{{"native", 60}, {"TVM", 61}} {
		t.Run(tc.name, func(t *testing.T) {
			st, _ := newChainState(t, owner, amount, 3000)
			setWindowProperties(t, st, map[string]int64{
				"ALLOW_DELEGATE_RESOURCE": 1, "UNFREEZE_DELAY_DAYS": 14,
				"ALLOW_HARDEN_RESOURCE_CALCULATION": 1, "TOTAL_ENERGY_CURRENT_LIMIT": 61,
			})
			if err := st.Accounts.Put(&core.Account{Address: receiver}); err != nil {
				t.Fatal(err)
			}
			mustApply(t, st, freezeV2Tx(t, owner, amount, kind))
			mustApply(t, st, delegateTx(t, owner, receiver, amount, kind, false))
			a, err := st.Accounts.Get(receiver)
			if err != nil {
				t.Fatal(err)
			}
			saveDelegationWindow(a, kind, resource.UsageWindow{Usage: 61, LastSlot: 1, RawSize: 700})
			if err := st.Accounts.Put(a); err != nil {
				t.Fatal(err)
			}
			if tc.name == "TVM" {
				vm := &vmExecutionState{chainIDState: &chainIDState{vmStateDB: newVMStateDB(st, nil)}}
				if ok, err := vm.TVMUnDelegateResource(owner, receiver, amount, byte(kind)); err != nil || !ok {
					t.Fatalf("TVM recall: ok=%t, %v", ok, err)
				}
				if err := vm.Flush(); err != nil {
					t.Fatal(err)
				}
			} else {
				mustApply(t, st, unDelegateTx(t, owner, receiver, amount, kind))
			}
			for _, side := range []struct {
				addr []byte
				used int64
			}{{owner, tc.want}, {receiver, 61 - tc.want}} {
				a, err := st.Accounts.Get(side.addr)
				if err != nil {
					t.Fatal(err)
				}
				if w := delegationWindow(a, kind); w.Usage != side.used || w.RawSize != 700 || w.LastSlot != 1 {
					t.Fatalf("after recall %x: %+v, want %d units over 700 slots", side.addr, w, side.used)
				}
			}
		})
	}
}

func TestVMReclaimSeesProvisionalEnergy(t *testing.T) {
	const slot int64 = 600_000_000
	for _, revert := range []bool{false, true} {
		contract, caller := addr21(0x70), addr21(0x71)
		st, d := newChainState(t, caller, 1_000_000_000, slot*3000)
		setWindowProperties(t, st, map[string]int64{
			"UNFREEZE_DELAY_DAYS": 14, "ALLOW_CANCEL_ALL_UNFREEZE_V2": 1, "ALLOW_DELEGATE_RESOURCE": 1,
			"TOTAL_ENERGY_CURRENT_LIMIT": 200_000, "TOTAL_ENERGY_WEIGHT": 2,
		})
		o := &core.Account{Address: contract, Type: core.AccountType_Contract,
			FrozenV2: []*core.Account_FreezeV2{{Type: core.ResourceCode_ENERGY, Amount: 2_000_000}}}
		saveDelegationWindow(o, core.ResourceCode_ENERGY, resource.UsageWindow{Usage: 8000, LastSlot: slot, RawSize: 10_000_333, Optimized: true})
		if err := st.Accounts.Put(o); err != nil {
			t.Fatal(err)
		}
		mustApply(t, st, delegateTx(t, contract, caller, 1_000_000, core.ResourceCode_ENERGY, false))
		a, err := st.Accounts.Get(caller)
		if err != nil {
			t.Fatal(err)
		}
		saveDelegationWindow(a, core.ResourceCode_ENERGY, resource.UsageWindow{Usage: 10_000, LastSlot: slot, RawSize: 28_800_000, Optimized: true})
		if err := st.Accounts.Put(a); err != nil {
			t.Fatal(err)
		}
		// CALLER, PUSH3 1 TRX, PUSH1 ENERGY, UNDELEGATERESOURCE.
		code := []byte{0x33, 0x62, 0x0f, 0x42, 0x40, 0x60, 1, 0xdf}
		if revert {
			code = append(code, 0x60, 0, 0x60, 0, 0xfd)
		} else {
			code = append(code, 0)
		}
		if err := st.Contracts.PutCode(contract, code); err != nil {
			t.Fatal(err)
		}
		tx := triggerTx(t, caller, contract, nil)
		tx.RawData.FeeLimit = 2_000_000 // temporarily reserve 20,000 energy
		result := applyInSession(t, st, d, tx, 89_308_507)
		bill := result.Receipts[0]
		if bill.Reverted != revert || bill.Energy.EnergyUsage == 0 || d.Depth() != 0 {
			t.Fatalf("execution %+v, depth=%d", bill, d.Depth())
		}
		o, err = st.Accounts.Get(contract)
		if err != nil {
			t.Fatal(err)
		}
		a, err = st.Accounts.Get(caller)
		if err != nil {
			t.Fatal(err)
		}
		wantUsage, wantWindow, wantCaller := int64(38_000), int64(24_842_176), bill.Energy.EnergyUsage
		if revert {
			wantUsage, wantWindow, wantCaller = 8000, 10_000_333, 10_000+wantCaller
		}
		if w := delegationWindow(o, core.ResourceCode_ENERGY); w.Usage != wantUsage || w.RawSize != wantWindow || a.AccountResource.EnergyUsage != wantCaller {
			t.Fatalf("revert=%v owner %+v, caller %+v", revert, w, a.AccountResource)
		}
	}
}
