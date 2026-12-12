package node

import (
	"bytes"
	"encoding/hex"
	"math"
	"path/filepath"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/state"
)

func TestMainnetContractBlockEnergyParentBoundary(t *testing.T) {
	const now = int64(596719316)
	const stake = int64(7593000000)
	who := append([]byte{0x41}, bytes.Repeat([]byte{0x12}, 20)...)
	owner := hex.EncodeToString(who)
	for _, recall := range []int64{0, now - 89} {
		for _, age := range []int64{28799, 28800, 28801} {
			for _, delta := range []int64{-1, 0, 1} {
				r := &CheckpointReport{EnergyActivity: &replay.EnergyActivityAudit{ParentSlot: now, Payers: []replay.EnergyPayer{{Address: owner, GrantSun: stake, LastRecallSlot: recall}}}}
				st := state.New(db.NewDatabase(db.NewMemKV()))
				if compareEnergyParent(r, st) == nil || r.EnergyParent != nil {
					t.Fatal("missing account credited")
				}
				slot := now - age
				if recall != 0 {
					slot = recall + age - 28800
				}
				a := &core.Account{Address: who, AccountResource: &core.Account_AccountResource{
					AcquiredDelegatedFrozenV2BalanceForEnergy: stake + delta, EnergyUsage: 72133, LatestConsumeTimeForEnergy: slot,
					EnergyWindowOptimized: true, EnergyWindowSize: 28800000}}
				if e := st.Accounts.Put(a); e != nil {
					t.Fatal(e)
				}
				if e := compareEnergyParent(r, st); e != nil {
					t.Fatal(e)
				}
				got := r.EnergyParent
				if got == nil || got.Checked != 1 || (got.GrantFloorsMatched == 1) != (delta >= 0) ||
					(got.ClockPredictionsMatched == 1) != ((recall == 0 && age >= 28800) || (recall != 0 && slot == recall)) ||
					(len(r.Divergences) == 0) != (delta >= 0 && slot >= recall) {
					t.Fatalf("recall=%d age=%d delta=%d: %+v %+v", recall, age, delta, got, r.Divergences)
				}
				if recall == 0 {
					expected := int64(0)
					if age == 28799 {
						expected = 2
					}
					if got.Accounts[0].RecoveredUsage != expected {
						t.Fatalf("at cutoff %d: got %+v", age, got)
					}
				}
				current, e := st.Accounts.Get(who)
				if e != nil || current.AccountResource.EnergyUsage != 72133 || current.AccountResource.LatestConsumeTimeForEnergy != slot {
					t.Fatal("probe persisted usage")
				}
			}
		}
	}
}

// Use the whole signed cohort, but deliberately controlled native account
// rows. A failure at the last address must not publish 61 positive matches.
func TestMainnetContractBlockEnergyParentCohort(t *testing.T) {
	path := filepath.Join("..", "..", "test", "differential", "testdata", "contract_block.json")
	f, err := replay.LoadContractBlock(path)
	if err != nil {
		t.Fatal(err)
	}
	history, err := f.AuditEnergyActivity(path)
	if err != nil || history == nil || len(history.Payers) != 62 {
		t.Fatal("missing payer binding", err)
	}
	st := state.New(db.NewDatabase(db.NewMemKV()))
	r := &CheckpointReport{EnergyActivity: history}
	for i, p := range history.Payers {
		addr, e := hex.DecodeString(p.Address)
		if e != nil {
			t.Fatal(e)
		}
		slot := p.LastRecallSlot
		if slot == 0 {
			slot = history.ParentSlot - 28800
		}
		a := &core.Account{Address: addr, AccountResource: &core.Account_AccountResource{AcquiredDelegatedFrozenV2BalanceForEnergy: p.GrantSun, LatestConsumeTimeForEnergy: slot, EnergyUsage: 72133}}
		if i == 61 {
			if compareEnergyParent(r, st) == nil || r.EnergyParent != nil || len(r.Divergences) != 0 {
				t.Fatal("partial read set credited")
			}
			a.AccountResource.LatestConsumeTimeForEnergy++
		}
		if e = st.Accounts.Put(a); e != nil {
			t.Fatal(e)
		}
	}
	if err = compareEnergyParent(r, st); err != nil {
		t.Fatal(err)
	}
	if r.EnergyParent == nil || r.EnergyParent.Checked != 62 || r.EnergyParent.ClockPredictionsMatched != 61 || r.EnergyParent.GrantFloorsMatched != 62 || len(r.NotVerified) != 1 || len(r.Divergences) != 0 {
		t.Fatal("unexplained clock incorrectly credited")
	}
	if compareEnergyParent(r, st) == nil {
		t.Fatal("double credit")
	}
}

func TestMainnetContractBlockEnergyParentMalformed(t *testing.T) {
	const now int64 = 596719316
	addr := bytes.Repeat([]byte{0x41}, 21)
	hist := &replay.EnergyActivityAudit{ParentSlot: now, Payers: []replay.EnergyPayer{{Address: hex.EncodeToString(addr), GrantSun: 7593000000}}}
	for name, ar := range map[string]*core.Account_AccountResource{
		"negative usage":     {EnergyUsage: -1},
		"overflow":           {EnergyUsage: math.MaxInt64},
		"negative slot":      {LatestConsumeTimeForEnergy: -1},
		"future":             {LatestConsumeTimeForEnergy: now + 1},
		"negative principal": {AcquiredDelegatedFrozenV2BalanceForEnergy: -1},
		"negative size":      {EnergyWindowSize: -1},
		"long":               {EnergyWindowSize: 28801},
		"long fractional":    {EnergyWindowSize: 28800001, EnergyWindowOptimized: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := &CheckpointReport{EnergyActivity: hist}
			st := state.New(db.NewDatabase(db.NewMemKV()))
			if err := st.Accounts.Put(&core.Account{Address: addr, AccountResource: ar}); err != nil {
				t.Fatal(err)
			}
			if compareEnergyParent(r, st) == nil || r.EnergyParent != nil || len(r.Divergences) != 0 {
				t.Fatal("malformed account counted")
			}
		})
	}
}
