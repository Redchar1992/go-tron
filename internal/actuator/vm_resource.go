package actuator

import (
	"bytes"
	"errors"
	"fmt"
	"math"

	"github.com/holiman/uint256"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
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
func (s *vmExecutionState) TVMResourceBalance(addr []byte, resource byte, query tvm.ResourceQuery) (int64, error) {
	a, err := s.st.Accounts.Get(addr)
	if errors.Is(err, db.ErrNotFound) && s.provider == nil {
		return 0, nil
	}
	if err == nil && !bytes.Equal(a.GetAddress(), addr) {
		err = errors.New("mismatched account address")
	}
	if err != nil {
		return 0, s.failInput("resource balance", err)
	}
	kind := core.ResourceCode(resource)
	if pending := s.dirty[string(addr)]; pending != nil && validV2Resource(kind) && pending.frozenV2[kind] != 0 {
		// AccountStore returns a detached capsule. Expose writes from earlier
		// successful frames to queries without publishing to the block session.
		addFrozenV2(a, kind, pending.frozenV2[kind])
	}
	switch query {
	case tvm.UnfreezableBalanceV2:
		return frozenV2Amount(a, kind), nil
	case tvm.TotalResource:
		return eligibleStake(a, kind), nil
	case tvm.TotalDelegatedResource:
		v1 := a.GetDelegatedFrozenBalanceForBandwidth()
		if kind == core.ResourceCode_ENERGY {
			v1 = a.GetAccountResource().GetDelegatedFrozenBalanceForEnergy()
		}
		return v1 + delegatedOutV2(a, kind), nil
	case tvm.TotalAcquiredResource:
		v1 := a.GetAcquiredDelegatedFrozenBalanceForBandwidth()
		if kind == core.ResourceCode_ENERGY {
			v1 = acquiredDelegatedEnergy(a)
		}
		return v1 + acquiredDelegatedV2(a, kind), nil
	}
	return 0, s.failInput("resource balance", fmt.Errorf("unrecognized query %x", query))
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
