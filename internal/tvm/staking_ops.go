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
// Votes, reward withdrawals and FREEZEBALANCEV2 use the revocable ledger.
// Other unsupported operations retain their individual proposal gates.
//
// ErrStakingOpDeferred is returned by the staking/vote opcodes while their state machine is
// unimplemented. It only arises if a gate is explicitly enabled (never on the default path).
var ErrStakingOpDeferred = errors.New(
	"tvm: staking/vote opcode not implemented (needs the Stake2.0 resource + reward + vote state machine)")

// opStakingDeferred rejects unsupported operations in standalone VM worlds.
func opStakingDeferred(*interpreter, *scope) error { return ErrStakingOpDeferred }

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
	in.bumpStakingNonce(sc)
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
	TVMUnfreezeBalanceV2(owner []byte, amount int64, resource byte) (bool, error)
	TVMCancelAllUnfreezeV2(owner []byte) (bool, error)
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
	in.bumpStakingNonce(sc)
	kind, _ := sc.stack.pop()
	amount, _ := sc.stack.pop()
	if !kind.IsUint64() || kind.Uint64() > 2 || !amount.IsUint64() || amount.Uint64() > math.MaxInt64 {
		return sc.stack.push(uint256.Int{})
	}
	accepted, err := s.TVMUnfreezeBalanceV2(sc.contract.Self, int64(amount.Uint64()), byte(kind.Uint64()))
	if err != nil {
		return err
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
	in.bumpStakingNonce(sc)
	accepted, err := s.TVMCancelAllUnfreezeV2(sc.contract.Self)
	if err != nil {
		return err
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
	in.bumpStakingNonce(sc)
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
	in.bumpStakingNonce(sc)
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
	in.bumpStakingNonce(sc)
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
