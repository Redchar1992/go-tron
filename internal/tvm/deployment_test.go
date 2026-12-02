package tvm

import (
	"bytes"
	"errors"
	"testing"

	"github.com/holiman/uint256"
)

func TestLegacyDeploymentCodeSkipsPushData(t *testing.T) {
	zeros := make([]byte, 32)
	for _, c := range []struct {
		name       string
		init, want []byte
	}{
		{"no marker", nil, zeros}, {"trailing return", []byte{0xf3}, zeros}, {"empty suffix", []byte{0xf3, 0}, []byte{}},
		{"inside PUSH2", []byte{0x61, 0xf3, 0}, zeros}, {"truncated PUSH32", []byte{0x7f, 0xf3, 0}, zeros},
		{"opcode boundary", []byte{0x61, 0xf3, 0, 0xf3, 0, 0xaa, 0xbb}, []byte{0xaa, 0xbb}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := legacyDeploymentCode(c.init); !bytes.Equal(got, c.want) {
				t.Fatalf("got %x, want %x", got, c.want)
			}
		})
	}
}

func TestTopLevelDeploymentForksAndDeposit(t *testing.T) {
	// MEMORY[0]=0xef, RETURN one byte, followed by legacy marker and code suffix.
	// Before HigherLimit, getMStore8Cost has only memory expansion (3), no
	// SPECIAL_TIER. Four PUSH1s (12) + expansion (3) + deposit (200) = 215.
	init := []byte{0x60, 0xef, 0x60, 0, 0x53, 0x60, 1, 0x60, 0, 0xf3, 0, 0xaa}
	for _, c := range []struct {
		v      int32
		limit  uint64
		want   []byte
		energy uint64
		fault  error
	}{
		{7, 215, []byte{0xaa}, 215, nil}, {8, 215, []byte{0xef}, 215, nil}, {22, 216, []byte{0xef}, 215, nil},
		{22, 214, nil, 214, ErrOutOfEnergy}, {23, 1000, nil, 1000, ErrInvalidCode}, {23, 214, nil, 214, ErrInvalidCode},
	} {
		s := NewMemStateDB()
		addr := make([]byte, 21)
		addr[0] = 0x41
		snap := s.Snapshot()
		s.CreateAccount(addr)
		e := NewEVM(s, BlockContext{}, VMConfigForVersion(c.v))
		r := e.ExecuteCreate(&Contract{Self: addr, Caller: addr, Origin: addr, Value: new(uint256.Int), Code: init}, c.limit)
		if r.Err != nil || r.Reverted {
			s.RevertToSnapshot(snap)
		}
		if !errors.Is(r.Err, c.fault) || r.EnergyUsed != c.energy || !bytes.Equal(s.GetCode(addr), c.want) || !bytes.Equal(r.Return, []byte{0xef}) {
			t.Fatalf("v%d limit=%d: err=%v energy=%d code=%x return=%x", c.v, c.limit, r.Err, r.EnergyUsed, s.GetCode(addr), r.Return)
		}
	}
}
