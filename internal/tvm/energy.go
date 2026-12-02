package tvm

import (
	"errors"
	"math/bits"
)

// ErrOutOfEnergy is returned when an operation's energy cost exceeds the remaining
// energy budget (java-tron OutOfEnergyException).
var ErrOutOfEnergy = errors.New("tvm: out of energy")

// energyMeter tracks energy consumption against a fixed limit, mirroring java-tron's
// Program energy accounting (spendEnergy / getEnergyLimitLeft). Energy is TRON's name
// for EVM gas; the per-opcode costs are the same schedule.
type energyMeter struct {
	limit  uint64
	used   uint64
	refund uint64 // accumulated SSTORE-clear refund, applied at the end of execution
}

func newEnergyMeter(limit uint64) *energyMeter { return &energyMeter{limit: limit} }

// spend charges cost energy, returning ErrOutOfEnergy if the budget is exceeded. The
// check is done before mutating `used`, so on failure the meter is left at the limit
// boundary and no partial charge leaks.
func (m *energyMeter) spend(cost uint64) error {
	if cost > m.limit-m.used {
		m.used = m.limit
		return ErrOutOfEnergy
	}
	m.used += cost
	return nil
}

// chargeOpcode runs before CALL/CREATE reserve the child budget. Thus only the
// opcode's intrinsic cost (including memory expansion and value surcharges) is
// scaled; forwarded energy, stipends, native precompile execution and the
// post-execution code deposit are not additional opcodes.
func (in *interpreter) chargeOpcode(base, factor uint64) error {
	if factor == 0 {
		return in.meter.spend(base)
	}
	if base > in.meter.remaining() {
		return ErrOutOfEnergy
	}
	hi, lo := bits.Mul64(base, factor)
	const precision = 10_000
	if hi >= precision { // quotient exceeds uint64
		return ErrOutOfEnergy
	}
	penalty, _ := bits.Div64(hi, lo, precision)
	if penalty > in.meter.remaining()-base {
		return ErrOutOfEnergy
	}
	if err := in.meter.spend(base + penalty); err != nil {
		return err
	}
	in.penalty += penalty
	return nil
}

func (in *interpreter) addUsage(addr string, value uint64) {
	if in.usage == nil {
		in.usage = make(map[string]uint64)
	}
	in.usage[addr] += value
}

func (in *interpreter) mergeUsage(child map[string]uint64) {
	for addr, value := range child {
		in.addUsage(addr, value)
	}
}

// remaining returns the energy left in the budget.
func (m *energyMeter) remaining() uint64 { return m.limit - m.used }

// restore returns n energy to the budget (used when a child call/create leaves energy
// unspent). Clamped so used never underflows.
func (m *energyMeter) restore(n uint64) {
	if n > m.used {
		m.used = 0
		return
	}
	m.used -= n
}

// addRefund accumulates refund energy (SSTORE clearing). Applied, capped, at the end.
func (m *energyMeter) addRefund(v uint64) { m.refund += v }
