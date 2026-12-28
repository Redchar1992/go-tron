package tvm

import (
	"encoding/binary"
	"math"

	"github.com/holiman/uint256"
)

// ResourceQuery is the low byte of a Stake 2.0 account query address.
type ResourceQuery byte

const (
	GetChainParameter       ResourceQuery = 0x0b
	AvailableUnfreezeV2Size ResourceQuery = 0x0c
	UnfreezableBalanceV2    ResourceQuery = 0x0d
	ExpireUnfreezeBalanceV2 ResourceQuery = 0x0e
	DelegatableResource     ResourceQuery = 0x0f
	ResourceV2              ResourceQuery = 0x10
	CheckUnDelegateResource ResourceQuery = 0x11
	ResourceUsage           ResourceQuery = 0x12
	TotalResource           ResourceQuery = 0x13
	TotalDelegatedResource  ResourceQuery = 0x14
	TotalAcquiredResource   ResourceQuery = 0x15
)

// These Stake 2.0 queries are read-only even in STATICCALL. Their
// activation depends on UNFREEZE_DELAY_DAYS in the executing ledger.
type resourceSource interface {
	TVMFreezeV2() (bool, error)
	TVMResourceBalance(addr []byte, resource byte, query ResourceQuery) (int64, error)
}

// stake2PrecompileSource extends resourceSource with the remaining Stake 2.0
// read-only precompiles (0x0100000b..0x01000012) from java-tron PrecompiledContracts.
type stake2PrecompileSource interface {
	TVMFreezeV2() (bool, error)
	TVMChainParameter(code int64) (int64, error)
	TVMAvailableUnfreezeV2Size(addr []byte) (int64, error)
	TVMExpireUnfreezeBalanceV2(addr []byte, timeMs int64) (int64, error)
	TVMDelegatableResource(addr []byte, resource byte) (int64, error)
	TVMResourceV2(target, from []byte, resource byte) (int64, error)
	TVMCheckUnDelegateResource(target []byte, amount int64, resource byte) (clean, used, restoreSec int64, err error)
	TVMResourceUsage(addr []byte, resource byte) (usageBalance, restoreSec int64, err error)
}

type resourceTotal struct {
	source resourceSource
	kind   ResourceQuery
}

type stake2Query struct {
	source stake2PrecompileSource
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
	case GetChainParameter, AvailableUnfreezeV2Size, ExpireUnfreezeBalanceV2,
		DelegatableResource, ResourceV2, CheckUnDelegateResource, ResourceUsage:
		if string(to) != string(precompileAddr(0x1000000+uint64(q))) {
			return nil, nil
		}
		s, ok := state.(stake2PrecompileSource)
		if !ok {
			return nil, nil
		}
		active, err := s.TVMFreezeV2()
		if err != nil || !active {
			return nil, err
		}
		return stake2Query{source: s, kind: q}, nil
	default:
		return nil, nil
	}
}

func wordLongSafe(word []byte) int64 {
	var v uint256.Int
	v.SetBytes(word)
	if !v.IsUint64() || v.Uint64() > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v.Uint64())
}

func encodeWordInt64(v int64) []byte {
	out := make([]byte, wordSize)
	binary.BigEndian.PutUint64(out[24:], uint64(v))
	return out
}

func (stake2Query) RequiredEnergy([]byte) uint64 { return 50 }

func (p stake2Query) Run(input []byte) ([]byte, error) {
	switch p.kind {
	case GetChainParameter:
		if len(input) != wordSize {
			return make([]byte, wordSize), nil
		}
		v, err := p.source.TVMChainParameter(wordLongSafe(input[:wordSize]))
		if err != nil {
			return nil, err
		}
		return encodeWordInt64(v), nil

	case AvailableUnfreezeV2Size:
		if len(input) != wordSize {
			return make([]byte, wordSize), nil
		}
		v, err := p.source.TVMAvailableUnfreezeV2Size(toTronAddress(input[:wordSize]))
		if err != nil {
			return nil, err
		}
		return encodeWordInt64(v), nil

	case ExpireUnfreezeBalanceV2:
		if len(input) != 2*wordSize {
			return make([]byte, wordSize), nil
		}
		timeSec := wordLongSafe(input[wordSize : 2*wordSize])
		if timeSec < 0 {
			return make([]byte, wordSize), nil
		}
		var timeMs int64
		if timeSec >= math.MaxInt64/1000 {
			timeMs = math.MaxInt64
		} else {
			timeMs = timeSec * 1000
		}
		v, err := p.source.TVMExpireUnfreezeBalanceV2(toTronAddress(input[:wordSize]), timeMs)
		if err != nil {
			return nil, err
		}
		return encodeWordInt64(v), nil

	case DelegatableResource:
		if len(input) != 2*wordSize {
			return make([]byte, wordSize), nil
		}
		typ := wordLongSafe(input[wordSize : 2*wordSize])
		if typ != 0 && typ != 1 {
			return make([]byte, wordSize), nil
		}
		v, err := p.source.TVMDelegatableResource(toTronAddress(input[:wordSize]), byte(typ))
		if err != nil {
			return nil, err
		}
		return encodeWordInt64(v), nil

	case ResourceV2:
		if len(input) != 3*wordSize {
			return make([]byte, wordSize), nil
		}
		typ := wordLongSafe(input[2*wordSize : 3*wordSize])
		if typ < 0 || typ > 2 {
			return make([]byte, wordSize), nil
		}
		v, err := p.source.TVMResourceV2(
			toTronAddress(input[:wordSize]),
			toTronAddress(input[wordSize:2*wordSize]),
			byte(typ),
		)
		if err != nil {
			return nil, err
		}
		return encodeWordInt64(v), nil

	case CheckUnDelegateResource:
		out := make([]byte, 3*wordSize)
		if len(input) != 3*wordSize {
			return out, nil
		}
		amount := wordLongSafe(input[wordSize : 2*wordSize])
		typ := wordLongSafe(input[2*wordSize : 3*wordSize])
		if amount <= 0 || (typ != 0 && typ != 1) {
			return out, nil
		}
		clean, used, restoreSec, err := p.source.TVMCheckUnDelegateResource(
			toTronAddress(input[:wordSize]), amount, byte(typ),
		)
		if err != nil {
			return nil, err
		}
		binary.BigEndian.PutUint64(out[24:32], uint64(clean))
		binary.BigEndian.PutUint64(out[56:64], uint64(used))
		binary.BigEndian.PutUint64(out[88:96], uint64(restoreSec))
		return out, nil

	case ResourceUsage:
		out := make([]byte, 2*wordSize)
		if len(input) != 2*wordSize {
			return out, nil
		}
		typ := wordLongSafe(input[wordSize : 2*wordSize])
		if typ != 0 && typ != 1 {
			return out, nil
		}
		usageBal, restoreSec, err := p.source.TVMResourceUsage(toTronAddress(input[:wordSize]), byte(typ))
		if err != nil {
			return nil, err
		}
		binary.BigEndian.PutUint64(out[24:32], uint64(usageBal))
		binary.BigEndian.PutUint64(out[56:64], uint64(restoreSec))
		return out, nil
	}
	return make([]byte, wordSize), nil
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
