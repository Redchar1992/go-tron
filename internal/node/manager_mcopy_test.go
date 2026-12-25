package node

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/resource"
)

const mcopyProposal = "ALLOW_TVM_CANCUN"

func mcopyProgram() []byte {
	// Store 42 at 0, copy one byte from 0 to 32, return that byte.
	return []byte{0x60, 42, 0x60, 0, 0x53, 0x60, 1, 0x60, 0, 0x60, 32, 0x5e, 0x60, 1, 0x60, 32, 0xf3}
}

func TestManagerMCopyMatrix(t *testing.T) {
	root, _ := chainIDRoot(t, "nile")
	for _, active := range []int64{0, 1} {
		for _, adjusted := range []int64{0, 1} {
			t.Run(fmt.Sprintf("v37-cancun%d-adjusted%d", active, adjusted), func(t *testing.T) {
				m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
				if err := m.Start(root); err != nil {
					t.Fatal(err)
				}
				seedChainIDContract(t, m, mcopyProgram())
				putMemoTestProperty(t, m.state.Properties, mcopyProposal, active)
				putMemoTestProperty(t, m.state.Properties, memoryProposal, adjusted)
				putMemoTestProperty(t, m.state.Properties, "ENERGY_FEE", 100)
				b := chainIDTrigger(t, m, 37)
				if active == 0 {
					priceRun(t, m, b, nil, 0x5e, 11, 100_000, 100_000, 100)
					return
				}
				// Seven pushes, two words of memory, base, copy, MSTORE8.
				want := 7*3 + 6 + 3 + 3 + adjusted
				priceRun(t, m, b, []byte{42}, 0, -1, want, want, 100)
			})
		}
	}
}

func TestManagerMCopyWindows(t *testing.T) {
	// Return MSIZE bytes, not a fixed range that could itself expand
	// memory and hide a missed source read. Start with two distinct words.
	start := make([]byte, 64)
	for i := range start {
		start[i] = byte(i + 1)
	}
	for _, tc := range []struct {
		name                        string
		dst, src, size, words, cost int
	}{
		{"right-31", 1, 0, 31, 2, 3},
		{"left-32", 0, 1, 32, 2, 3},
		{"right-33", 10, 5, 33, 2, 6},
		{"left-33", 5, 10, 33, 2, 6},
		{"same", 31, 31, 33, 2, 6},
		{"src-expands", 0, 52, 33, 3, 6},
		{"dst-expands", 52, 0, 33, 3, 6},
		{"both-expand", 67, 80, 32, 4, 3},
		{"quadratic", 704, 1, 32, 23, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var code []byte
			for i := 0; i < 64; i += 32 {
				code = append(code, 0x7f)
				code = append(code, start[i:i+32]...)
				code = append(code, 0x60, byte(i), 0x52)
			}
			code = append(code, 0x60, byte(tc.size), 0x60, byte(tc.src), 0x61, byte(tc.dst>>8), byte(tc.dst), 0x5e, 0x59, 0x60, 0, 0xf3)
			// Independent snapshot: never read back from the destination.
			want := make([]byte, tc.words*32)
			copy(want, start)
			for i := 0; i < tc.size; i++ {
				var b byte
				if tc.src+i < len(start) {
					b = start[tc.src+i]
				}
				want[tc.dst+i] = b
			}
			m := priceManager(t, "mainnet", db.NewMemKV(), code)
			putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
			putMemoTestProperty(t, m.state.Properties, mcopyProposal, 1)
			// Eight pushes, two adjusted stores, MSIZE, MCOPY, f(final).
			used := int64(8*3 + 2 + 2 + 3 + tc.cost + 3*tc.words + tc.words*tc.words/512)
			priceRun(t, m, chainIDTrigger(t, m, 37), want, 0, -1, used, used, 100)
		})
	}
}

func TestManagerMCopyZero(t *testing.T) {
	// A zero length still charges the very-low base, even at 2^256-1.
	code := append(mcopyProgram()[:5:5], 0x60, 0)
	for range 2 {
		code = append(code, 0x7f)
		code = append(code, bytes.Repeat([]byte{0xff}, 32)...)
	}
	code = append(code, 0x5e, 0x59, 0x60, 0, 0xf3)
	m := priceManager(t, "nile", db.NewMemKV(), code)
	putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
	putMemoTestProperty(t, m.state.Properties, mcopyProposal, 1)
	want := make([]byte, 32)
	want[0] = 42
	// 6 pushes + first word + adjusted store + base + MSIZE.
	priceRun(t, m, chainIDTrigger(t, m, 37), want, 0, -1, 27, 27, 100)
}

func TestManagerMCopyBudget(t *testing.T) {
	// 33 bytes [0,33) -> [32,65): pushes 9, expansion 9, base 3, copy 6.
	code := []byte{0x60, 33, 0x60, 0, 0x60, 32, 0x5e, 0}
	for _, limit := range []int64{2699, 2700, 2701} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			m := priceManager(t, "nile", &chainIDPoints{KV: db.NewMemKV()}, code)
			putMemoTestProperty(t, m.state.Properties, mcopyProposal, 1)
			// No MLOAD/MSTORE/MSTORE8: their proposal is deliberately absent.
			if limit < 2700 {
				memoryBill(t, m, limit, 26, 0, nil, 6, 0x5e)
			} else {
				memoryBill(t, m, limit, 27, 0, nil, -1, 0)
			}
		})
	}
}

func TestManagerMCopyDynamic(t *testing.T) {
	m := priceManager(t, "mainnet", db.NewMemKV(), mcopyProgram())
	putMemoTestProperty(t, m.state.Properties, mcopyProposal, 1)
	putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
	params := resource.DynamicEnergyParams{CurrentCycle: 7, Threshold: 100, IncreaseFactor: 2000, MaxFactor: 34000}
	if err := m.state.Properties.SaveDynamicEnergy(params); err != nil {
		t.Fatal(err)
	}
	initial := resource.ContractEnergyState{EnergyUsage: 10, EnergyFactor: 5000, UpdateCycle: 7}
	if err := m.state.Contracts.PutEnergyState(addrC, initial); err != nil {
		t.Fatal(err)
	}
	// 50% per opcode: 7 pushes + floor(4/2) + floor((3+3+3)/2).
	// Rounding the three constituents separately would lose one unit.
	memoryBill(t, m, 4700, 34, 13, []byte{42}, -1, 0)
	want := initial
	want.EnergyUsage += 34
	got, err := m.state.Contracts.GetEnergyState(addrC)
	t.Logf("usage=%d factor=%d", got.EnergyUsage, got.EnergyFactor)
	if err != nil || got != want {
		t.Fatalf("context got=%v want=%v err=%v", got, want, err)
	}
}
