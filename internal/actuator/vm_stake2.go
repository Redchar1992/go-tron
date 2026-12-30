package actuator

import (
	"bytes"
	"fmt"

	"github.com/holiman/uint256"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

type vmStake2Op struct {
	contract *core.Transaction_Contract
	owner    []byte
	balDelta int64 // spendable balance credit already applied to vmAccount during TVM execution
}

func buildStake2Contract(typ core.Transaction_Contract_ContractType, msg proto.Message) (*core.Transaction_Contract, error) {
	p, err := anypb.New(msg)
	if err != nil {
		return nil, err
	}
	return &core.Transaction_Contract{Type: typ, Parameter: p}, nil
}

func applyVMStake2Op(st *state.State, op vmStake2Op) error {
	act, ok := registry[op.contract.GetType()]
	if !ok {
		return fmt.Errorf("unknown stake2 contract type %v", op.contract.GetType())
	}
	ctx := &Context{State: st, Contract: op.contract, fromVM: true}
	if err := act.Execute(ctx); err != nil {
		return err
	}
	if op.balDelta != 0 {
		acct, err := st.Accounts.Get(op.owner)
		if err != nil {
			return err
		}
		acct.Balance -= op.balDelta
		if err := st.Accounts.Put(acct); err != nil {
			return err
		}
	}
	return nil
}

func (s *vmExecutionState) hasPendingStake2() bool {
	if len(s.stake2Ops) > 0 {
		return true
	}
	for _, a := range s.dirty {
		if a.frozenV2 != [2]int64{} {
			return true
		}
	}
	return false
}

// replayStagedStake2 replays pending TVM frozenV2 and stake2Ops into the
// caller's open scratch revoking session.
func (s *vmExecutionState) replayStagedStake2() error {
	for k, a := range s.dirty {
		if a.frozenV2 == [2]int64{} {
			continue
		}
		addr := []byte(k)
		acct, err := s.st.Accounts.Get(addr)
		if err != nil {
			continue
		}
		for i, amt := range a.frozenV2 {
			if amt == 0 {
				continue
			}
			kind := core.ResourceCode(i)
			old := weightV2(acct, kind)
			addFrozenV2(acct, kind, amt)
			if err := addResourceWeight(s.st.Properties, kind, weightV2(acct, kind)-old); err != nil {
				return err
			}
		}
		if err := s.st.Accounts.Put(acct); err != nil {
			return err
		}
	}
	for _, prev := range s.stake2Ops {
		if err := applyVMStake2Op(s.st, prev); err != nil {
			return err
		}
	}
	return nil
}

// withStagedStake2 runs fn against a view of s.st that reflects any prior
// staged TVM frozenV2 / stake2Ops in this transaction without mutating s.st.
func (s *vmExecutionState) withStagedStake2(fn func(*state.State) error) error {
	if !s.hasPendingStake2() {
		return fn(s.st)
	}
	s.st.DB.BuildSession()
	defer s.st.DB.Revoke()
	if err := s.replayStagedStake2(); err != nil {
		return err
	}
	return fn(s.st)
}

// stageStake2Op validates and simulates a TVM Stake 2.0 operation inside a temporary
// revoking DB session that includes any prior staged frozenV2 / stake2Ops in this tx.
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

	if err := s.replayStagedStake2(); err != nil {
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
	s.stake2Ops = append(s.stake2Ops, vmStake2Op{
		contract: contract,
		owner:    bytes.Clone(owner),
		balDelta: balDelta,
	})
	return true, balDelta, nil
}

func (s *vmExecutionState) TVMUnfreezeBalanceV2(owner []byte, amount int64, resource byte) (bool, error) {
	c, err := buildStake2Contract(core.Transaction_Contract_UnfreezeBalanceV2Contract, &core.UnfreezeBalanceV2Contract{
		OwnerAddress:    bytes.Clone(owner),
		UnfreezeBalance: amount,
		Resource:        core.ResourceCode(resource),
	})
	if err != nil {
		return false, err
	}
	ok, _, err := s.stageStake2Op(owner, c)
	return ok, err
}

func (s *vmExecutionState) TVMCancelAllUnfreezeV2(owner []byte) (bool, error) {
	c, err := buildStake2Contract(core.Transaction_Contract_CancelAllUnfreezeV2Contract, &core.CancelAllUnfreezeV2Contract{
		OwnerAddress: bytes.Clone(owner),
	})
	if err != nil {
		return false, err
	}
	ok, _, err := s.stageStake2Op(owner, c)
	return ok, err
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
