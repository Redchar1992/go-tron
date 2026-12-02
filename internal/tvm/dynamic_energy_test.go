package tvm

import (
	"errors"
	"testing"

	"github.com/holiman/uint256"
)

// Expected values below come from java-tron VM.play, EnergyCost#getCallCost
// and ProgramResult.merge, not from the Go meter.
func dynamicRun(s *MemStateDB, self, code []byte, limit uint64, factor func([]byte) uint64) *Result {
	e := NewEVM(s, BlockContext{}, VMConfig{})
	e.SetEnergyFactor(factor)
	return e.Execute(&Contract{Self: self, Caller: addr(9), Origin: addr(9), Value: new(uint256.Int), Code: code}, nil, limit)
}

func TestDynamicEnergyOpcodeRoundingAndBudget(t *testing.T) {
	self := addr(1)
	code := []byte{0x60, 0, 0x60, 0, 0x01, 0} // three 3-energy instructions
	for _, v := range []struct {
		factor, budget, total, penalty uint64
		fault                          bool
	}{
		{0, 9, 9, 0, false}, {3332, 9, 9, 0, false}, {3333, 9, 9, 0, false}, {3334, 12, 12, 3, false},
		{5000, 11, 11, 2, true}, {5000, 12, 12, 3, false}, {5000, 13, 12, 3, false},
	} {
		r := dynamicRun(NewMemStateDB(), self, code, v.budget, func([]byte) uint64 { return v.factor })
		if r.EnergyUsed != v.total || r.EnergyPenalty != v.penalty || errors.Is(r.Err, ErrOutOfEnergy) != v.fault {
			t.Fatalf("%+v: %+v", v, r)
		}
		if v.fault && len(r.ContractUsage) != 0 || !v.fault && r.ContractUsage[string(self)] != 9 {
			t.Fatalf("incorrect committed usage: %+v", r)
		}
	}
	r := dynamicRun(NewMemStateDB(), self, code, 9, nil)
	if r.Err != nil || r.EnergyUsed != 9 || r.EnergyPenalty != 0 || len(r.ContractUsage) != 0 {
		t.Fatalf("disabled model: %+v", r)
	}
}

func TestDynamicEnergyCallContextAndRollback(t *testing.T) {
	self, to := addr(1), addr(2)
	factors := map[string]uint64{string(self): 5000, string(to): 20000}
	for _, v := range []struct {
		name                                    string
		op                                      byte
		child                                   []byte
		total, penalty, parentUsage, childUsage uint64
	}{
		// 6 pushes + 40 base CALL = 58; per-op penalty 6*1 + 20 = 26.
		{"static", 0xfa, []byte{0x60, 0, 0x60, 0, 0x01, 0}, 111, 44, 58, 9},
		{"delegate uses parent context", 0xf4, []byte{0x60, 0, 0x60, 0, 0x01, 0}, 96, 29, 67, 0},
		{"child REVERT keeps penalty not usage", 0xfa, []byte{0x60, 0, 0x60, 0, 0xfd}, 102, 38, 58, 0},
		// Child budget=100: its successfully spent PUSH1 penalty survives INVALID;
		// the unspent remainder is exceptional burn, not a second penalty.
		{"child fault", 0xfa, []byte{0x60, 0, 0xfe}, 184, 32, 58, 0},
	} {
		t.Run(v.name, func(t *testing.T) {
			s := NewMemStateDB()
			s.SetCode(to, v.child)
			code := cat(push1(0), push1(0), push1(0), push1(0), push20(to), push1(100), []byte{v.op, 0})
			r := dynamicRun(s, self, code, 1000, func(a []byte) uint64 { return factors[string(a)] })
			if r.Err != nil || r.EnergyUsed != v.total || r.EnergyPenalty != v.penalty || r.ContractUsage[string(self)] != v.parentUsage || r.ContractUsage[string(to)] != v.childUsage {
				t.Fatalf("result %+v", r)
			}
		})
	}
}

func TestDynamicEnergyParentRevertDiscardsSuccessfulChildUsage(t *testing.T) {
	self, to := addr(1), addr(2)
	s := NewMemStateDB()
	s.SetCode(to, []byte{0x60, 0, 0})
	code := cat(push1(0), push1(0), push1(0), push1(0), push20(to), push1(100), []byte{0xfa}, push1(0), push1(0), []byte{0xfd})
	r := dynamicRun(s, self, code, 1000, func([]byte) uint64 { return 10000 })
	if !r.Reverted || r.EnergyUsed != 134 || r.EnergyPenalty != 67 || len(r.ContractUsage) != 0 {
		t.Fatalf("top-level REVERT: %+v", r)
	}
}
