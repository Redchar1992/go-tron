package tvm

import (
	"errors"
	"math"

	"github.com/holiman/uint256"
)

// TRON's Stake1.0 / voting / Stake2.0 TVM opcodes (0xd5..0xdf) let a contract manage its own
// staked resources and votes on-chain:
//
//   - allowTvmFreeze  (#52, min VERSION_4_2): FREEZE, UNFREEZE, FREEZEEXPIRETIME
//   - allowTvmVote    (#59, min VERSION_4_3): VOTEWITNESS, WITHDRAWREWARD
//   - allowTvmFreezeV2 (Stake2.0, = supportUnfreezeDelay): FREEZEBALANCEV2, UNFREEZEBALANCEV2,
//     CANCELALLUNFREEZEV2, WITHDRAWEXPIREUNFREEZE, DELEGATERESOURCE, UNDELEGATERESOURCE
//
// Standalone worlds may lack the native stake/vote ledger.
var ErrStakingOpDeferred = errors.New("tvm: staking/vote ledger unavailable")

type stake1Source interface {
	TVMVoteEnabled() (bool, error)
	TVMFreezeV2() (bool, error)
	TVMFreezeBalance(owner, receiver []byte, amount int64, kind byte) (bool, error)
	TVMUnfreezeBalance(owner, receiver []byte, kind byte) (bool, error)
	TVMFreezeExpireTime(owner, receiver []byte, kind byte) (int64, error)
}

func gasFreeze(in *interpreter, sc *scope) (uint64, error) {
	if !in.evm.state.Exist(wordToAddr(sc.stack.peek(2))) {
		return 45000, nil
	}
	return 20000, nil
}

func stake1Ledger(in *interpreter) (stake1Source, error) {
	s, ok := in.evm.state.(stake1Source)
	if !ok {
		return nil, ErrStakingOpDeferred
	}
	if in.readOnly {
		vote, err := s.TVMVoteEnabled()
		if err != nil {
			return nil, err
		}
		if vote {
			return nil, ErrStaticStateChange
		}
	}
	return s, nil
}

func opFreeze(in *interpreter, sc *scope) error {
	s, err := stake1Ledger(in)
	if err != nil {
		return err
	}
	kind, _ := sc.stack.pop()
	amount, _ := sc.stack.pop()
	receiver, _ := sc.stack.pop()
	v2, err := s.TVMFreezeV2()
	if err != nil {
		return err
	}
	if v2 {
		return sc.stack.push(uint256.Int{})
	}
	in.evm.internalNonce++
	if uint32(kind.Uint64()) > 1 || !amount.IsUint64() || amount.Uint64() > math.MaxInt64 {
		return sc.stack.push(uint256.Int{})
	}
	ok, err := s.TVMFreezeBalance(sc.contract.Self, wordToAddr(&receiver), int64(amount.Uint64()), byte(kind.Uint64()))
	if err != nil {
		return err
	}
	if ok {
		return sc.stack.push(*uint256.NewInt(1))
	}
	return sc.stack.push(uint256.Int{})
}

func opUnfreeze(in *interpreter, sc *scope) error {
	s, err := stake1Ledger(in)
	if err != nil {
		return err
	}
	kind, _ := sc.stack.pop()
	receiver, _ := sc.stack.pop()
	in.evm.internalNonce++
	if uint32(kind.Uint64()) > 1 {
		return sc.stack.push(uint256.Int{})
	}
	ok, err := s.TVMUnfreezeBalance(sc.contract.Self, wordToAddr(&receiver), byte(kind.Uint64()))
	if err != nil {
		return err
	}
	if ok {
		return sc.stack.push(*uint256.NewInt(1))
	}
	return sc.stack.push(uint256.Int{})
}

func opFreezeExpireTime(in *interpreter, sc *scope) error {
	s, ok := in.evm.state.(stake1Source)
	if !ok {
		return ErrStakingOpDeferred
	}
	kind, _ := sc.stack.pop()
	receiver, _ := sc.stack.pop()
	if uint32(kind.Uint64()) > 1 {
		return sc.stack.push(uint256.Int{})
	}
	ms, err := s.TVMFreezeExpireTime(sc.contract.Self, wordToAddr(&receiver), byte(kind.Uint64()))
	if err != nil {
		return err
	}
	return sc.stack.push(*uint256.NewInt(uint64(ms / 1000)))
}

type freezeV2Source interface {
	TVMFreezeBalanceV2(owner []byte, amount int64, resource byte) (bool, error)
}

func opFreezeBalanceV2(in *interpreter, sc *scope) error {
	if in.readOnly {
		return ErrStaticStateChange
	}
	s, ok := in.evm.state.(freezeV2Source)
	if !ok {
		return ErrStakingOpDeferred
	}
	in.evm.internalNonce++
	kind, _ := sc.stack.pop()
	amount, _ := sc.stack.pop()
	if !kind.IsUint64() || kind.Uint64() > 2 || !amount.IsUint64() || amount.Uint64() > math.MaxInt64 {
		return sc.stack.push(uint256.Int{})
	}
	accepted, err := s.TVMFreezeBalanceV2(sc.contract.Self, int64(amount.Uint64()), byte(kind.Uint64()))
	if err != nil {
		return err
	}
	if accepted {
		return sc.stack.push(*uint256.NewInt(1))
	}
	return sc.stack.push(uint256.Int{})
}

type stake2OpsSource interface {
	TVMUnfreezeBalanceV2(owner []byte, amount int64, resource byte) (bool, int64, error)
	TVMCancelAllUnfreezeV2(owner []byte) (bool, int64, error)
	TVMWithdrawExpireUnfreeze(owner []byte) (int64, error)
	TVMDelegateResource(owner, receiver []byte, amount int64, resource byte) (bool, error)
	TVMUnDelegateResource(owner, receiver []byte, amount int64, resource byte) (bool, error)
}

func opUnfreezeBalanceV2(in *interpreter, sc *scope) error {
	if in.readOnly {
		return ErrStaticStateChange
	}
	s, ok := in.evm.state.(stake2OpsSource)
	if !ok {
		return ErrStakingOpDeferred
	}
	in.evm.internalNonce++
	kind, _ := sc.stack.pop()
	amount, _ := sc.stack.pop()
	if !kind.IsUint64() || kind.Uint64() > 2 || !amount.IsUint64() || amount.Uint64() > math.MaxInt64 {
		return sc.stack.push(uint256.Int{})
	}
	accepted, withdrawn, err := s.TVMUnfreezeBalanceV2(sc.contract.Self, int64(amount.Uint64()), byte(kind.Uint64()))
	if err != nil {
		return err
	}
	if accepted && withdrawn > 0 {
		in.evm.internalNonce++
	}
	if accepted {
		return sc.stack.push(*uint256.NewInt(1))
	}
	return sc.stack.push(uint256.Int{})
}

func opCancelAllUnfreezeV2(in *interpreter, sc *scope) error {
	if in.readOnly {
		return ErrStaticStateChange
	}
	s, ok := in.evm.state.(stake2OpsSource)
	if !ok {
		return ErrStakingOpDeferred
	}
	in.evm.internalNonce++
	accepted, withdrawn, err := s.TVMCancelAllUnfreezeV2(sc.contract.Self)
	if err != nil {
		return err
	}
	if accepted && withdrawn > 0 {
		in.evm.internalNonce++
	}
	if accepted {
		return sc.stack.push(*uint256.NewInt(1))
	}
	return sc.stack.push(uint256.Int{})
}

func opWithdrawExpireUnfreeze(in *interpreter, sc *scope) error {
	if in.readOnly {
		return ErrStaticStateChange
	}
	s, ok := in.evm.state.(stake2OpsSource)
	if !ok {
		return ErrStakingOpDeferred
	}
	in.evm.internalNonce++
	withdrawn, err := s.TVMWithdrawExpireUnfreeze(sc.contract.Self)
	if err != nil {
		return err
	}
	if withdrawn <= 0 {
		return sc.stack.push(uint256.Int{})
	}
	return sc.stack.push(*uint256.NewInt(uint64(withdrawn)))
}

func opDelegateResource(in *interpreter, sc *scope) error {
	if in.readOnly {
		return ErrStaticStateChange
	}
	s, ok := in.evm.state.(stake2OpsSource)
	if !ok {
		return ErrStakingOpDeferred
	}
	in.evm.internalNonce++
	kind, _ := sc.stack.pop()
	amount, _ := sc.stack.pop()
	recvWord, _ := sc.stack.pop()
	if !kind.IsUint64() || kind.Uint64() > 2 || !amount.IsUint64() || amount.Uint64() > math.MaxInt64 {
		return sc.stack.push(uint256.Int{})
	}
	accepted, err := s.TVMDelegateResource(sc.contract.Self, wordToAddr(&recvWord), int64(amount.Uint64()), byte(kind.Uint64()))
	if err != nil {
		return err
	}
	if accepted {
		return sc.stack.push(*uint256.NewInt(1))
	}
	return sc.stack.push(uint256.Int{})
}

func opUnDelegateResource(in *interpreter, sc *scope) error {
	if in.readOnly {
		return ErrStaticStateChange
	}
	s, ok := in.evm.state.(stake2OpsSource)
	if !ok {
		return ErrStakingOpDeferred
	}
	in.evm.internalNonce++
	kind, _ := sc.stack.pop()
	amount, _ := sc.stack.pop()
	recvWord, _ := sc.stack.pop()
	if !kind.IsUint64() || kind.Uint64() > 2 || !amount.IsUint64() || amount.Uint64() > math.MaxInt64 {
		return sc.stack.push(uint256.Int{})
	}
	accepted, err := s.TVMUnDelegateResource(sc.contract.Self, wordToAddr(&recvWord), int64(amount.Uint64()), byte(kind.Uint64()))
	if err != nil {
		return err
	}
	if accepted {
		return sc.stack.push(*uint256.NewInt(1))
	}
	return sc.stack.push(uint256.Int{})
}
