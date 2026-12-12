package tvm

import (
	"bytes"
	"errors"
	"testing"
)

// v37 OperationRegistry.appendShangHaiOperations: pop zero, push one,
// getBaseTierCost. 0x5f has no immediate byte, including at end-of-code.
func TestMainnetContractBlockPushZero(t *testing.T) {
	for _, v := range []int32{27, 28, 29} {
		r := runWithCfg([]byte{0x5f}, 2, VMConfigForVersion(v))
		if v == 27 {
			if !errors.Is(r.Err, ErrInvalidOpcode) {
				t.Fatalf("version %d: %v", v, r.Err)
			}
		} else if r.Err != nil || r.EnergyUsed != 2 {
			t.Fatalf("version %d: %v cost=%d", v, r.Err, r.EnergyUsed)
		}
	}
	for _, n := range []uint64{1, 2, 3} {
		r := runWithCfg([]byte{0x5f}, n, LatestVMConfig())
		if n == 1 {
			if !errors.Is(r.Err, ErrOutOfEnergy) {
				t.Fatalf("energy %d: %v", n, r.Err)
			}
		} else if r.Err != nil || r.EnergyUsed != 2 {
			t.Fatalf("energy %d: %v used=%d", n, r.Err, r.EnergyUsed)
		}
	}
	for _, n := range []int{1023, 1024, 1025} {
		r := runWithCfg(bytes.Repeat([]byte{0x5f}, n), 3000, LatestVMConfig())
		if n == 1025 {
			if !errors.Is(r.Err, ErrStackOverflow) {
				t.Fatalf("%d pushes: %v", n, r.Err)
			}
		} else if r.Err != nil || r.EnergyUsed != uint64(2*n) {
			t.Fatalf("%d pushes: %v", n, r.Err)
		}
	}
	// Push 42, PUSH0, MSTORE, return the 32 bytes at offset zero.
	r := runWithCfg([]byte{0x60, 42, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3}, 100, LatestVMConfig())
	if r.Err != nil || !bytes.Equal(r.Return, append(make([]byte, 31), 42)) {
		t.Fatalf("incorrect zero offset: %x %v", r.Return, r.Err)
	}
}
