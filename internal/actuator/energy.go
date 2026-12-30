package actuator

import (
	"bytes"
	"errors"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
	"github.com/Redchar1992/go-tron/internal/state"
)

// This file maps stored account + block + dynamic-property state onto the pure
// staked-energy derivation in internal/resource (resource.AvailableStakedEnergy). It is the
// state-facing half of java-tron EnergyProcessor.getAccountLeftEnergyFromFreeze; the
// arithmetic lives in resource/stake.go.

// energyDynamicProps carries the DynamicPropertiesStore globals the staked-energy
// derivation reads. It is populated from the PropertyStore (energyDynamicPropsFromState);
// on a from-genesis chain these hold the seeded fresh-chain defaults (weight 0), which makes
// globalEnergyLimit return 0 so every account's available staked energy is 0 — exactly the
// pre-M3.5d behavior where the caller burns all consumed energy as TRX. Once freeze actuators
// grow TOTAL_ENERGY_WEIGHT above 0 the same derivation returns real staked energy with no
// change to the call sites.
type energyDynamicProps struct {
	genesisTimestamp        int64
	totalEnergyCurrentLimit int64
	totalEnergyWeight       int64
	window                  resource.WindowPolicy
	allowNewReward          bool
}

// energyDynamicPropsFromState reads the staked-energy derivation's network globals from the
// PropertyStore (java-tron DynamicPropertiesStore.getTotalEnergyCurrentLimit /
// getTotalEnergyWeight / supportUnfreezeDelay / allowNewReward).
func energyDynamicPropsFromState(st *state.State) (energyDynamicProps, error) {
	currentLimit, err := st.Properties.TotalEnergyCurrentLimit()
	if err != nil {
		return energyDynamicProps{}, err
	}
	weight, err := st.Properties.TotalEnergyWeight()
	if err != nil {
		return energyDynamicProps{}, err
	}
	window, err := st.Properties.ResourceWindowPolicy()
	if err != nil {
		return energyDynamicProps{}, err
	}
	newReward, err := st.Properties.AllowNewReward()
	if err != nil {
		return energyDynamicProps{}, err
	}
	epoch, err := st.Properties.ResourceGenesisTimestamp()
	if err != nil {
		return energyDynamicProps{}, err
	}
	return energyDynamicProps{
		genesisTimestamp:        epoch,
		totalEnergyCurrentLimit: currentLimit,
		totalEnergyWeight:       weight,
		window:                  window,
		allowNewReward:          newReward,
	}, nil
}

// allFrozenBalanceForEnergy mirrors AccountCapsule.getAllFrozenBalanceForEnergy: own V1+V2
// energy stake plus energy delegated TO this account (V1+V2), all in sun.
func allFrozenBalanceForEnergy(a *core.Account) int64 {
	res := a.GetAccountResource()
	total := res.GetFrozenBalanceForEnergy().GetFrozenBalance() // V1 self-frozen for energy
	total += res.GetAcquiredDelegatedFrozenBalanceForEnergy()   // V1 delegated to me
	total += res.GetAcquiredDelegatedFrozenV2BalanceForEnergy() // V2 delegated to me
	for _, f := range a.GetFrozenV2() {                         // V2 self-frozen for energy
		if f.GetType() == core.ResourceCode_ENERGY {
			total += f.GetAmount()
		}
	}
	return total
}

// availableStakedEnergy derives an account's currently-available staked energy at the given
// block, faithful to EnergyProcessor.getAccountLeftEnergyFromFreeze. A nil account (never
// seen on chain) has no stake.
func availableStakedEnergy(a *core.Account, blockTimestampMs int64, props energyDynamicProps) int64 {
	return resource.AvailableStakedEnergy(stakedEnergyInput(a, blockTimestampMs, props))
}

func stakedEnergyInput(a *core.Account, blockTimestampMs int64, props energyDynamicProps) resource.StakedEnergyInput {
	res := a.GetAccountResource()
	return resource.StakedEnergyInput{
		FrozenBalanceForEnergy:  allFrozenBalanceForEnergy(a),
		EnergyUsage:             res.GetEnergyUsage(),
		LatestConsumeSlot:       res.GetLatestConsumeTimeForEnergy(),
		WindowSize:              resource.DecodedWindowSlots(res.GetEnergyWindowSize(), res.GetEnergyWindowOptimized()),
		NowSlot:                 resource.HeadSlot(blockTimestampMs, props.genesisTimestamp),
		TotalEnergyCurrentLimit: props.totalEnergyCurrentLimit,
		TotalEnergyWeight:       props.totalEnergyWeight,
		SupportUnfreezeDelay:    props.window.Stake2,
		AllowNewReward:          props.allowNewReward,
	}
}

// A provider-only payer has no local stake. A corrupt row must never be
// treated as absent or written under a different key during reservation.
func energyPayer(st *state.State, addr []byte) (*core.Account, error) {
	a, err := st.Accounts.Get(addr)
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	if err == nil && !bytes.Equal(a.GetAddress(), addr) {
		return nil, errors.New("energy payer address mismatch")
	}
	return a, err
}

// The provisional charge is visible to TVM Stake 2.0 operations in the
// execution session, including calls which inspect or reclaim the caller's stake.
func (p energyDynamicProps) reserve(st *state.State, acct *core.Account, amount, slot int64) (*resource.EnergyReservation, error) {
	if acct == nil {
		return nil, nil // a provider-only account has no local resource state
	}
	r, err := p.window.Reserve(delegationWindow(acct, core.ResourceCode_ENERGY), amount, slot)
	if err != nil {
		return nil, err
	}
	saveDelegationWindow(acct, core.ResourceCode_ENERGY, r.Merged)
	return &r, st.Accounts.Put(acct)
}

// settleEnergy runs after the VM flush. A failed VM frame pays for its actual
// burn from the original state, with no committed reservation to subtract.
func (p energyDynamicProps) settleEnergy(st *state.State, addr []byte, r *resource.EnergyReservation, usage, total, nowSlot, nowMs int64, optimize bool) error {
	if total == 0 && (r == nil || !optimize) {
		// TransactionTrace.pay retained a successful zero-bill reservation
		// until ALLOW_TVM_RESOURCE_OPTIMIZATION enabled explicit write-back.
		return nil
	}
	acct, err := energyPayer(st, addr)
	if err != nil || acct == nil {
		return err
	}
	w := delegationWindow(acct, core.ResourceCode_ENERGY)
	if r != nil {
		w, err = p.window.ResetEnergy(*r, w, optimize, p.totalEnergyCurrentLimit)
		if err != nil {
			return err
		}
	}
	if total > 0 {
		w, err = p.window.Consume(w, usage, nowSlot)
		if err != nil {
			return err
		}
		acct.LatestOprationTime = nowMs
	}
	saveDelegationWindow(acct, core.ResourceCode_ENERGY, w)
	return st.Accounts.Put(acct)
}
