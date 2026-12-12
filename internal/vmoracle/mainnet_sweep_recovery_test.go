package vmoracle

import (
	"encoding/hex"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/resource"
	"google.golang.org/protobuf/proto"
)

// Reuse the real receiver window in the next round of each scenario. All
// other stock (including the delegator's) is controlled, not historical.
func recallWindows(t *testing.T, j *OracleClient, payer replay.EnergyPayer) [2]resource.UsageWindow {
	t.Helper()
	var stock [2]resource.UsageWindow
	policy := resource.WindowPolicy{Stake2: true, Scaled: true}
	for _, r := range payer.Rounds {
		tx, err := r.Recall.BuildTx()
		if err != nil {
			t.Fatal(err)
		}
		v, ok := signedDelegation(t, tx)
		if !ok || !v.recall || hex.EncodeToString(v.to) != payer.Address || v.res != core.ResourceCode_ENERGY || v.sun != payer.GrantSun {
			t.Fatal("wrong recall")
		}
		request := DelegationInput{ParentMS: r.RecallSlot * 3000, Signed: []string{assetHex(t, tx)}}
		type check struct {
			delegationStep
			AfterCharge string
		}
		var want []check
		for i, w := range stock {
			s := prepareDelegation(t, v, request.ParentMS, "exact")
			s.EnergyWeight, s.EnergyLimit = 20_000_000_000, 190_000_000_000
			s.Accounts[hex.EncodeToString(v.from)] = assetHex(t, &core.Account{Address: v.from, Balance: 1111, AccountResource: &core.Account_AccountResource{DelegatedFrozenV2BalanceForEnergy: v.sun}})
			ar := &core.Account_AccountResource{AcquiredDelegatedFrozenV2BalanceForEnergy: v.sun, EnergyUsage: w.Usage, LatestConsumeTimeForEnergy: w.LastSlot, EnergyWindowSize: w.RawSize, EnergyWindowOptimized: w.Optimized}
			a := &core.Account{Address: v.to, Balance: 2222, AccountResource: ar}
			if i == 1 {
				a.FrozenV2 = []*core.Account_FreezeV2{{Type: v.res, Amount: v.sun}}
			}
			s.Accounts[payer.Address] = assetHex(t, a)
			var charged string
			if r.StakeUsage != 0 {
				if w.LastSlot >= r.ChargeSlot || r.ChargeSlot >= r.RecallSlot || r.StakeUsage > int64(i+1)*(v.sun/1_000_000)*19/2-w.Recovered(r.ChargeSlot, policy) {
					t.Fatalf("unfunded prior usage at %d", r.ChargeHeight)
				}
				s.EnergyPayer, s.ChargeMS, s.ChargeEnergy = payer.Address, r.ChargeSlot*3000, r.StakeUsage
				w = w.Consume(r.StakeUsage, r.ChargeSlot, policy)
				ar.EnergyUsage, ar.LatestConsumeTimeForEnergy, ar.EnergyWindowSize, ar.EnergyWindowOptimized = w.Usage, w.LastSlot, w.RawSize, w.Optimized
				a.LatestOprationTime = s.ChargeMS
				charged = assetHex(t, a)
			}
			request.Stocks = append(request.Stocks, s)
			// Do not let Go's charged bytes seed the JVM.
			s.Accounts = map[string]string{hex.EncodeToString(v.from): s.Accounts[hex.EncodeToString(v.from)], payer.Address: assetHex(t, a)}
			step := goDelegations(t, []*core.Transaction{tx}, request.ParentMS, s)[0]
			if !step.Accepted || step.TxID != r.Recall.TxID {
				t.Fatalf("rejected recall %d", r.RecallHeight)
			}
			raw, e := hex.DecodeString(step.Accounts[payer.Address])
			var out core.Account
			if e != nil || proto.Unmarshal(raw, &out) != nil || out.AccountResource == nil {
				t.Fatal("missing receiver after recall")
			}
			x := out.AccountResource
			if x.AcquiredDelegatedFrozenV2BalanceForEnergy != 0 || x.LatestConsumeTimeForEnergy != r.RecallSlot || i == 0 && x.EnergyUsage != 0 {
				t.Fatalf("receiver #%d after recall %d: %v", payer.Index, r.RecallHeight, x)
			}
			stock[i] = resource.UsageWindow{Usage: x.EnergyUsage, LastSlot: x.LatestConsumeTimeForEnergy, RawSize: x.EnergyWindowSize, Optimized: x.EnergyWindowOptimized}
			want = append(want, check{step, charged})
		}
		if j != nil {
			var result struct{ Runs [][]check }
			if e := j.roundTrip(Request{Method: "delegation", Delegation: &request}, &result); e != nil {
				t.Fatalf("JVM recall %d: %v", r.RecallHeight, e)
			}
			if len(result.Runs) != len(want) {
				t.Fatal("missing prior-charge scenarios")
			}
			for i, run := range result.Runs {
				if len(run) != 1 || !reflect.DeepEqual(run[0], want[i]) {
					t.Fatalf("JVM prior charge/recall at %d case %d: got %+v want %+v", r.RecallHeight, i, run, want[i])
				}
			}
		}
	}
	return stock
}

type recoveryCase struct {
	Index     int   `json:"index"`
	Slot      int64 `json:"lastSlot"`
	Retained  int64 `json:"retainedUsage"`
	Recovered int64 `json:"usageAtParent"`
	Limit     int64 `json:"modeledLimit"`
}

// Both scenarios start active payers at zero debt. A owes nothing after a
// full recall of its sole grant. B has equal self-stake and keeps part of
// the debt. The same inclusion proofs and charges support both. Quiet
// accounts carry nonzero debt at the oldest possible expired slot instead.
func (b sweepBatch) recovery(t *testing.T, j *OracleClient, factor int64, first []sweepMeasurement) map[string]any {
	t.Helper()
	a, err := b.fixture.AuditEnergyActivity(filepath.Join(repoRoot(t), "test/differential/testdata/contract_block.json"))
	if err != nil || a == nil || len(a.Payers) != len(first) {
		t.Fatal("missing matched history", err)
	}
	worlds := [2]map[string]Account{{}, {}}
	var cases []recoveryCase
	retained := 0
	policy := resource.WindowPolicy{Stake2: true, Scaled: true}
	for n, p := range a.Payers {
		if b.calls[n].index != p.Index || b.calls[n].tx.Owner != p.Address || p.GrantSun != sweepPrincipal {
			t.Fatal("foreign payer")
		}
		windows := recallWindows(t, j, p)
		for i, w := range windows {
			var extra int64
			if len(p.Rounds) == 0 {
				w.Usage, w.LastSlot = b.capacity, a.ParentSlot-resource.DefaultWindowSlots
				if w.Recovered(a.ParentSlot-1, policy) == 0 || w.Recovered(a.ParentSlot, policy) != 0 || w.Recovered(a.ParentSlot+1, policy) != 0 {
					t.Fatal("incorrect recovery cutoff")
				}
			} else if i == 1 {
				extra = p.GrantSun
			}
			debt := w.Recovered(a.ParentSlot, policy)
			if i == 0 && debt != 0 {
				t.Fatal("residual in sole grant scenario")
			}
			limit := (p.GrantSun+extra)/1_000_000*19/2 - debt
			if i == 1 {
				if debt > 0 {
					retained++
				}
				cases = append(cases, recoveryCase{p.Index, w.LastSlot, w.Usage, debt, limit})
			}
			worlds[i][p.Address] = Account{AcquiredDelegatedV2Energy: p.GrantSun, FrozenV2Energy: extra, EnergyUsage: w.Usage, LatestConsumeSlot: w.LastSlot, EnergyWindowSize: w.RawSize, EnergyWindowOptimized: w.Optimized}
		}
	}
	if retained == 0 {
		t.Fatal("no retained usage control")
	}
	for i, accounts := range worlds {
		if !slices.Equal(first, b.run(t, j, factor, 19, accounts)) {
			t.Fatalf("prior recovery changed observed sweeps: %d", i)
		}
	}
	t.Logf("conditional recovery: %d prior charges and %d recalls per model; %d retained debtor(s) with extra stake", a.Triggers, a.Recalls, retained)
	return map[string]any{"activity": a, "models": 2, "retainedWithOwnStake": retained, "withOwnStake": cases, "targetMatchesPerModel": len(first), "assumptions": "Active starts at zero; sole grant vs equal additional self stake. Quiet clock at expiry. Indexed prior bills are not a state proof."}
}
