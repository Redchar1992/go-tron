package tvm

import (
	"bytes"
	"errors"
	"testing"

	"github.com/holiman/uint256"
)

// A standalone VM has no native proposal reader or genesis dependency.
func TestSelfBalanceStandalone(t *testing.T) {
	state := NewMemStateDB()
	self, codeAddr := addr(0x51), addr(0x52)
	state.AddBalance(self, uint256.NewInt(733))
	state.AddBalance(codeAddr, uint256.NewInt(888))
	code := []byte{0x47, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3}
	for _, on := range []bool{false, true, false} {
		evm := NewEVM(state, BlockContext{}, VMConfig{AllowIstanbul: on})
		frame := &Contract{Self: self, CodeAddr: codeAddr, Caller: addr(0x53), Origin: addr(0x53), Value: new(uint256.Int), Code: code}
		r := evm.Execute(frame, nil, 100)
		if !on {
			if !errors.Is(r.Err, ErrInvalidOpcode) || r.EnergyUsed != 100 || r.FaultPC != 0 || r.FaultOp != 0x47 {
				t.Fatalf("disabled: %+v", r)
			}
			continue
		}
		if r.Err != nil || r.EnergyUsed != 18 || !bytes.Equal(r.Return, append(make([]byte, 30), 0x02, 0xdd)) {
			t.Fatalf("standalone result %+v", r)
		}
	}
}
