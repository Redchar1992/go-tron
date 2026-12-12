package node

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"math"

	"github.com/Redchar1992/go-tron/internal/resource"
	"github.com/Redchar1992/go-tron/internal/state"
)

// ParentEnergyComparison never substitutes observations for native state.
// A newer clock can be an unindexed sponsor charge: disclose it rather than
// overriding a genuine parent or reporting the clock prediction as verified.
type ParentEnergyComparison struct {
	Checked                 int                   `json:"checked"`
	GrantFloorsMatched      int                   `json:"grantFloorsMatched"`
	ClockPredictionsMatched int                   `json:"clockPredictionsMatched"`
	Accounts                []ParentEnergyAccount `json:"accounts"`
}
type ParentEnergyAccount struct {
	Address        string `json:"address"`
	AcquiredSun    int64  `json:"acquiredV2Sun"`
	StoredUsage    int64  `json:"storedUsage"`
	LastSlot       int64  `json:"lastSlot"`
	RawWindow      int64  `json:"rawWindow"`
	Optimized      bool   `json:"optimized"`
	RecoveredUsage int64  `json:"recoveredUsage"`
	ClockMatched   bool   `json:"clockMatched"`
}

// Read the immutable base AFTER Manager admission/settlement. Using m.state here
// would observe the sweeps' own consumption and turn the check into a tautology.
func compareEnergyParent(r *CheckpointReport, parent *state.State) error {
	history := r.EnergyActivity
	if history == nil {
		return nil
	}
	if r.EnergyParent != nil || len(history.Payers) == 0 {
		return errors.New("invalid or repeated parent energy check")
	}
	var out ParentEnergyComparison
	for _, p := range history.Payers {
		who, e := hex.DecodeString(p.Address)
		if e != nil {
			return e
		}
		a, e := parent.Accounts.Get(who)
		if e != nil {
			return fmt.Errorf("historical energy account %s: %w", p.Address, e)
		}
		if a == nil || !bytes.Equal(who, a.Address) {
			return fmt.Errorf("wrong native energy payer %s", p.Address)
		}
		ar := a.GetAccountResource()
		w := resource.UsageWindow{Usage: ar.GetEnergyUsage(), LastSlot: ar.GetLatestConsumeTimeForEnergy(), RawSize: ar.GetEnergyWindowSize(), Optimized: ar.GetEnergyWindowOptimized()}
		granted := ar.GetAcquiredDelegatedFrozenV2BalanceForEnergy()
		// Check the raw millislots before truncation. Reserve room for
		// fixed-point ceil and multiplication in the recovery calculation.
		maximum := int64(resource.DefaultWindowSlots)
		if w.Optimized {
			maximum *= 1000
		}
		const safeUsage = (math.MaxInt64 - resource.DefaultWindowSlots) / 1_000_000
		if granted < 0 || w.RawSize < 0 || w.RawSize > maximum || w.Usage < 0 || w.Usage > safeUsage ||
			w.LastSlot < 0 || w.LastSlot > history.ParentSlot {
			return fmt.Errorf("invalid native energy clock or principal at %s", p.Address)
		}
		matched := w.LastSlot == p.LastRecallSlot
		if p.LastRecallSlot == 0 {
			matched = w.LastSlot <= history.ParentSlot-resource.DefaultWindowSlots
		}
		recovered := w.Recovered(history.ParentSlot, resource.WindowPolicy{Stake2: true})
		out.Accounts = append(out.Accounts, ParentEnergyAccount{p.Address, granted, w.Usage, w.LastSlot, w.RawSize, w.Optimized, recovered, matched})
	}
	// Do not award partial credit for a read set missing a later account.
	for i, p := range history.Payers {
		account := out.Accounts[i]
		out.Checked++
		if account.AcquiredSun >= p.GrantSun {
			out.GrantFloorsMatched++
		} else {
			addDivergence(&r.ContractBlockReport, "block", "parentEnergyGrant:"+p.Address, ">="+fmt.Sprint(p.GrantSun), fmt.Sprint(account.AcquiredSun))
		}
		if account.ClockMatched {
			out.ClockPredictionsMatched++
		} else if account.LastSlot < p.LastRecallSlot {
			addDivergence(&r.ContractBlockReport, "block", "parentEnergyClock:"+p.Address, ">="+fmt.Sprint(p.LastRecallSlot), fmt.Sprint(account.LastSlot))
		} else {
			r.NotVerified = append(r.NotVerified, "unexplained newer parent energy clock: "+p.Address)
		}
	}
	r.EnergyParent = &out
	return nil
}
