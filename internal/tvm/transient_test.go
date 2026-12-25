package tvm

import (
	"bytes"
	"errors"
	"testing"
)

type transientWorld struct{ StateDB }

func (transientWorld) TVMTransient(OpCode, int) (bool, error) { return true, nil }

func TestTransientExecuteLifetime(t *testing.T) {
	// Reuse the EVM and the exact same account object for independent roots.
	world := transientWorld{NewMemStateDB()}
	evm := NewEVM(world, BlockContext{}, VMConfigForVersion(37))
	frame := &Contract{Self: addr(1)}
	read := []byte{0x60, 0, 0x5c, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3}
	for _, tc := range []struct {
		name string
		end  []byte
	}{
		{"success", []byte{0}},
		{"revert", []byte{0x60, 0, 0x60, 0, 0xfd}},
		{"exception", []byte{0xfe}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame.Code = append([]byte{0x60, 42, 0x60, 0, 0x5d}, tc.end...)
			r := evm.Execute(frame, nil, 300)
			if r.Reverted != (tc.name == "revert") || errors.Is(r.Err, ErrInvalidOpcode) != (tc.name == "exception") ||
				(r.Err != nil && r.FaultOp != 0xfe) || r.EnergyUsed < 106 {
				t.Fatalf("writer: %+v", r)
			}
			frame.Code = read
			next := evm.Execute(frame, nil, 300)
			t.Logf("writer used=%d reverted=%v err=%v next=%x", r.EnergyUsed, r.Reverted, r.Err, next.Return)
			if next.Err != nil || !bytes.Equal(next.Return, make([]byte, 32)) || world.Exist(frame.Self) {
				t.Fatal("transient write outlived its transaction or created an account")
			}
		})
	}
}

func TestTransientStatic(t *testing.T) {
	evm := NewEVM(transientWorld{NewMemStateDB()}, BlockContext{}, VMConfigForVersion(37))
	frame := &Contract{Self: addr(1), Code: []byte{0x60, 0, 0x60, 0, 0x5d}}
	r := evm.run(frame, 200, true, new(transientFrame))
	t.Logf("static pc=%d op=%02x used=%d err=%v", r.FaultPC, r.FaultOp, r.EnergyUsed, r.Err)
	if !errors.Is(r.Err, ErrStaticStateChange) || r.FaultOp != 0x5d || r.FaultPC != 4 || r.EnergyUsed != 200 {
		t.Fatal("static zero write must fault")
	}
	// The energy check precedes the static modification check.
	if r := evm.run(frame, 105, true, new(transientFrame)); !errors.Is(r.Err, ErrOutOfEnergy) {
		t.Fatalf("wrong first error: %v", r.Err)
	}
}

func TestTransientCreateDeposit(t *testing.T) {
	// Init code writes slot 0 then returns one byte. Check the parent
	// overlay between frames, after CREATE's separate code-deposit check.
	init := []byte{0x60, 42, 0x60, 0, 0x5d, 0x60, 1, 0x60, 0, 0xf3}
	code := append([]byte{0x69}, init...)
	code = append(code, 0x60, 0, 0x52, 0x60, 10, 0x60, 22, 0x60, 0, 0xf0)
	for _, tc := range []struct {
		name  string
		limit uint64
		value byte
	}{
		// After 19 + 32000, v37 reserves floor(319/64) or
		// floor(318/64) = 4. The child needs 115 + 200 for deposit.
		{"ok", 32338, 42},
		{"deposit-short", 32337, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evm := NewEVM(transientWorld{NewMemStateDB()}, BlockContext{}, VMConfigForVersion(37))
			tx := new(transientFrame)
			r := evm.run(&Contract{Self: addr(1), Code: code}, tc.limit, false, tx)
			child := createAddress(nil, 0)
			reader := &Contract{Self: child, Code: []byte{0x60, 0, 0x5c, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3}}
			next := evm.run(reader, 200, true, &transientFrame{parent: tx})
			t.Logf("used=%d code=%x parent-visible=%x", r.EnergyUsed, evm.State().GetCode(child), next.Return)
			if r.Err != nil || r.EnergyUsed != tc.limit-4 || next.Err != nil ||
				!bytes.Equal(next.Return, append(make([]byte, 31), tc.value)) ||
				(len(evm.State().GetCode(child)) == 1) != (tc.value == 42) {
				t.Fatal("constructor was not committed at the deposit boundary")
			}
		})
	}
}
