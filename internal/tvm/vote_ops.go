package tvm

import (
	"errors"
	"math"

	"github.com/holiman/uint256"
)

// MaxVoteNumber is the limit on input entries, before removing zeroes
// or merging duplicate witnesses.
const MaxVoteNumber = 30

type WitnessVote struct {
	Address []byte
	Count   int64
}

type voteSource interface {
	TVMVoteEnergyAdjustment() (bool, error)
	TVMVoteWitness(owner []byte, votes []WitnessVote) (bool, error)
	TVMWithdrawReward(owner []byte, nowMS int64) (int64, error)
}

// Program emits an internal transaction even on a native validation
// failure. Consume the same transaction-local nonce that CREATE observes.
func (in *interpreter) bumpStakingNonce(sc *scope) {
	state, owner := in.evm.state, sc.contract.Self
	state.SetNonce(owner, state.GetNonce(owner)+1)
}

// EnergyCost.getVoteWitnessCost2 includes the two dynamic array headers.
// Both ranges expand the same memory, so charge only to the higher end.
func gasVoteWitness(in *interpreter, sc *scope) (uint64, error) {
	var adjusted bool
	if src, ok := in.evm.state.(voteSource); ok {
		var err error
		adjusted, err = src.TVMVoteEnergyAdjustment()
		if err != nil {
			return 0, err
		}
	}
	var high uint64
	for _, i := range []int{0, 2} {
		var size uint256.Int
		size.Lsh(sc.stack.peek(i), 5)
		if adjusted {
			size.AddUint64(&size, wordSize)
		}
		end, err := memAccessSize(sc.stack.peek(i+1), &size)
		if err != nil {
			return 0, ErrMemoryOverflow
		}
		high = max(high, end)
	}
	cost, err := memExpandCost(sc.mem, high)
	if err != nil {
		return 0, err
	}
	return 30000 + cost, nil
}

var errVoteLength = errors.New("tvm: vote array header does not match argument")

func opVoteWitness(in *interpreter, sc *scope) error {
	if in.readOnly {
		return ErrStaticStateChange
	}
	src, ok := in.evm.state.(voteSource)
	if !ok {
		return ErrStakingOpDeferred
	}
	in.bumpStakingNonce(sc)
	pop := func() int {
		w, _ := sc.stack.pop()
		b := w.Bytes32()
		return intValueSafe(b[:])
	}
	amountLen, amountOffset := pop(), pop()
	witnessLen, witnessOffset := pop(), pop()
	// The old price could omit the header entirely (including a zero
	// length with an arbitrary offset). Bound actual reads independently.
	checkHeader := func(offset, length int) error {
		if offset > memLimit-wordSize {
			return ErrMemoryOverflow
		}
		if intValueSafe(sc.mem.get(uint64(offset), wordSize)) != length {
			return errVoteLength
		}
		return nil
	}
	if err := checkHeader(witnessOffset, witnessLen); err != nil {
		return err
	}
	if err := checkHeader(amountOffset, amountLen); err != nil {
		return err
	}
	if witnessLen != amountLen {
		return sc.stack.push(uint256.Int{})
	}
	// Program reads the full ranges before VoteWitnessProcessor validates
	// MAX_VOTE_NUMBER. Extend memory without allocating an unbounded list.
	if witnessLen > (memLimit-max(witnessOffset, amountOffset)-wordSize)/wordSize {
		return ErrMemoryOverflow
	}
	end := max(witnessOffset, amountOffset) + (witnessLen+1)*wordSize
	sc.mem.resize(uint64(end))
	if witnessLen > MaxVoteNumber {
		return sc.stack.push(uint256.Int{})
	}
	votes := make([]WitnessVote, witnessLen)
	for i := range votes {
		pos := (i + 1) * wordSize
		w := sc.mem.store[witnessOffset+pos : witnessOffset+pos+wordSize]
		var count uint256.Int
		count.SetBytes(sc.mem.store[amountOffset+pos : amountOffset+pos+wordSize])
		// Negative amounts and values outside signed long both fail the
		// native operation, leaving the caller free to handle a zero bit.
		if !count.IsUint64() || count.Uint64() > math.MaxInt64 {
			return sc.stack.push(uint256.Int{})
		}
		votes[i] = WitnessVote{Address: toTronAddress(w), Count: int64(count.Uint64())}
	}
	accepted, err := src.TVMVoteWitness(sc.contract.Self, votes)
	if err != nil {
		return err
	}
	if accepted {
		return sc.stack.push(*uint256.NewInt(1))
	}
	return sc.stack.push(uint256.Int{})
}

func opWithdrawReward(in *interpreter, sc *scope) error {
	if in.readOnly {
		return ErrStaticStateChange
	}
	src, ok := in.evm.state.(voteSource)
	if !ok {
		return ErrStakingOpDeferred
	}
	in.bumpStakingNonce(sc)
	value, err := src.TVMWithdrawReward(sc.contract.Self, in.block.Timestamp*1000)
	if err != nil {
		return err
	}
	return sc.stack.push(*uint256.NewInt(uint64(value)))
}
