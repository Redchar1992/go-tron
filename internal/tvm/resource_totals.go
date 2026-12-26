package tvm

import (
	"encoding/binary"

	"github.com/holiman/uint256"
)

// ResourceQuery is the low byte of a Stake 2.0 account query address.
type ResourceQuery byte

const (
	UnfreezableBalanceV2   ResourceQuery = 0x0d
	TotalResource          ResourceQuery = 0x13
	TotalDelegatedResource ResourceQuery = 0x14
	TotalAcquiredResource  ResourceQuery = 0x15
)

// These Stake 2.0 queries are read-only even in STATICCALL. Their
// activation depends on UNFREEZE_DELAY_DAYS in the executing ledger.
type resourceSource interface {
	TVMFreezeV2() (bool, error)
	TVMResourceBalance(addr []byte, resource byte, query ResourceQuery) (int64, error)
}

type resourceTotal struct {
	source resourceSource
	kind   ResourceQuery
}

type rewardSource interface {
	TVMVoteEnabled() (bool, error)
	TVMRewardBalance(addr []byte) (int64, error)
	TVMTotalVotes(addr []byte) (int64, error)
	TVMVotes(addr, witness []byte) (int64, error)
	TVMWitnessVotes(addr []byte) (int64, bool, error)
}

type voteQuery struct {
	source   rewardSource
	selector byte
}

func (p voteQuery) RequiredEnergy([]byte) uint64 {
	if p.selector == 0x07 {
		return 500
	}
	return 20
}

func (p voteQuery) Run(input []byte) ([]byte, error) {
	out := make([]byte, wordSize)
	width := wordSize
	if p.selector == 0x07 {
		width *= 2
	}
	if len(input) != width {
		return out, nil
	}
	addr := toTronAddress(input[:wordSize])
	var value int64
	var err error
	switch p.selector {
	case 0x06: // isSrCandidate
		var exists bool
		_, exists, err = p.source.TVMWitnessVotes(addr)
		if exists {
			value = 1
		}
	case 0x07: // voteCount
		value, err = p.source.TVMVotes(addr, toTronAddress(input[wordSize:]))
	case 0x08: // usedVoteCount
		value, err = p.source.TVMVotes(addr, nil)
	case 0x09: // receivedVoteCount, as of the last tally
		value, _, err = p.source.TVMWitnessVotes(addr)
	case 0x0a: // totalVoteCount
		value, err = p.source.TVMTotalVotes(addr)
	}
	if err != nil {
		return nil, err
	}
	binary.BigEndian.PutUint64(out[24:], uint64(value))
	return out, nil
}

type rewardBalance struct {
	source rewardSource
	caller []byte
}

func (rewardBalance) RequiredEnergy([]byte) uint64 { return 500 }
func (p rewardBalance) Run([]byte) ([]byte, error) {
	v, err := p.source.TVMRewardBalance(p.caller)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 32)
	binary.BigEndian.PutUint64(out[24:], uint64(v))
	return out, nil
}

func lookupResourcePrecompile(state StateDB, to, caller []byte) (Precompile, error) {
	if len(to) != 21 {
		return nil, nil
	}
	if to[20] >= 5 && to[20] <= 0x0a && string(to) == string(precompileAddr(0x1000000+uint64(to[20]))) {
		s, ok := state.(rewardSource)
		if !ok {
			return nil, nil
		}
		on, err := s.TVMVoteEnabled()
		if err != nil || !on {
			return nil, err
		}
		if to[20] != 5 {
			return voteQuery{source: s, selector: to[20]}, nil
		}
		return rewardBalance{source: s, caller: caller}, nil
	}
	q := ResourceQuery(to[20])
	switch q {
	case UnfreezableBalanceV2, TotalResource, TotalDelegatedResource, TotalAcquiredResource:
	default:
		return nil, nil
	}
	if string(to) != string(precompileAddr(0x1000000+uint64(q))) {
		return nil, nil
	}
	s, ok := state.(resourceSource)
	if !ok {
		return nil, nil
	}
	active, err := s.TVMFreezeV2()
	if err != nil || !active {
		return nil, err
	}
	return resourceTotal{source: s, kind: q}, nil
}

func (resourceTotal) RequiredEnergy([]byte) uint64 { return 50 }
func (p resourceTotal) Run(input []byte) ([]byte, error) {
	out := make([]byte, 32)
	if len(input) != 64 {
		return out, nil
	}
	var addr, kind uint256.Int
	addr.SetBytes(input[:32])
	kind.SetBytes(input[32:])
	if !kind.IsUint64() || kind.Uint64() > 2 || (kind.Uint64() == 2 && p.kind != UnfreezableBalanceV2) {
		return out, nil
	}
	value, err := p.source.TVMResourceBalance(wordToAddr(&addr), byte(kind.Uint64()), p.kind)
	if err != nil {
		return nil, err
	}
	binary.BigEndian.PutUint64(out[24:], uint64(value))
	return out, nil
}
