package node

import (
	"encoding/binary"
	"errors"
	"fmt"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// Model the checkpoint point-read contract without signed admission.
type shiftPoints struct {
	*chainIDPoints
	reads int
	fault error
}

func newShiftPoints() *shiftPoints {
	return &shiftPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}}
}

func (p *shiftPoints) Get(k []byte) ([]byte, error) {
	if string(k) == "p/"+shiftProposal {
		p.reads++
		if p.fault != nil {
			return nil, p.fault
		}
	}
	return p.chainIDPoints.Get(k)
}

func (p *shiftPoints) set(t *testing.T, n int64) {
	t.Helper()
	var data [8]byte
	binary.BigEndian.PutUint64(data[:], uint64(n))
	if err := p.Put([]byte("p/"+shiftProposal), data[:]); err != nil {
		t.Fatal(err)
	}
}

func (p *shiftPoints) checkReads(t *testing.T, want int) {
	t.Helper()
	t.Logf("shiftProposalReads=%d", p.reads)
	if p.reads != want {
		t.Fatalf("want %d shift proposal reads, got %d", want, p.reads)
	}
}

func TestManagerShiftStack(t *testing.T) {
	for _, op := range []byte{0x1b, 0x1c, 0x1d} {
		t.Run(fmt.Sprintf("%02x", op), func(t *testing.T) {
			p := newShiftPoints()
			// Only one of the required operands is available.
			m := shiftManager(t, p, []byte{0x60, 1, op})
			b := chainIDTrigger(t, m, 37)
			defer unchangedISContractRows(t, m)()
			rejectPriceInput(t, m, b, fmt.Sprintf("shift opcode=0x%02x pc=2: checkpoint: missing %s", op, shiftProposal))
			p.set(t, 0)
			blobRun(t, m, b, "ILLEGAL_OPERATION", 2, op, nil, 100_000)
			p.set(t, 1)
			blobRun(t, m, chainIDTrigger(t, m, 37), "STACK_TOO_SMALL", 2, op, nil, 100_000)
			p.checkReads(t, 6)
		})
	}
}

func TestManagerShiftLazy(t *testing.T) {
	p := newShiftPoints()
	p.fault = errors.New("unexpected shift proposal read")
	// Three opcode-looking PUSH bytes, then the same three past STOP.
	m := shiftManager(t, p, []byte{0x62, 0x1b, 0x1c, 0x1d, 0x50, 0, 0x1b, 0x1c, 0x1d})
	blobRun(t, m, chainIDTrigger(t, m, 37), "SUCCESS", -1, 0, nil, 5)
	p.checkReads(t, 0)
}

func TestManagerShiftNeighbors(t *testing.T) {
	for _, op := range []byte{0xf5, 0x3f} {
		t.Run(fmt.Sprintf("%02x-preset-on", op), func(t *testing.T) {
			p := newShiftPoints()
			if op == 0x3f {
				p.set(t, 0) // EXTCODEHASH now consults the same native proposal.
			} else {
				p.fault = errors.New("CREATE2 consulted the native opcode gate")
			}
			m := shiftManager(t, p, []byte{op})
			if op == 0x3f {
				blobRun(t, m, chainIDTrigger(t, m, 37), "ILLEGAL_OPERATION", 0, op, nil, 100_000)
				p.checkReads(t, 2)
				return
			}
			blobRun(t, m, chainIDTrigger(t, m, 37), "STACK_TOO_SMALL", 0, op, nil, 100_000)
			p.checkReads(t, 0)
		})
		t.Run(fmt.Sprintf("%02x-preset-off", op), func(t *testing.T) {
			p := newShiftPoints()
			p.set(t, 1)
			code := append(shiftArgs(0x1b, []byte{1}, []byte{1}), 0x50, op)
			m := shiftManager(t, p, code)
			parent := m.Head()
			lower := mkBlock(t, parent.Num+1, parent.ID, parent.Block.BlockHeader.RawData.Timestamp+3000)
			lower.BlockHeader.RawData.Version = 7
			if err := m.PushBlock(lower); err != nil {
				t.Fatal(err)
			}
			// EXTCODEHASH shares SHL's observation; with no operand it
			// reaches the stack check. CREATE2 must still use its preset.
			if op == 0x3f {
				blobRun(t, m, chainIDTrigger(t, m, 7), "STACK_TOO_SMALL", 6, op, nil, 100_000)
				p.checkReads(t, 2)
				return
			}
			blobRun(t, m, chainIDTrigger(t, m, 7), "ILLEGAL_OPERATION", 6, op, nil, 100_000)
			p.checkReads(t, 2)
		})
	}
}

func TestManagerShiftCalls(t *testing.T) {
	calls := []byte{0xf1, 0xf4, 0xfa}
	ops := []byte{0x1b, 0x1c, 0x1d}
	for i, call := range calls {
		t.Run(fmt.Sprintf("%02x", call), func(t *testing.T) {
			p := newShiftPoints()
			p.set(t, 1)
			c := priceCall(call)
			code := append(c[:len(c)-6], 0x60, 32, 0x52)
			v, d, childWant := shiftProbeWords(ops[i], 1)
			child := shiftReturn(ops[i], v, d)
			want := append(childWant, priceWord(1)...)
			for j := 1; j <= 2; j++ {
				op := ops[(i+j)%len(ops)]
				v, d, parentWant := shiftProbeWords(op, 1)
				code = append(code, shiftArgs(op, v, d)...)
				code = append(code, 0x60, byte((j+1)*32), 0x52)
				want = append(want, parentWant...)
			}
			code = append(code, 0x60, 128, 0x60, 0, 0xf3)
			m := shiftManager(t, p, code)
			selfBalanceSeed(t, m, addrB, 500)
			if err := m.state.Contracts.PutCode(addrB, child); err != nil {
				t.Fatal(err)
			}
			defer unchangedISContractRows(t, m)()
			// One shift in the child, two other kinds in the parent.
			// Call setup + child + status store + two shift/store pairs + return.
			cost := int64(6*3 + 40 + 3 + 22 + 7 + 2*(9+7) + 6)
			if call == 0xf1 {
				cost += 3
			}
			blobRun(t, m, chainIDTrigger(t, m, 37), "SUCCESS", -1, 0, want, cost)
			p.checkReads(t, 2) // one for pre-execution, one for block execution
		})
	}
}

func TestManagerShiftEvidence(t *testing.T) {
	for _, op := range []byte{0x1b, 0x1c, 0x1d} {
		for _, nested := range []bool{false, true} {
			t.Run(fmt.Sprintf("%02x-child%t", op, nested), func(t *testing.T) {
				v, d, want := shiftProbeWords(op, 1)
				code := shiftReturn(op, v, d)
				entry := code
				if nested {
					entry = priceCall(0xf1) // deliberately discards CALL status
				}
				p := newShiftPoints()
				m := shiftManager(t, p, entry)
				if nested {
					selfBalanceSeed(t, m, addrB, 500)
					if err := m.state.Contracts.PutCode(addrB, code); err != nil {
						t.Fatal(err)
					}
				}
				b := chainIDTrigger(t, m, 37)
				defer unchangedISContractRows(t, m)()
				reject := func(reason string) {
					rejectPriceInput(t, m, b, fmt.Sprintf("shift opcode=0x%02x pc=36: %s", op, reason))
				}
				reject("checkpoint: missing " + shiftProposal)
				p.unavailable = "p/" + shiftProposal
				reject("read " + shiftProposal + ": uncaptured historical point")
				p.unavailable = ""
				p.fault = errors.New("controlled shift proposal read failure")
				reject("read " + shiftProposal + ": controlled shift proposal read failure")
				p.fault = nil
				if err := p.Put([]byte("p/"+shiftProposal), []byte{1}); err != nil {
					t.Fatal(err)
				}
				reject("read " + shiftProposal + ": property \"" + shiftProposal + "\": want 8 bytes, got 1")
				for _, bad := range []int64{-1, 2} {
					p.set(t, bad)
					reject(fmt.Sprintf("invalid %s %d", shiftProposal, bad))
				}
				p.set(t, 1)
				used := int64(22)
				if nested {
					used += 7*3 + 40 + 3 + 2 + 6
				}
				blobRun(t, m, b, "SUCCESS", -1, 0, want, used)
				p.set(t, 0)
				next := chainIDTrigger(t, m, 37)
				if nested {
					blobRun(t, m, next, "SUCCESS", -1, 0, priceWord(0), 72+256)
				} else {
					blobRun(t, m, next, "ILLEGAL_OPERATION", 36, op, nil, 100_000)
				}
				p.checkReads(t, 16)
			})
		}
	}
}

func TestManagerShiftHistoricalProvider(t *testing.T) {
	m := shiftManager(t, db.NewMemKV(), shiftReturn(0x1b, priceWord(1), []byte{0, 1}))
	p, err := replay.NewMapProvider(&replay.PreState{})
	if err != nil {
		t.Fatal(err)
	}
	m.SetStateProvider(p)
	b := chainIDTrigger(t, m, 37)
	rejectPriceInput(t, m, b, "shift opcode=0x1b pc=36: historical replay: missing "+shiftProposal)
	putMemoTestProperty(t, m.state.Properties, shiftProposal, 1)
	blobRun(t, m, b, "SUCCESS", -1, 0, priceWord(2), 22)
}
