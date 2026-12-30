package actuator

import (
	"bytes"
	"errors"
	"fmt"
	"math"

	"github.com/holiman/uint256"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

// Disabled opcodes fault in the current frame. For an active proposal,
// an unimplemented operation must stop replay even if a parent CALL
// would otherwise catch the fault and publish a billable result.
func (s *vmExecutionState) TVMStakingEnabled(op tvm.OpCode, pc int) (bool, error) {
	switch op {
	case tvm.FREEZE, tvm.UNFREEZE, tvm.FREEZEEXPIRETIME:
		active, err := s.flag("ALLOW_TVM_FREEZE", false)
		if err != nil {
			return false, s.failInput("staking activation", err)
		}
		if active {
			return false, s.failInput(fmt.Sprintf("staking opcode 0x%02x pc=%d", byte(op), pc), tvm.ErrStakingOpDeferred)
		}
		return false, nil
	case tvm.VOTEWITNESS, tvm.WITHDRAWREWARD:
		return s.TVMVoteEnabled()
	default:
		active, err := s.TVMFreezeV2()
		if err != nil {
			return false, s.failInput("staking activation", err)
		}
		return active, nil
	}
}

func (s *vmExecutionState) TVMFreezeV2() (bool, error) {
	days, present, err := s.st.Properties.GetInt64([]byte("UNFREEZE_DELAY_DAYS"))
	if err != nil {
		return false, s.failInput("Stake 2.0 activation", err)
	}
	if !present && s.st.DB.IsCheckpointView() {
		return false, s.failInput("Stake 2.0 activation", errors.New("missing UNFREEZE_DELAY_DAYS"))
	}
	return days > 0, nil
}

// Combine the committed capsule with account changes in this transaction.
// Preserve read failures even if a contract catches the failed call.
func (s *vmExecutionState) TVMResourceBalance(addr []byte, res byte, query tvm.ResourceQuery) (int64, error) {
	var out int64
	err := s.withStagedStake2(func(st *state.State) error {
		a, err := st.Accounts.Get(addr)
		if errors.Is(err, db.ErrNotFound) && s.provider == nil {
			return nil
		}
		if err == nil && !bytes.Equal(a.GetAddress(), addr) {
			err = errors.New("mismatched account address")
		}
		if err != nil {
			return s.failInput("resource balance", err)
		}
		kind := core.ResourceCode(res)
		switch query {
		case tvm.UnfreezableBalanceV2:
			out = frozenV2Amount(a, kind)
		case tvm.TotalResource:
			out = eligibleStake(a, kind)
		case tvm.TotalDelegatedResource:
			v1 := a.GetDelegatedFrozenBalanceForBandwidth()
			if kind == core.ResourceCode_ENERGY {
				v1 = a.GetAccountResource().GetDelegatedFrozenBalanceForEnergy()
			}
			out = v1 + delegatedOutV2(a, kind)
		case tvm.TotalAcquiredResource:
			v1 := a.GetAcquiredDelegatedFrozenBalanceForBandwidth()
			if kind == core.ResourceCode_ENERGY {
				v1 = acquiredDelegatedEnergy(a)
			}
			out = v1 + acquiredDelegatedV2(a, kind)
		default:
			return s.failInput("resource balance", fmt.Errorf("unrecognized query %x", query))
		}
		return nil
	})
	return out, err
}

// TVMChainParameter implements precompile 0x0100000b (ChainParameterEnum).
func (s *vmExecutionState) TVMChainParameter(code int64) (int64, error) {
	var out int64
	err := s.withStagedStake2(func(st *state.State) error {
		var err error
		switch code {
		case 1:
			out, err = st.Properties.TotalNetLimit()
		case 2:
			out, err = st.Properties.TotalNetWeight()
		case 3:
			out, err = st.Properties.TotalEnergyCurrentLimit()
		case 4:
			out, err = st.Properties.TotalEnergyWeight()
		case 5:
			out, err = st.Properties.UnfreezeDelayDays()
		default:
			out = 0
		}
		if err != nil {
			return s.failInput("chain parameter", err)
		}
		return nil
	})
	return out, err
}

// TVMAvailableUnfreezeV2Size implements precompile 0x0100000c.
func (s *vmExecutionState) TVMAvailableUnfreezeV2Size(addr []byte) (int64, error) {
	var out int64
	err := s.withStagedStake2(func(st *state.State) error {
		a, err := st.Accounts.Get(addr)
		if errors.Is(err, db.ErrNotFound) && s.provider == nil {
			return nil
		}
		if err != nil {
			return s.failInput("available unfreeze v2 size", err)
		}
		now, err := st.Properties.LatestBlockHeaderTimestamp()
		if err != nil {
			return s.failInput("available unfreeze v2 size", err)
		}
		var count int64
		for _, u := range a.GetUnfrozenV2() {
			if u.GetUnfreezeExpireTime() > now {
				count++
			}
		}
		out = max(int64(0), unfreezeMaxTimes-count)
		return nil
	})
	return out, err
}

// TVMExpireUnfreezeBalanceV2 implements precompile 0x0100000e.
func (s *vmExecutionState) TVMExpireUnfreezeBalanceV2(addr []byte, timeMs int64) (int64, error) {
	var out int64
	err := s.withStagedStake2(func(st *state.State) error {
		a, err := st.Accounts.Get(addr)
		if errors.Is(err, db.ErrNotFound) && s.provider == nil {
			return nil
		}
		if err != nil {
			return s.failInput("expire unfreeze balance v2", err)
		}
		for _, u := range a.GetUnfrozenV2() {
			if u.GetUnfreezeExpireTime() <= timeMs {
				out += u.GetUnfreezeAmount()
			}
		}
		return nil
	})
	return out, err
}

// tvmAccountUsageAndRestore mirrors RepositoryImpl.getAccount{Net,Energy}UsageBalanceAndRestoreSeconds.
func tvmAccountUsageAndRestore(st *state.State, a *core.Account, kind core.ResourceCode) (usageBalance, restoreSec int64, err error) {
	now, err := st.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return 0, 0, err
	}
	m, err := meterAt(st, kind, now)
	if err != nil {
		return 0, 0, err
	}
	w := delegationWindow(a, kind)
	winSlots := resource.DecodedWindowSlots(w.RawSize, w.Optimized)
	if m.slot >= w.LastSlot+winSlots {
		return 0, 0, nil
	}
	restoreSlots := w.LastSlot + winSlots - m.slot
	recovered, err := m.policy.IncreaseUsage(w.Usage, 0, w.LastSlot, m.slot, winSlots)
	if err != nil {
		return 0, 0, err
	}
	bal, err := m.policy.UsageBalance(recovered, m.weight, m.limit)
	if err != nil {
		return 0, 0, err
	}
	return bal, restoreSlots * resource.BlockProducedIntervalMs / 1000, nil
}

// TVMDelegatableResource implements precompile 0x0100000f (FreezeV2Util.queryDelegatableResource).
func (s *vmExecutionState) TVMDelegatableResource(addr []byte, res byte) (int64, error) {
	var out int64
	err := s.withStagedStake2(func(st *state.State) error {
		a, err := st.Accounts.Get(addr)
		if errors.Is(err, db.ErrNotFound) && s.provider == nil {
			return nil
		}
		if err != nil {
			return s.failInput("delegatable resource", err)
		}
		kind := core.ResourceCode(res)
		if !validV2Resource(kind) {
			return nil
		}
		own := frozenV2Amount(a, kind)
		usageBal, _, err := tvmAccountUsageAndRestore(st, a, kind)
		if err != nil {
			return s.failInput("delegatable resource", err)
		}
		if usageBal <= 0 {
			out = own
			return nil
		}
		v2Usage := max(int64(0), usageBal-(eligibleStake(a, kind)-own))
		out = max(int64(0), own-v2Usage)
		return nil
	})
	return out, err
}

// TVMResourceV2 implements precompile 0x01000010 (FreezeV2Util.queryResourceV2).
func (s *vmExecutionState) TVMResourceV2(target, from []byte, res byte) (int64, error) {
	if bytes.Equal(from, target) {
		return s.TVMResourceBalance(from, res, tvm.UnfreezableBalanceV2)
	}
	var out int64
	err := s.withStagedStake2(func(st *state.State) error {
		kind := core.ResourceCode(res)
		if !validV2Resource(kind) {
			return nil
		}
		open, err := delegationRecord(st, from, target, false)
		if err != nil {
			return s.failInput("resource v2", err)
		}
		locked, err := delegationRecord(st, from, target, true)
		if err != nil {
			return s.failInput("resource v2", err)
		}
		if open != nil {
			out += drBalance(open, kind)
		}
		if locked != nil {
			out += drBalance(locked, kind)
		}
		return nil
	})
	return out, err
}

// TVMCheckUnDelegateResource implements precompile 0x01000011 (FreezeV2Util.checkUndelegateResource).
func (s *vmExecutionState) TVMCheckUnDelegateResource(target []byte, amount int64, res byte) (clean, used, restoreSec int64, err error) {
	if amount <= 0 {
		return 0, 0, 0, nil
	}
	err = s.withStagedStake2(func(st *state.State) error {
		a, err := st.Accounts.Get(target)
		if errors.Is(err, db.ErrNotFound) && s.provider == nil {
			return nil
		}
		if err != nil {
			return s.failInput("check undelegate resource", err)
		}
		kind := core.ResourceCode(res)
		if !validV2Resource(kind) {
			return nil
		}
		usageBal, rSec, err := tvmAccountUsageAndRestore(st, a, kind)
		if err != nil {
			return s.failInput("check undelegate resource", err)
		}
		limit := eligibleStake(a, kind)
		if amount > limit {
			amount = limit
		}
		if limit <= usageBal {
			clean, used, restoreSec = 0, amount, rSec
			return nil
		}
		clean = resource.TVMCheckUnDelegateClean(amount, limit, usageBal)
		used = amount - clean
		restoreSec = rSec
		return nil
	})
	return clean, used, restoreSec, err
}

// TVMResourceUsage implements precompile 0x01000012 (FreezeV2Util.queryFrozenBalanceUsage).
func (s *vmExecutionState) TVMResourceUsage(addr []byte, res byte) (usageBalance, restoreSec int64, err error) {
	err = s.withStagedStake2(func(st *state.State) error {
		a, err := st.Accounts.Get(addr)
		if errors.Is(err, db.ErrNotFound) && s.provider == nil {
			return nil
		}
		if err != nil {
			return s.failInput("resource usage", err)
		}
		kind := core.ResourceCode(res)
		if !validV2Resource(kind) {
			return nil
		}
		usageBalance, restoreSec, err = tvmAccountUsageAndRestore(st, a, kind)
		if err != nil {
			return s.failInput("resource usage", err)
		}
		return nil
	})
	return usageBalance, restoreSec, err
}

func (s *vmExecutionState) TVMVoteEnabled() (bool, error) {
	on, err := s.flag("ALLOW_TVM_VOTE", false)
	if err != nil {
		return false, s.failInput("vote activation", err)
	}
	return on, nil
}

// VoteRewardUtil.queryReward is a read of the calling contract, including
// allowance. Unlike the native withdrawal path it always uses Vi.
func (s *vmExecutionState) TVMRewardBalance(addr []byte) (int64, error) {
	if a := s.dirty[string(addr)]; a != nil && a.voting != nil {
		// The first vote or withdrawal already settled this cycle.
		return a.voting.allowance, nil
	}
	a, err := s.st.Accounts.Get(addr)
	if errors.Is(err, db.ErrNotFound) && s.provider == nil {
		return 0, nil
	}
	if err == nil && !bytes.Equal(a.GetAddress(), addr) {
		err = errors.New("mismatched reward account")
	}
	if err != nil {
		return 0, s.failInput("reward balance", err)
	}
	amount, err := rewardBalanceOf(s.st, addr, a, computeViReward)
	if err != nil {
		return 0, s.failInput("reward balance", err)
	}
	return amount, nil
}

// Native FreezeBalanceV2Processor debits the executing contract. Balance
// and stake are journaled together so a failed CALL cannot change weights.
func (s *vmExecutionState) TVMFreezeBalanceV2(addr []byte, amount int64, resource byte) (bool, error) {
	if amount < trxPrecision {
		return false, nil
	}
	active, err := s.flag("ALLOW_NEW_RESOURCE_MODEL", false)
	if err != nil {
		return false, s.failInput("FREEZEBALANCEV2", err)
	}
	if active {
		return false, s.failInput("FREEZEBALANCEV2", errors.New("new resource model unsupported"))
	}
	kind := core.ResourceCode(resource)
	if !validV2Resource(kind) {
		return false, nil
	}
	a := s.load(addr)
	if a.balanceErr != nil {
		return false, s.failInput("FREEZEBALANCEV2", a.balanceErr)
	}
	value := uint256.NewInt(uint64(amount))
	if a.balance.Lt(value) {
		return false, nil
	}
	owner, err := s.st.Accounts.Get(addr)
	if err != nil {
		return false, s.failInput("FREEZEBALANCEV2 owner", err)
	}
	principal := frozenV2Amount(owner, kind)
	delegated := delegatedOutV2(owner, kind)
	if !bytes.Equal(owner.GetAddress(), addr) || principal < 0 || delegated < 0 || math.MaxInt64-principal < delegated || math.MaxInt64-principal-delegated-a.frozenV2[kind] < amount {
		return false, s.failInput("FREEZEBALANCEV2", errors.New("invalid resource principal"))
	}
	s.SubBalance(addr, value)
	a.frozenV2[kind] += amount
	return true, nil
}

func (s *vmExecutionState) TVMTotalVotes(addr []byte) (int64, error) {
	a, err := s.voteAccount(addr)
	if err != nil || a == nil {
		return 0, err
	}
	power, err := s.votePower(a)
	return power / trxPrecision, err
}

// VoteWitnessProcessor and TotalVoteCount must see the same TRON power,
// including a successful FREEZEBALANCEV2 in an earlier frame of this tx.
func (s *vmExecutionState) votePower(a *core.Account) (int64, error) {
	power := tronPower(a)
	if pending := s.dirty[string(a.Address)]; pending != nil {
		power += pending.frozenV2[0] + pending.frozenV2[1]
	}
	v2, err := s.TVMFreezeV2()
	if err != nil || !v2 {
		return power, err
	}
	on, err := s.flag("ALLOW_NEW_RESOURCE_MODEL", false)
	if err != nil {
		return 0, s.failInput("TRON power", err)
	}
	if on {
		switch a.GetOldTronPower() {
		case -1:
			power = 0
		case 0: // Until migration all normal stake remains eligible.
		default:
			power = a.GetOldTronPower()
		}
		power += a.GetTronPower().GetFrozenBalance() + frozenV2Amount(a, core.ResourceCode_TRON_POWER)
	}
	return power, nil
}
