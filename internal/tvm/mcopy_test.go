package tvm

import (
	"errors"
	"slices"
	"testing"
)

// An isolated execution world, not a new version preset.
type mcopyWorld struct{ StateDB }

func (mcopyWorld) TVMMCopy(int) (bool, error) { return true, nil }

func TestMCopyTrace(t *testing.T) {
	// Copy one byte from the last byte inside the cap, or one past it.
	// Never fund the large expansion. The tracer sees the quoted cost
	// before the meter rejects it, but only for a valid range.
	const words = 3 * 1024 * 1024 / 32
	const atCap = 3 + 3 + 3*words + words*words/512
	for _, tc := range []struct {
		name    string
		src     int
		enabled bool
		costs   []uint64
		fault   error
	}{
		{"one-word", 31, true, []uint64{3, 3, 3, 9}, nil},
		{"two-words", 32, true, []uint64{3, 3, 3, 12}, nil},
		{"last-byte", 0x2fffff, true, []uint64{3, 3, 3, atCap}, ErrOutOfEnergy},
		{"past-limit", 0x300000, true, []uint64{3, 3, 3}, ErrMemoryOverflow},
		{"no-reader", 31, false, []uint64{3, 3, 3}, ErrInvalidOpcode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var world StateDB = NewMemStateDB()
			if tc.enabled {
				world = mcopyWorld{world}
			}
			evm := NewEVM(world, BlockContext{}, VMConfigForVersion(37))
			var costs []uint64
			evm.SetBaseEnergyTracer(func(_ int, _ int, _ OpCode, cost uint64) {
				costs = append(costs, cost)
			})
			code := []byte{0x60, 1, 0x62, byte(tc.src >> 16), byte(tc.src >> 8), byte(tc.src), 0x60, 0, 0x5e}
			r := evm.Execute(&Contract{Code: code}, nil, 64)
			t.Logf("src=%d costs=%v used=%d error=%v", tc.src, costs, r.EnergyUsed, r.Err)
			if !slices.Equal(costs, tc.costs) || !errors.Is(r.Err, tc.fault) {
				t.Fatalf("want costs=%v err=%v", tc.costs, tc.fault)
			}
			if tc.fault != nil && (r.FaultPC != 8 || r.FaultOp != 0x5e || r.EnergyUsed != 64) {
				t.Fatalf("bad exception: %+v", r)
			}
		})
	}
}
