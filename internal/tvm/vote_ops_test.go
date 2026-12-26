package tvm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/holiman/uint256"
)

type voteTestWorld struct {
	*MemStateDB
	adjusted bool
	calls    int
	owner    []byte
	votes    []WitnessVote
	when     int64
}

func (w *voteTestWorld) TVMVoteEnergyAdjustment() (bool, error) { return w.adjusted, nil }
func (w *voteTestWorld) TVMVoteWitness(owner []byte, votes []WitnessVote) (bool, error) {
	w.calls++
	w.owner, w.votes = owner, votes
	return true, nil
}
func (w *voteTestWorld) TVMWithdrawReward(owner []byte, ms int64) (int64, error) {
	w.calls++
	w.owner, w.when = owner, ms
	return 3438009, nil
}

func TestVoteInstructionPricing(t *testing.T) {
	// Empty arrays at offsets 0 and 64. With the fair-energy proposal,
	// memory grows to 96 bytes. Legacy execution still reads the headers.
	vote := []byte{0x60, 0, 0x60, 0, 0x60, 64, 0x60, 0, 0xd8}
	for _, tc := range []struct {
		name                      string
		code                      []byte
		enabled, adjusted, static bool
		limit, used               uint64
		want                      error
	}{
		{"legacy", vote, true, false, false, 50000, 30012, nil},
		{"adjusted", vote, true, true, false, 50000, 30021, nil},
		{"underfunded", vote, true, true, false, 30020, 30020, ErrOutOfEnergy},
		{"off", vote, false, true, false, 50000, 50000, ErrInvalidOpcode},
		{"read only", vote, true, true, true, 50000, 50000, ErrStaticStateChange},
		{"withdraw", []byte{0xd9}, true, false, false, 20000, 20000, nil},
		{"withdraw off", []byte{0xd9}, false, false, false, 50000, 50000, ErrInvalidOpcode},
		{"withdraw read only", []byte{0xd9}, true, false, true, 50000, 50000, ErrStaticStateChange},
		{"missing arguments", []byte{0xd8}, true, true, false, 50000, 50000, ErrStackUnderflow},
		{"bad header", []byte{0x60, 0, 0x60, 1, 0x60, 64, 0x60, 1, 0xd8}, true, true, false, 50000, 50000, errVoteLength},
		{"high legacy offset", []byte{0x63, 0xff, 0xff, 0xff, 0xff, 0x60, 0, 0x60, 0, 0x60, 0, 0xd8}, true, false, false, 50000, 50000, ErrMemoryOverflow},
		{"oversized", []byte{0x60, 0, 0x60, 0, 0x60, 0, 0x62, 1, 0x80, 0, 0xd8}, true, true, false, 50000, 50000, ErrMemoryOverflow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &voteTestWorld{MemStateDB: NewMemStateDB(), adjusted: tc.adjusted}
			evm := NewEVM(w, BlockContext{Timestamp: 1234}, VMConfig{AllowTvmVote: tc.enabled})
			c := &Contract{Self: []byte{1}, CodeAddr: []byte{2}, Code: tc.code, Value: new(uint256.Int)}
			r := evm.run(c, tc.limit, tc.static, new(transientFrame))
			if !errors.Is(r.Err, tc.want) || r.EnergyUsed != tc.used {
				t.Fatalf("err=%v energy=%d", r.Err, r.EnergyUsed)
			}
			if tc.want == nil {
				if w.calls != 1 || !bytes.Equal(w.owner, c.Self) || w.GetNonce(c.Self) != 1 {
					t.Fatal("wrong context or nonce")
				}
				if tc.code[0] == 0xd9 && w.when != 1234000 {
					t.Fatal("expected milliseconds")
				}
			} else if w.calls != 0 {
				t.Fatal("unexpected state access")
			}
		})
	}
}

func TestVoteInstructionArrays(t *testing.T) {
	for _, tc := range []struct {
		name              string
		n, m              int
		invalidAmount, ok bool
	}{
		{"unaligned", 1, 1, false, true},
		{"different lengths", 1, 2, false, false},
		{"negative count", 1, 1, true, false},
		{"limit", 30, 30, false, true},
		{"too many entries", 31, 31, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Deliberately unaligned inputs with high address padding.
			data := make([]byte, 1025+(tc.m+1)*32)
			data[32], data[1056] = byte(tc.n), byte(tc.m)
			data[33], data[64] = 0xff, 0x87
			data[1088] = 7
			if tc.invalidAmount {
				for i := 1057; i <= 1088; i++ {
					data[i] = 0xff
				}
			}
			code := []byte{0x36, 0x60, 0, 0x60, 0, 0x37, 0x60, 1, 0x60, byte(tc.n), 0x61, 4, 1, 0x60, byte(tc.m), 0xd8, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3}
			w := &voteTestWorld{MemStateDB: NewMemStateDB()}
			r := NewEVM(w, BlockContext{}, VMConfig{AllowTvmVote: true}).Execute(&Contract{Self: []byte{1}, Code: code}, data, 100000)
			if r.Err != nil || len(r.Return) != 32 || (binary.BigEndian.Uint64(r.Return[24:]) == 1) != tc.ok || (w.calls == 1) != tc.ok {
				t.Fatalf("err=%v result=%x calls=%d", r.Err, r.Return, w.calls)
			}
			if tc.ok && (len(w.votes) != tc.n || w.votes[0].Count != 7 || w.votes[0].Address[0] != 0x41 || w.votes[0].Address[20] != 0x87) {
				t.Fatal("wrong vote decoding")
			}
		})
	}
}
