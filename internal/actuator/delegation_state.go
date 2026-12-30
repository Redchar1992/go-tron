package actuator

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
	"github.com/Redchar1992/go-tron/internal/state"
)

const defaultDelegateSlots int64 = 3 * 86_400_000 / resource.BlockProducedIntervalMs

func delegateDuration(slots int64) int64 { return slots * resource.BlockProducedIntervalMs }

func requireDelegate(ctx *Context, name string) error {
	on, err := ctx.State.Properties.SupportDR()
	if err != nil {
		return err
	}
	if !on {
		return errors.New("actuator: no support for resource delegate")
	}
	return requireStake2(ctx, name)
}
func delegateSlots(st *state.State, requested int64) (slots, maxSlots int64, custom bool, err error) {
	maxSlots, present, err := st.Properties.GetInt64([]byte("MAX_DELEGATE_LOCK_PERIOD"))
	if err != nil {
		return 0, 0, false, err
	}
	if !present || maxSlots <= defaultDelegateSlots {
		return defaultDelegateSlots, defaultDelegateSlots, false, nil
	}
	if requested == 0 {
		requested = defaultDelegateSlots
	}
	return requested, maxSlots, true, nil
}

func delegationRecord(st *state.State, from, to []byte, locked bool) (*core.DelegatedResource, error) {
	d, err := st.Delegated.GetV2(from, to, locked)
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(d.From, from) || !bytes.Equal(d.To, to) {
		return nil, errors.New("actuator: delegation capsule does not match its key")
	}
	return d, nil
}
func drExpiry(d *core.DelegatedResource, r core.ResourceCode) int64 {
	if r == core.ResourceCode_BANDWIDTH {
		return d.GetExpireTimeForBandwidth()
	}
	return d.GetExpireTimeForEnergy()
}
func changeDR(d *core.DelegatedResource, r core.ResourceCode, amount, expires int64) {
	if r == core.ResourceCode_BANDWIDTH {
		d.FrozenBalanceForBandwidth += amount
		d.ExpireTimeForBandwidth = expires
	} else {
		d.FrozenBalanceForEnergy += amount
		d.ExpireTimeForEnergy = expires
	}
}
func drEmpty(d *core.DelegatedResource) bool {
	return d.GetFrozenBalanceForEnergy() == 0 && d.GetFrozenBalanceForBandwidth() == 0
}

// Native store migrates both lanes, strictly AFTER their millisecond deadlines.
// In particular a partial migration preserves the other lane and index edges.
func unlockExpired(st *state.State, from, to []byte, now int64) error {
	locked, err := delegationRecord(st, from, to, true)
	if err != nil || locked == nil {
		return err
	}
	if locked.ExpireTimeForEnergy >= now && locked.ExpireTimeForBandwidth >= now {
		return nil
	}
	open, err := delegationRecord(st, from, to, false)
	if err != nil {
		return err
	}
	if open == nil {
		open = &core.DelegatedResource{From: from, To: to}
	}
	for _, r := range []core.ResourceCode{core.ResourceCode_ENERGY, core.ResourceCode_BANDWIDTH} {
		if drExpiry(locked, r) < now {
			n := drBalance(locked, r)
			changeDR(open, r, n, 0)
			changeDR(locked, r, -n, 0)
		}
	}
	if drEmpty(locked) {
		err = st.Delegated.DeleteV2(from, to, true)
	} else {
		err = st.Delegated.PutV2(locked, true)
	}
	if err != nil {
		return err
	}
	return st.Delegated.PutV2(open, false)
}

func delegationWindow(a *core.Account, r core.ResourceCode) resource.UsageWindow {
	if r == core.ResourceCode_BANDWIDTH {
		return resource.UsageWindow{Usage: a.NetUsage, LastSlot: a.LatestConsumeTime, RawSize: a.NetWindowSize, Optimized: a.NetWindowOptimized}
	}
	ar := a.GetAccountResource()
	return resource.UsageWindow{Usage: ar.GetEnergyUsage(), LastSlot: ar.GetLatestConsumeTimeForEnergy(), RawSize: ar.GetEnergyWindowSize(), Optimized: ar.GetEnergyWindowOptimized()}
}
func saveDelegationWindow(a *core.Account, r core.ResourceCode, w resource.UsageWindow) {
	if r == core.ResourceCode_BANDWIDTH {
		a.NetUsage, a.LatestConsumeTime, a.NetWindowSize, a.NetWindowOptimized = w.Usage, w.LastSlot, w.RawSize, w.Optimized
		return
	}
	ensureResource(a)
	ar := a.AccountResource
	ar.EnergyUsage, ar.LatestConsumeTimeForEnergy, ar.EnergyWindowSize, ar.EnergyWindowOptimized = w.Usage, w.LastSlot, w.RawSize, w.Optimized
}
func eligibleStake(a *core.Account, r core.ResourceCode) int64 {
	if r == core.ResourceCode_BANDWIDTH {
		return bandwidth.FrozenBandwidth(a)
	}
	return allFrozenBalanceForEnergy(a)
}

type delegationMeter struct {
	slot, limit, weight int64
	policy              resource.WindowPolicy
}

func meterAt(st *state.State, r core.ResourceCode, headMS int64) (m delegationMeter, err error) {
	p := st.Properties
	epoch, err := p.ResourceGenesisTimestamp()
	if err != nil {
		return m, err
	}
	if headMS < epoch {
		return m, errors.New("actuator: resource head predates genesis")
	}
	m.slot = resource.HeadSlot(headMS, epoch)
	if m.policy, err = p.ResourceWindowPolicy(); err != nil {
		return m, err
	}
	if r == core.ResourceCode_BANDWIDTH {
		m.limit, err = p.TotalNetLimit()
		if err == nil {
			m.weight, err = p.TotalNetWeight()
		}
	} else {
		m.limit, err = p.TotalEnergyCurrentLimit()
		if err == nil {
			m.weight, err = p.TotalEnergyWeight()
		}
	}
	return m, err
}
func (m delegationMeter) window(a *core.Account, r core.ResourceCode) (resource.UsageWindow, error) {
	w := delegationWindow(a, r)
	if w.LastSlot > m.slot || w.LastSlot < 0 || w.Usage < 0 {
		return w, fmt.Errorf("actuator: invalid stored %s usage/slot %d/%d at slot %d", r, w.Usage, w.LastSlot, m.slot)
	}
	return w, nil
}

// Native validate() ages a freshly deserialized capsule; the admission probe is
// NEVER persisted. getV2{Energy,Net}Usage takes legacy and delegated-in first.
func delegatable(st *state.State, a *core.Account, r core.ResourceCode, now int64) (int64, error) {
	m, err := meterAt(st, r, now)
	if err != nil {
		return 0, err
	}
	w, err := m.window(a, r)
	if err != nil {
		return 0, err
	}
	aged, err := m.policy.Consume(w, 0, m.slot)
	if err != nil {
		return 0, err
	}
	used := resource.DelegationUsedPrincipal(aged.Usage, m.weight, m.limit)
	own := frozenV2Amount(a, r)
	return own - max(int64(0), used-(eligibleStake(a, r)-own)), nil
}
func recallAccounts(ctx *Context, owner, receiver *core.Account, r core.ResourceCode, principal, now int64) error {
	m, err := meterAt(ctx.State, r, now)
	if err != nil {
		return err
	}
	w, err := m.window(receiver, r)
	if err != nil {
		return err
	}
	// Native updateUsage ages the receiver window before any principal moves.
	rw, err := m.policy.Consume(w, 0, m.slot)
	if err != nil {
		return err
	}
	var transfer int64
	if acquiredDelegatedV2(receiver, r) < principal {
		setAcquiredDelegatedV2(receiver, r, 0)
	} else {
		recall := resource.RecalledUsage
		if ctx.fromVM {
			recall = resource.TVMRecalledUsage
		}
		transfer = recall(principal, eligibleStake(receiver, r), rw.Usage, m.limit, m.weight)
		addAcquiredDelegatedV2(receiver, r, -principal)
	}
	rw.Usage -= transfer
	saveDelegationWindow(receiver, r, rw)
	if transfer > 0 {
		ow, err := m.window(owner, r)
		if err != nil {
			return err
		}
		merged, err := m.policy.Recall(ow, transfer, rw, m.slot)
		if err != nil {
			return err
		}
		saveDelegationWindow(owner, r, merged)
	}
	return nil
}
