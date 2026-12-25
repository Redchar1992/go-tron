package node

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/resource"
)

const shiftProposal = "ALLOW_TVM_CONSTANTINOPLE"

func shiftArgs(op byte, value, distance []byte) []byte {
	code := append([]byte{0x5f + byte(len(value))}, value...)
	code = append(code, 0x5f+byte(len(distance)))
	return append(append(code, distance...), op)
}

func shiftReturn(op byte, value, distance []byte) []byte {
	return append(shiftArgs(op, value, distance), 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3)
}

func shiftProbeWords(op byte, n int) (value, distance, want []byte) {
	value, distance, want = make([]byte, 32), []byte{byte(n >> 8), byte(n)}, make([]byte, 32)
	if op == 0x1b {
		value[31] = 1
		if n == 1 {
			want[31] = 2
		}
		return
	}
	value[0] = 0x80
	if n == 1 {
		want[0] = 0x40
		if op == 0x1d {
			want[0] = 0xc0
		}
	} else if op == 0x1d {
		want = bytes.Repeat([]byte{0xff}, 32)
	}
	return
}

func shiftManager(t *testing.T, kv db.KV, code []byte) *Manager {
	t.Helper()
	m := priceManager(t, "nile", kv, code)
	putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
	putMemoTestProperty(t, m.state.Properties, "ENERGY_FEE", 100)
	return m
}

func TestManagerShiftMatrix(t *testing.T) {
	for _, on := range []int64{0, 1} {
		for _, op := range []byte{0x1b, 0x1c, 0x1d} {
			for _, n := range []int{1, 256} {
				t.Run(fmt.Sprintf("on%d-%02x-%d", on, op, n), func(t *testing.T) {
					value, distance, want := shiftProbeWords(op, n)
					m := shiftManager(t, db.NewMemKV(), shiftReturn(op, value, distance))
					putMemoTestProperty(t, m.state.Properties, shiftProposal, on)
					b := chainIDTrigger(t, m, 37)
					t.Logf("value=%x distance=%x", value, distance)
					defer unchangedISContractRows(t, m)()
					if on == 0 {
						blobRun(t, m, b, "ILLEGAL_OPERATION", 36, op, nil, 100_000)
					} else {
						// Five pushes, a 3-unit shift, and one adjusted memory word.
						blobRun(t, m, b, "SUCCESS", -1, 0, want, 5*3+3+3+1)
					}
				})
			}
		}
	}
}

func TestManagerShiftWords(t *testing.T) {
	value, high, zero := make([]byte, 32), make([]byte, 32), make([]byte, 32)
	high[0], value[0], value[31] = 0x80, 0x80, 1
	ones := bytes.Repeat([]byte{0xff}, 32)
	huge := bytes.Clone(value) // 2^255 + 1, not the low word 1
	type vector struct {
		name                  string
		op                    byte
		value, distance, want []byte
	}
	var cases []vector
	for _, op := range []byte{0x1b, 0x1c, 0x1d} {
		want255 := high
		if op == 0x1c {
			want255 = priceWord(1)
		} else if op == 0x1d {
			want255 = ones
		}
		saturated := zero
		if op == 0x1d {
			saturated = ones
		}
		cases = append(cases,
			vector{"zero", op, value, []byte{0}, value},
			vector{"255", op, value, []byte{0xff}, want255},
			vector{"256", op, value, []byte{1, 0}, saturated},
			vector{"huge", op, value, huge, saturated})
	}
	cases = append(cases,
		vector{"wrap", 0x1b, value, []byte{1}, priceWord(2)},
		vector{"negative-odd", 0x1d, append(bytes.Clone(ones[:31]), 0xfd), []byte{1}, append(bytes.Clone(ones[:31]), 0xfe)},
		vector{"positive-huge", 0x1d, priceWord(127), huge, zero})
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%02x-%s", tc.op, tc.name), func(t *testing.T) {
			m := shiftManager(t, db.NewMemKV(), shiftReturn(tc.op, tc.value, tc.distance))
			putMemoTestProperty(t, m.state.Properties, shiftProposal, 1)
			t.Logf("value=%x distance=%x", tc.value, tc.distance)
			defer unchangedISContractRows(t, m)()
			blobRun(t, m, chainIDTrigger(t, m, 37), "SUCCESS", -1, 0, tc.want, 22)
		})
	}
}

func TestManagerShiftSwitches(t *testing.T) {
	m := shiftManager(t, db.NewMemKV(), shiftReturn(0x1b, priceWord(1), []byte{0, 1}))
	defer unchangedISContractRows(t, m)()
	// v7 predates the standalone preset. Two consecutive v7 blocks also
	// exercise pre-execution with a v7 parent while the native switch is on.
	for _, tc := range []struct {
		name    string
		version int32
		on      int64 // -1 means the property is not installed in this fresh ledger
	}{
		{"local-default-v37", 37, -1},
		{"on-v7", 7, 1},
		{"on-v7-parent", 7, 1},
		{"off-v37", 37, 0},
		{"on-v37", 37, 1},
		{"off-v7", 7, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.on >= 0 {
				putMemoTestProperty(t, m.state.Properties, shiftProposal, tc.on)
			}
			b := chainIDTrigger(t, m, tc.version)
			if tc.on == 1 {
				blobRun(t, m, b, "SUCCESS", -1, 0, priceWord(2), 22)
			} else {
				blobRun(t, m, b, "ILLEGAL_OPERATION", 36, 0x1b, nil, 100_000)
			}
		})
	}
}

func TestManagerShiftBudget(t *testing.T) {
	for _, op := range []byte{0x1b, 0x1c, 0x1d} {
		for _, cap := range []int64{899, 900, 901} {
			t.Run(fmt.Sprintf("%02x-%d", op, cap), func(t *testing.T) {
				p := newShiftPoints()
				p.set(t, 1)
				m := shiftManager(t, p, shiftArgs(op, []byte{1}, []byte{1}))
				defer unchangedISContractRows(t, m)()
				if cap == 899 {
					memoryBill(t, m, cap, 8, 0, nil, 4, op)
				} else {
					memoryBill(t, m, cap, 9, 0, nil, -1, 0)
				}
				p.checkReads(t, 2)
			})
		}
	}
}

func TestManagerShiftDynamic(t *testing.T) {
	for _, op := range []byte{0x1b, 0x1c, 0x1d} {
		t.Run(fmt.Sprintf("%02x", op), func(t *testing.T) {
			value, distance, want := shiftProbeWords(op, 1)
			m := shiftManager(t, db.NewMemKV(), shiftReturn(op, value, distance))
			putMemoTestProperty(t, m.state.Properties, shiftProposal, 1)
			params := resource.DynamicEnergyParams{CurrentCycle: 7, Threshold: 100, IncreaseFactor: 2000, MaxFactor: 34000}
			if err := m.state.Properties.SaveDynamicEnergy(params); err != nil {
				t.Fatal(err)
			}
			initial := resource.ContractEnergyState{EnergyUsage: 10, EnergyFactor: 5000, UpdateCycle: 7}
			if err := m.state.Contracts.PutEnergyState(addrC, initial); err != nil {
				t.Fatal(err)
			}
			defer unchangedISContractRows(t, m)()
			// At 50%, floor per operation: five pushes + shift add 6
			// and the adjusted one-word store adds 2.
			const base, penalty = 22, 8
			memoryBill(t, m, (base+penalty)*100, base, penalty, want, -1, 0)
			got, err := m.state.Contracts.GetEnergyState(addrC)
			initial.EnergyUsage += base
			t.Logf("usage=%d factor=%d", got.EnergyUsage, got.EnergyFactor)
			if err != nil || got != initial {
				t.Fatalf("dynamic usage state %v want %v: %v", got, initial, err)
			}
		})
	}
}
