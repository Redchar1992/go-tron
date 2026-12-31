package actuator

import (
	"bytes"

	"github.com/holiman/uint256"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// Each journal entry is immutable. Replay in instruction order, before
// flushing the final TVM balances, votes and account deletions.
type vmStakeOp func(*state.State) error

func (s *vmStateDB) stageResourceChange(owner, receiver *core.Account, dr *core.DelegatedResource, kind core.ResourceCode, delta int64) {
	s.stakeOps = append(s.stakeOps, func(st *state.State) error {
		if err := st.Accounts.Put(owner); err != nil {
			return err
		}
		if receiver != nil {
			if err := st.Accounts.Put(receiver); err != nil {
				return err
			}
		}
		if dr != nil {
			if err := st.Delegated.Put(dr); err != nil {
				return err
			}
		}
		if delta == 0 {
			return nil
		}
		return addResourceWeight(st.Properties, kind, delta)
	})
}

func buildStake2Contract(typ core.Transaction_Contract_ContractType, msg proto.Message) (*core.Transaction_Contract, error) {
	p, err := anypb.New(msg)
	if err != nil {
		return nil, err
	}
	return &core.Transaction_Contract{Type: typ, Parameter: p}, nil
}

func (s *vmStateDB) replayStagedStake() error {
	for _, apply := range s.stakeOps {
		if err := apply(s.st); err != nil {
			return err
		}
	}
	return nil
}

// withStagedStake runs fn against a view of s.st that reflects any prior
// staged TVM stake operations in this transaction without mutating s.st.
func (s *vmExecutionState) withStagedStake(fn func(*state.State) error) error {
	if len(s.stakeOps) == 0 {
		return fn(s.st)
	}
	s.st.DB.BuildSession()
	defer s.st.DB.Revoke()
	if err := s.replayStagedStake(); err != nil {
		return err
	}
	return fn(s.st)
}

// stageStake2Op validates and simulates a TVM Stake 2.0 operation inside a temporary
// revoking DB session that includes any prior staged stake operations in this tx.
// On validation failure it returns (false, 0, nil) matching java-tron TVM push(0) semantics.
func (s *vmExecutionState) stageStake2Op(owner []byte, contract *core.Transaction_Contract) (bool, int64, error) {
	if s.provider != nil {
		return false, 0, nil
	}
	act, ok := registry[contract.GetType()]
	if !ok {
		return false, 0, nil
	}
	s.st.DB.BuildSession()
	defer s.st.DB.Revoke()

	if err := s.replayStagedStake(); err != nil {
		return false, 0, err
	}

	acctBefore, err := s.st.Accounts.Get(owner)
	if err != nil {
		return false, 0, nil
	}
	balBefore := acctBefore.GetBalance()

	ctx := &Context{State: s.st, Contract: contract, fromVM: true}
	if err := act.Validate(ctx); err != nil {
		return false, 0, nil
	}
	if err := act.Execute(ctx); err != nil {
		return false, 0, nil
	}
	acctAfter, err := s.st.Accounts.Get(owner)
	if err != nil {
		return false, 0, err
	}
	balDelta := acctAfter.GetBalance() - balBefore
	if balDelta > 0 {
		s.AddBalance(owner, uint256.NewInt(uint64(balDelta)))
	}
	s.stakeOps = append(s.stakeOps, func(st *state.State) error {
		if err := act.Execute(&Context{State: st, Contract: contract, fromVM: true}); err != nil {
			return err
		}
		if balDelta == 0 {
			return nil
		}
		acct, err := st.Accounts.Get(owner)
		if err != nil {
			return err
		}
		acct.Balance -= balDelta
		return st.Accounts.Put(acct)
	})
	return true, balDelta, nil
}

func (s *vmExecutionState) TVMUnfreezeBalanceV2(owner []byte, amount int64, resource byte) (bool, int64, error) {
	kind := core.ResourceCode(resource)
	model, err := s.newResourceModel()
	if err != nil {
		return false, 0, err
	}
	if amount <= 0 || (!validV2Resource(kind) && !(model && kind == core.ResourceCode_TRON_POWER)) {
		return false, 0, nil
	}
	a, err := s.voteAccount(owner)
	if err != nil || a == nil || frozenV2Amount(a, kind) < amount {
		return false, 0, err
	}
	now, err := s.st.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return false, 0, s.failInput("UNFREEZEBALANCEV2", err)
	}
	days, err := s.st.Properties.UnfreezeDelayDays()
	if err != nil {
		return false, 0, s.failInput("UNFREEZEBALANCEV2", err)
	}
	if days <= 0 || unfreezingV2Count(a, now) >= unfreezeMaxTimes {
		return false, 0, nil
	}
	vote, err := s.TVMVoteEnabled()
	if err != nil {
		return false, 0, err
	}
	var v vmVoteState
	if vote {
		v, err = s.settleVotes(a)
		if err != nil {
			return false, 0, s.failInput("UNFREEZEBALANCEV2 rewards", err)
		}
	}
	if model {
		initializeOldTronPower(a)
	}
	before := a.Balance
	sweepMaturedUnfrozenV2(a, now)
	credit := a.Balance - before
	a.Balance = before
	a.UnfrozenV2 = append(a.UnfrozenV2, &core.Account_UnFreezeV2{Type: kind, UnfreezeAmount: amount, UnfreezeExpireTime: now + days*frozenPeriodMs})
	old := weightV2(a, kind)
	addFrozenV2(a, kind, -amount)
	if vote {
		if next, changed := votesAfterUnfreezeV2(a, kind, model); changed {
			if err := s.replaceVotes(a, &v, next); err != nil {
				return false, 0, err
			}
		}
	}
	if model {
		a.OldTronPower = -1
	}
	if vote {
		s.load(owner).voting = &v
	}
	if credit > 0 {
		s.AddBalance(owner, uint256.NewInt(uint64(credit)))
	}
	s.stageResourceChange(a, nil, nil, kind, weightV2(a, kind)-old)
	return true, credit, nil
}

func (s *vmExecutionState) TVMCancelAllUnfreezeV2(owner []byte) (bool, int64, error) {
	c, err := buildStake2Contract(core.Transaction_Contract_CancelAllUnfreezeV2Contract, &core.CancelAllUnfreezeV2Contract{
		OwnerAddress: bytes.Clone(owner),
	})
	if err != nil {
		return false, 0, err
	}
	return s.stageStake2Op(owner, c)
}

func (s *vmExecutionState) TVMWithdrawExpireUnfreeze(owner []byte) (int64, error) {
	c, err := buildStake2Contract(core.Transaction_Contract_WithdrawExpireUnfreezeContract, &core.WithdrawExpireUnfreezeContract{
		OwnerAddress: bytes.Clone(owner),
	})
	if err != nil {
		return 0, err
	}
	ok, delta, err := s.stageStake2Op(owner, c)
	if err != nil || !ok {
		return 0, err
	}
	return delta, nil
}

func (s *vmExecutionState) TVMDelegateResource(owner, receiver []byte, amount int64, resource byte) (bool, error) {
	c, err := buildStake2Contract(core.Transaction_Contract_DelegateResourceContract, &core.DelegateResourceContract{
		OwnerAddress:    bytes.Clone(owner),
		ReceiverAddress: bytes.Clone(receiver),
		Balance:         amount,
		Resource:        core.ResourceCode(resource),
		Lock:            false,
	})
	if err != nil {
		return false, err
	}
	ok, _, err := s.stageStake2Op(owner, c)
	return ok, err
}

func (s *vmExecutionState) TVMUnDelegateResource(owner, receiver []byte, amount int64, resource byte) (bool, error) {
	c, err := buildStake2Contract(core.Transaction_Contract_UnDelegateResourceContract, &core.UnDelegateResourceContract{
		OwnerAddress:    bytes.Clone(owner),
		ReceiverAddress: bytes.Clone(receiver),
		Balance:         amount,
		Resource:        core.ResourceCode(resource),
	})
	if err != nil {
		return false, err
	}
	ok, _, err := s.stageStake2Op(owner, c)
	return ok, err
}
