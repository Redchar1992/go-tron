package actuator

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Stake 2.0 resource DELEGATION: DelegateResourceContract / UnDelegateResourceContract — the
// Stake2.0 on-chain energy/bandwidth rental. Delegation moves a slice of the owner's FrozenV2
// stake into a DelegatedResourceV2(from,to) entry and credits the receiver's
// acquired-delegated-V2 balance, so the receiver's getAllFrozenBalanceForEnergy (which counts
// acquired-delegated-in) — and thus its staked-energy derivation — rises, letting it run
// contracts on the delegator's stake. The owner's OWN weight is unchanged: its frozenV2 drops
// but its delegated-out rises, and getFrozenV2BalanceWithDelegated counts both, so
// TOTAL_ENERGY_WEIGHT does not move on delegate/undelegate (only on freeze/unfreeze).
//
// The owner and receiver use the native slot clock for usage and milliseconds for
// lock expiries. Validation is read-only; execution writes in the caller's session.

// delegatedV2 accessors: V2 energy delegated/acquired live on AccountResource; bandwidth on
// Account (matching java-tron AccountCapsule).
func addDelegatedV2(a *core.Account, res core.ResourceCode, d int64) {
	if res == core.ResourceCode_BANDWIDTH {
		a.DelegatedFrozenV2BalanceForBandwidth += d
		return
	}
	ensureResource(a)
	a.AccountResource.DelegatedFrozenV2BalanceForEnergy += d
}

func acquiredDelegatedV2(a *core.Account, res core.ResourceCode) int64 {
	if res == core.ResourceCode_BANDWIDTH {
		return a.GetAcquiredDelegatedFrozenV2BalanceForBandwidth()
	}
	return a.GetAccountResource().GetAcquiredDelegatedFrozenV2BalanceForEnergy()
}

func addAcquiredDelegatedV2(a *core.Account, res core.ResourceCode, d int64) {
	if res == core.ResourceCode_BANDWIDTH {
		a.AcquiredDelegatedFrozenV2BalanceForBandwidth += d
		return
	}
	ensureResource(a)
	a.AccountResource.AcquiredDelegatedFrozenV2BalanceForEnergy += d
}

func setAcquiredDelegatedV2(a *core.Account, res core.ResourceCode, v int64) {
	if res == core.ResourceCode_BANDWIDTH {
		a.AcquiredDelegatedFrozenV2BalanceForBandwidth = v
		return
	}
	ensureResource(a)
	a.AccountResource.AcquiredDelegatedFrozenV2BalanceForEnergy = v
}

func drBalance(d *core.DelegatedResource, res core.ResourceCode) int64 {
	if res == core.ResourceCode_BANDWIDTH {
		return d.GetFrozenBalanceForBandwidth()
	}
	return d.GetFrozenBalanceForEnergy()
}

// ---- DelegateResource ----

type delegateResourceActuator struct{}

func (delegateResourceActuator) unpack(ctx *Context) (*core.DelegateResourceContract, error) {
	c := new(core.DelegateResourceContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return nil, fmt.Errorf("unpack DelegateResourceContract: %w", err)
	}
	return c, nil
}

func (a delegateResourceActuator) Validate(ctx *Context) error {
	if err := requireDelegate(ctx, "Delegate resource"); err != nil {
		return err
	}
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid owner address: %w", err)
	}
	owner, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return fmt.Errorf("actuator: delegate owner account missing: %w", err)
	}
	if c.GetBalance() < trxPrecision {
		return errors.New("actuator: delegateBalance must be greater than or equal to 1 TRX")
	}
	if !validV2Resource(c.GetResource()) {
		return fmt.Errorf("actuator: no support for resource delegate, got %v", c.GetResource())
	}
	now, err := ctx.State.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return err
	}
	available, err := delegatable(ctx.State, owner, c.Resource, now)
	if err != nil {
		return err
	}
	if available < c.Balance {
		return errors.New("actuator: delegateBalance exceeds the owner's frozenV2 available for delegate")
	}

	receiver := c.GetReceiverAddress()
	if _, err := address.FromBytes(receiver); err != nil {
		return fmt.Errorf("actuator: invalid receiverAddress: %w", err)
	}
	if bytes.Equal(receiver, c.GetOwnerAddress()) {
		return errors.New("actuator: receiverAddress must not be the same as ownerAddress")
	}
	rc, err := ctx.State.Accounts.Get(receiver)
	if err != nil {
		return fmt.Errorf("actuator: receiver account [%x] does not exist", receiver)
	}
	if c.Lock {
		slots, limit, custom, err := delegateSlots(ctx.State, c.LockPeriod)
		if err != nil {
			return err
		}
		if custom {
			if slots < 0 || slots > limit {
				return fmt.Errorf("actuator: delegate lock period %d outside 0..%d", slots, limit)
			}
			old, err := delegationRecord(ctx.State, c.OwnerAddress, receiver, true)
			if err != nil {
				return err
			}
			if old != nil && delegateDuration(slots) < drExpiry(old, c.Resource)-now {
				return errors.New("actuator: delegate lock period shorter than remaining lock")
			}
		}
	}
	if rc.GetType() == core.AccountType_Contract {
		return errors.New("actuator: do not allow delegate resources to contract addresses")
	}
	return nil
}

func (a delegateResourceActuator) Execute(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	st := ctx.State
	owner, err := st.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return err
	}
	receiverAddr := c.GetReceiverAddress()
	rc, err := st.Accounts.Get(receiverAddr)
	if err != nil {
		return err
	}
	res := c.GetResource()
	balance := c.GetBalance()

	now, err := st.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return err
	}
	var expiry int64
	if c.Lock {
		slots, _, _, err := delegateSlots(st, c.LockPeriod)
		if err != nil {
			return err
		}
		expiry = now + delegateDuration(slots)
	}
	if err := unlockExpired(st, c.OwnerAddress, receiverAddr, now); err != nil {
		return err
	}
	dr, err := delegationRecord(st, c.OwnerAddress, receiverAddr, c.Lock)
	if err != nil {
		return err
	}
	if dr == nil {
		dr = &core.DelegatedResource{From: c.OwnerAddress, To: receiverAddr}
	}
	changeDR(dr, res, balance, expiry)
	if err = st.Delegated.PutV2(dr, c.Lock); err != nil {
		return err
	}
	if err := st.DelegatedIndex.DelegateV2(c.GetOwnerAddress(), receiverAddr, now); err != nil {
		return err
	}

	// Receiver gains usable (acquired-delegated-in) resource.
	addAcquiredDelegatedV2(rc, res, balance)
	if err := st.Accounts.Put(rc); err != nil {
		return err
	}

	// Owner moves the slice from own frozenV2 to delegated-out (weight preserved).
	addDelegatedV2(owner, res, balance)
	addFrozenV2(owner, res, -balance)
	return st.Accounts.Put(owner)
}

// ---- UnDelegateResource ----

type unDelegateResourceActuator struct{}

func (unDelegateResourceActuator) unpack(ctx *Context) (*core.UnDelegateResourceContract, error) {
	c := new(core.UnDelegateResourceContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return nil, fmt.Errorf("unpack UnDelegateResourceContract: %w", err)
	}
	return c, nil
}

func (a unDelegateResourceActuator) Validate(ctx *Context) error {
	if err := requireDelegate(ctx, "unDelegate resource"); err != nil {
		return err
	}
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid owner address: %w", err)
	}
	if _, err := address.FromBytes(c.GetReceiverAddress()); err != nil {
		return fmt.Errorf("actuator: invalid receiverAddress: %w", err)
	}
	if bytes.Equal(c.OwnerAddress, c.ReceiverAddress) {
		return errors.New("actuator: receiverAddress must not equal ownerAddress")
	}
	if _, err := ctx.State.Accounts.Get(c.OwnerAddress); err != nil {
		return fmt.Errorf("actuator: undelegate owner missing: %w", err)
	}
	if !validV2Resource(c.GetResource()) {
		return fmt.Errorf("actuator: no support for resource delegate, got %v", c.GetResource())
	}
	if c.Balance <= 0 {
		return errors.New("actuator: unDelegateBalance must be more than 0 TRX")
	}
	open, err := delegationRecord(ctx.State, c.OwnerAddress, c.ReceiverAddress, false)
	if err != nil {
		return err
	}
	locked, err := delegationRecord(ctx.State, c.OwnerAddress, c.ReceiverAddress, true)
	if err != nil {
		return err
	}
	if open == nil && locked == nil {
		return errors.New("actuator: delegated Resource does not exist")
	}
	now, err := ctx.State.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return err
	}
	available := drBalance(open, c.Resource)
	if locked != nil && drExpiry(locked, c.Resource) < now {
		available += drBalance(locked, c.Resource)
	}
	if available < c.Balance {
		return fmt.Errorf("actuator: insufficient delegatedFrozenBalance, unDelegateBalance=%d", c.Balance)
	}

	return nil
}

func (a unDelegateResourceActuator) Execute(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	st := ctx.State
	owner, err := st.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return err
	}
	res := c.GetResource()
	balance := c.GetBalance()
	receiverAddr := c.GetReceiverAddress()

	now, err := st.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return err
	}
	rc, err := st.Accounts.Get(receiverAddr)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return err
	}
	if err == nil {
		if err := recallAccounts(ctx, owner, rc, res, balance, now); err != nil {
			return err
		}
		if err := st.Accounts.Put(rc); err != nil {
			return err
		}
	}
	if err := unlockExpired(st, c.OwnerAddress, receiverAddr, now); err != nil {
		return err
	}
	dr, err := delegationRecord(st, c.OwnerAddress, receiverAddr, false)
	if err != nil {
		return err
	}
	if dr == nil {
		return errors.New("actuator: delegated Resource does not exist")
	}
	changeDR(dr, res, -balance, 0)
	if drEmpty(dr) {
		if err := st.Delegated.DeleteV2(c.OwnerAddress, receiverAddr, false); err != nil {
			return err
		}
		locked, err := delegationRecord(st, c.OwnerAddress, receiverAddr, true)
		if err != nil {
			return err
		}
		if locked == nil {
			if err := st.DelegatedIndex.UnDelegateV2(c.OwnerAddress, receiverAddr); err != nil {
				return err
			}
		}
	} else if err := st.Delegated.PutV2(dr, false); err != nil {
		return err
	}

	// Owner reclaims the slice: delegated-out -> own frozenV2 (weight preserved).
	addDelegatedV2(owner, res, -balance)
	addFrozenV2(owner, res, balance)
	return st.Accounts.Put(owner)
}
