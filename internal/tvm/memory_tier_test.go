package tvm

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/holiman/uint256"
)

// Independent VMs have no native proposal reader. Check the exact cost
// vector, including free accesses to already-expanded memory before the fork.
func TestMemoryTierTrace(t *testing.T) {
	code := []byte{0x60, 1, 0x60, 0, 0x52, 0x60, 42, 0x60, 31, 0x53, 0x60, 0, 0x51, 0x50, 0x60, 32, 0x60, 0, 0xf3}
	for _, tier := range []uint64{0, 1} {
		evm := NewEVM(NewMemStateDB(), BlockContext{}, VMConfig{LegacyMemCost: tier == 0})
		var costs []uint64
		evm.SetBaseEnergyTracer(func(_ int, pc int, op OpCode, base uint64) {
			if code[pc] != byte(op) {
				t.Fatalf("PC %d: %02x", pc, op)
			}
			costs = append(costs, base)
		})
		frame := &Contract{Self: addr(1), CodeAddr: addr(1), Caller: addr(2), Origin: addr(2), Value: new(uint256.Int), Code: code}
		r := evm.Execute(frame, nil, 100)
		want := []uint64{3, 3, 3 + tier, 3, 3, tier, 3, tier, 2, 3, 3, 0}
		t.Logf("tier=%d base=%v energy=%d return=%x", tier, costs, r.EnergyUsed, r.Return)
		if r.Err != nil || r.Reverted || !reflect.DeepEqual(costs, want) || r.EnergyUsed != 26+3*tier || !bytes.Equal(r.Return, append(make([]byte, 31), 42)) {
			t.Fatalf("bad trace: %+v", r)
		}
	}
}
