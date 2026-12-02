package resource

import (
	"fmt"
	"math"
	"sort"
)

// DynamicEnergyParams are governance inputs at the current maintenance cycle,
// not defaults that can be inferred from the block version or receipt.
type DynamicEnergyParams struct {
	CurrentCycle   int64 `json:"currentCycle"`
	Threshold      int64 `json:"threshold"`
	IncreaseFactor int64 `json:"increaseFactor"`
	MaxFactor      int64 `json:"maxFactor"`
}

// ContractEnergyState is the content of java-tron's persisted ContractState.
type ContractEnergyState struct {
	EnergyUsage  int64 `json:"energyUsage"`
	EnergyFactor int64 `json:"energyFactor"`
	UpdateCycle  int64 `json:"updateCycle"`
}

const (
	factorPrecision     = 10_000
	maxContractFactor   = 100_000
	maxDynamicThreshold = 100_000_000_000_000_000 // java-tron ProposalUtil.LONG_VALUE
)

func (p DynamicEnergyParams) Validate() error {
	if p.CurrentCycle < 0 || p.Threshold < 0 || p.Threshold > maxDynamicThreshold || p.IncreaseFactor < 0 || p.IncreaseFactor > factorPrecision || p.MaxFactor < 0 || p.MaxFactor > maxContractFactor {
		return fmt.Errorf("resource: invalid dynamic energy parameters: %+v", p)
	}
	return nil
}

func (s ContractEnergyState) Validate() error {
	if s.EnergyUsage < 0 || s.UpdateCycle < 0 || s.EnergyFactor < 0 || s.EnergyFactor > maxContractFactor {
		return fmt.Errorf("resource: invalid contract energy state: %+v", s)
	}
	return nil
}

// Advance mirrors ContractStateCapsule.catchUpToCycle: at most one increase,
// followed by all elapsed decay periods in a SINGLE floating-point power (not
// repeated integer rounding). Usage resets on a change of cycle.
func (p DynamicEnergyParams) Advance(s ContractEnergyState) (ContractEnergyState, error) {
	if err := p.Validate(); err != nil {
		return s, err
	}
	if err := s.Validate(); err != nil {
		return s, err
	}
	if s.UpdateCycle == p.CurrentCycle {
		return s, nil
	}
	if s.UpdateCycle == 0 || s.UpdateCycle > p.CurrentCycle {
		return ContractEnergyState{UpdateCycle: p.CurrentCycle}, nil
	}
	cycle, factor := s.UpdateCycle, s.EnergyFactor
	if s.EnergyUsage > p.Threshold {
		cycle++
		up := 1 + float64(p.IncreaseFactor)/factorPrecision
		factor = min(p.MaxFactor, int64(float64(factor+factorPrecision)*up)-factorPrecision)
	}
	if n := p.CurrentCycle - cycle; n > 0 {
		down := 1 - float64(p.IncreaseFactor)/4/factorPrecision
		decayed, err := decay(factor, down, n)
		if err != nil {
			return s, err
		}
		factor = decayed
	}
	return ContractEnergyState{EnergyFactor: factor, UpdateCycle: p.CurrentCycle}, nil
}

// decay computes the integer result only when independent of JVM pow rounding.
// Go's math.Pow uses a different algorithm than java-tron's Math/StrictMath.
// Around a positive integer boundary even one ulp can change a consensus value.
func decay(factor int64, down float64, n int64) (int64, error) {
	toFactor := func(x float64) int64 { return max(0, int64(float64(factor+factorPrecision)*x)-factorPrecision) }
	switch {
	case factor == 0 || down == 1:
		return factor, nil
	case n == 1:
		return toFactor(down), nil
	case n == 2:
		return toFactor(down * down), nil // reference pow(x, 2)
	case n >= 100000:
		// For any nonzero allowed increase, down <= 1-1/40000.
		// 110000 * (1-1/40000)^100000 < 10000, even at the maximum factor.
		return 0, nil
	}
	// Outward-rounded interval exponentiation. The final two representable
	// neighbours also enclose either Java implementation's one-ulp pow error.
	type interval struct{ lo, hi float64 }
	mul := func(a, b interval) interval {
		return interval{math.Nextafter(a.lo*b.lo, 0), math.Nextafter(a.hi*b.hi, 1)}
	}
	r, x := interval{1, 1}, interval{down, down}
	for k := n; k > 0; k >>= 1 {
		if k&1 != 0 {
			r = mul(r, x)
		}
		x = mul(x, x)
	}
	lo := toFactor(math.Nextafter(math.Nextafter(r.lo, 0), 0))
	hi := toFactor(math.Nextafter(math.Nextafter(r.hi, 1), 1))
	if lo != hi {
		return 0, fmt.Errorf("resource: ambiguous JVM dynamic energy decay (factor=%d, down=%.17g, cycles=%d); require reference rounding", factor, down, n)
	}
	return lo, nil
}

// CycleMeter is transaction-local. Factor lookups are immutable within a cycle;
// only contexts surviving TVM rollback appear in the usage passed to Commit.
// A storage error is never turned into an OUT_OF_ENERGY or a zero-factor receipt.
type CycleMeter struct {
	params DynamicEnergyParams
	load   func([]byte) (ContractEnergyState, error)
	states map[string]ContractEnergyState
	err    error
}

func NewCycleMeter(p DynamicEnergyParams, load func([]byte) (ContractEnergyState, error)) (*CycleMeter, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &CycleMeter{params: p, load: load, states: make(map[string]ContractEnergyState)}, nil
}

func (m *CycleMeter) Factor(addr []byte) uint64 {
	if m.err != nil {
		return 0
	}
	if s, ok := m.states[string(addr)]; ok {
		return uint64(s.EnergyFactor)
	}
	s, err := m.load(addr)
	if err == nil {
		s, err = m.params.Advance(s)
	}
	if err != nil {
		m.err = err
		return 0
	}
	m.states[string(addr)] = s
	return uint64(s.EnergyFactor)
}

func (m *CycleMeter) Commit(usage map[string]uint64, save func([]byte, ContractEnergyState) error) error {
	if m.err != nil {
		return m.err
	}
	keys := make([]string, 0, len(usage))
	for k := range usage {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		s, ok := m.states[key]
		if !ok || usage[key] > uint64(math.MaxInt64-s.EnergyUsage) {
			return fmt.Errorf("resource: invalid accumulated energy for %x", key)
		}
		s.EnergyUsage += int64(usage[key])
		if err := save([]byte(key), s); err != nil {
			return err
		}
	}
	return nil
}
