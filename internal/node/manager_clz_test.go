package node

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/resource"
)

const osakaProposal = "ALLOW_TVM_OSAKA"

func clzProgram(operand [32]byte) []byte {
	code := append([]byte{0x7f}, operand[:]...)
	return append(code, 0x1e, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3)
}

func clzManager(t *testing.T, kv db.KV, code []byte) *Manager {
	t.Helper()
	m := priceManager(t, "nile", kv, code)
	putMemoTestProperty(t, m.state.Properties, "ENERGY_FEE", 100)
	putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
	return m
}

func TestManagerCLZMatrix(t *testing.T) {
	vectors := []struct {
		operand [32]byte
		count   int64
	}{
		{[32]byte{}, 256},
		{[32]byte{31: 1}, 255},
		{[32]byte{16: 0x80}, 128},
		{[32]byte{15: 1}, 127},
		{[32]byte{0x80}, 0},
	}
	for _, on := range []int64{0, 1} {
		for _, tc := range vectors {
			t.Run(fmt.Sprintf("osaka%d-%d", on, tc.count), func(t *testing.T) {
				m := clzManager(t, db.NewMemKV(), clzProgram(tc.operand))
				putMemoTestProperty(t, m.state.Properties, osakaProposal, on)
				b := chainIDTrigger(t, m, 37)
				t.Logf("operand=%x", tc.operand)
				if on == 0 {
					blobRun(t, m, b, "ILLEGAL_OPERATION", 33, 0x1e, nil, 100_000)
				} else {
					// Four pushes, low tier, and adjusted MSTORE expanding one word.
					blobRun(t, m, b, "SUCCESS", -1, 0, priceWord(tc.count), 4*3+5+3+1)
				}
			})
		}
	}
}

func TestManagerCLZWords(t *testing.T) {
	for _, tc := range []struct {
		operand [32]byte
		count   int64
	}{
		{[32]byte{0xc0, 31: 0xff}, 0},
		{[32]byte{1, 0xf0}, 7},
		{[32]byte{1: 0x80, 31: 0xff}, 8},
		{[32]byte{7: 1, 8: 0x80}, 63},
		{[32]byte{8: 0x90, 31: 2}, 64},
		{[32]byte{23: 1, 24: 0xff}, 191},
		{[32]byte{24: 0x80, 31: 0xfc}, 192},
		{[32]byte{31: 2}, 254},
	} {
		t.Run(fmt.Sprint(tc.count), func(t *testing.T) {
			m := clzManager(t, db.NewMemKV(), clzProgram(tc.operand))
			putMemoTestProperty(t, m.state.Properties, osakaProposal, 1)
			t.Logf("operand=%x", tc.operand)
			blobRun(t, m, chainIDTrigger(t, m, 37), "SUCCESS", -1, 0, priceWord(tc.count), 4*3+5+4)
		})
	}
}

func TestManagerCLZStack(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		m := clzManager(t, db.NewMemKV(), []byte{0x1e})
		putMemoTestProperty(t, m.state.Properties, osakaProposal, 0)
		blobRun(t, m, chainIDTrigger(t, m, 37), "ILLEGAL_OPERATION", 0, 0x1e, nil, 100_000)
		putMemoTestProperty(t, m.state.Properties, osakaProposal, 1)
		blobRun(t, m, chainIDTrigger(t, m, 37), "STACK_TOO_SMALL", 0, 0x1e, nil, 100_000)
	})
	t.Run("full", func(t *testing.T) {
		code := make([]byte, 0, 2049)
		for i := 0; i < 1024; i++ {
			code = append(code, 0x60, 1)
		}
		m := clzManager(t, db.NewMemKV(), append(code, 0x1e))
		putMemoTestProperty(t, m.state.Properties, osakaProposal, 1)
		blobRun(t, m, chainIDTrigger(t, m, 37), "SUCCESS", -1, 0, nil, 1024*3+5)
	})
	t.Run("consume", func(t *testing.T) {
		// CLZ replaces the operand, leaving the 77 below it unchanged.
		code := []byte{0x60, 77, 0x60, 1, 0x1e, 0x60, 0, 0x52, 0x60, 32, 0x52, 0x60, 64, 0x60, 0, 0xf3}
		m := clzManager(t, db.NewMemKV(), code)
		putMemoTestProperty(t, m.state.Properties, osakaProposal, 1)
		want := append(priceWord(255), priceWord(77)...)
		blobRun(t, m, chainIDTrigger(t, m, 37), "SUCCESS", -1, 0, want, 6*3+5+2*4)
	})
}

func TestManagerCLZSwitches(t *testing.T) {
	m := clzManager(t, db.NewMemKV(), clzProgram([32]byte{16: 0x80}))
	t.Run("local-default", func(t *testing.T) {
		putMemoTestProperty(t, m.state.Properties, mcopyProposal, 1)
		putMemoTestProperty(t, m.state.Properties, blobProposal, 1)
		blobRun(t, m, chainIDTrigger(t, m, 37), "ILLEGAL_OPERATION", 33, 0x1e, nil, 100_000)
	})
	// Sequence independent switches on the same Manager, so an observation
	// cached across transactions could not pass. The header versions vary too.
	for _, cancun := range []int64{0, 1} {
		for _, blob := range []int64{0, 1} {
			for _, osaka := range []int64{1, 0} {
				v := int32(18 + 19*blob)
				t.Run(fmt.Sprintf("v%d-osaka%d-cancun%d-blob%d", v, osaka, cancun, blob), func(t *testing.T) {
					putMemoTestProperty(t, m.state.Properties, mcopyProposal, cancun)
					putMemoTestProperty(t, m.state.Properties, blobProposal, blob)
					putMemoTestProperty(t, m.state.Properties, osakaProposal, osaka)
					b := chainIDTrigger(t, m, v)
					if osaka == 1 {
						blobRun(t, m, b, "SUCCESS", -1, 0, priceWord(128), 21)
					} else {
						blobRun(t, m, b, "ILLEGAL_OPERATION", 33, 0x1e, nil, 100_000)
					}
				})
			}
		}
	}
}

func clzBill(t *testing.T, m *Manager, limit, base, penalty int64, word []byte, pc int, op byte) {
	t.Helper()
	before, err := m.db.Scan([]byte("s/"))
	if err != nil {
		t.Fatal(err)
	}
	memoryBill(t, m, limit, base, penalty, word, pc, op)
	after, err := m.db.Scan([]byte("s/"))
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("CLZ changed contract storage: %v", err)
	}
}

func TestManagerCLZBudget(t *testing.T) {
	for _, cap := range []int64{799, 800, 801} {
		t.Run(fmt.Sprint(cap), func(t *testing.T) {
			m := clzManager(t, &chainIDPoints{KV: db.NewMemKV()}, []byte{0x60, 1, 0x1e})
			putMemoTestProperty(t, m.state.Properties, osakaProposal, 1)
			if cap < 800 {
				clzBill(t, m, cap, 7, 0, nil, 2, 0x1e)
			} else {
				clzBill(t, m, cap, 8, 0, nil, -1, 0)
			}
		})
	}
}

func TestManagerCLZEnergy(t *testing.T) {
	for _, tier := range []int64{0, 1} {
		for _, dynamic := range []bool{false, true} {
			t.Run(fmt.Sprintf("memory%d-dynamic%t", tier, dynamic), func(t *testing.T) {
				m := clzManager(t, db.NewMemKV(), clzProgram([32]byte{16: 0x80, 31: 1}))
				putMemoTestProperty(t, m.state.Properties, osakaProposal, 1)
				putMemoTestProperty(t, m.state.Properties, memoryProposal, tier)
				base, penalty := 4*3+5+3+tier, int64(0)
				initial := resource.ContractEnergyState{EnergyUsage: 10, EnergyFactor: 5000, UpdateCycle: 7}
				if dynamic {
					params := resource.DynamicEnergyParams{CurrentCycle: 7, Threshold: 100, IncreaseFactor: 2000, MaxFactor: 34000}
					if err := m.state.Properties.SaveDynamicEnergy(params); err != nil {
						t.Fatal(err)
					}
					if err := m.state.Contracts.PutEnergyState(addrC, initial); err != nil {
						t.Fatal(err)
					}
					penalty = 4 + 2 + (3+tier)/2 // floor(cost/2) per charged op
				}
				clzBill(t, m, (base+penalty)*100, base, penalty, priceWord(128), -1, 0)
				if dynamic {
					got, err := m.state.Contracts.GetEnergyState(addrC)
					initial.EnergyUsage += base
					t.Logf("usage=%d factor=%d", got.EnergyUsage, got.EnergyFactor)
					if err != nil || got != initial {
						t.Fatalf("usage state %v, want %v: %v", got, initial, err)
					}
				}
			})
		}
	}
}

// Only emulate the historical point-read contract, not signed checkpoint admission.
type clzPoints struct {
	*chainIDPoints
	reads, unrelated int
	fault            error
}

func (p *clzPoints) Get(k []byte) ([]byte, error) {
	switch string(k) {
	case "p/" + osakaProposal:
		p.reads++
		if p.fault != nil {
			return nil, p.fault
		}
	case "p/" + blobProposal, "p/" + mcopyProposal:
		p.unrelated++
		return nil, errors.New("unrelated proposal")
	}
	return p.chainIDPoints.Get(k)
}

func TestManagerCLZLazy(t *testing.T) {
	p := &clzPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}, fault: errors.New("unexpected Osaka read")}
	// First 1e is PUSH data; the other is past STOP.
	m := clzManager(t, p, []byte{0x60, 0x1e, 0x50, 0, 0x1e})
	blobRun(t, m, chainIDTrigger(t, m, 37), "SUCCESS", -1, 0, nil, 5)
	t.Logf("OsakaReads=%d unrelated=%d", p.reads, p.unrelated)
	if p.reads != 0 || p.unrelated != 0 {
		t.Fatal("speculative proposal read")
	}
}

func TestManagerCLZCalls(t *testing.T) {
	for _, op := range []byte{0xf1, 0xf4, 0xfa} {
		t.Run(fmt.Sprintf("%02x", op), func(t *testing.T) {
			code := priceCall(op)
			code = append(code[:len(code)-6], 0x60, 32, 0x52, 0x60, 0x80, 0x1e,
				0x60, 64, 0x52, 0x60, 96, 0x60, 0, 0xf3)
			p := &clzPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}}
			if err := p.KV.Put([]byte("p/"+osakaProposal), []byte{0, 0, 0, 0, 0, 0, 0, 1}); err != nil {
				t.Fatal(err)
			}
			m := clzManager(t, p, code)
			selfBalanceSeed(t, m, addrB, 500)
			if err := m.state.Contracts.PutCode(addrB, clzProgram([32]byte{})); err != nil {
				t.Fatal(err)
			}
			// Return child word, child success bit, and parent word.
			want := append(append(priceWord(256), priceWord(1)...), priceWord(248)...)
			used := int64(6*3 + 40 + 3 + 2*7 + 21 + 3 + 5 + 6)
			if op == 0xf1 {
				used += 3 // extra CALL value operand
			}
			blobRun(t, m, chainIDTrigger(t, m, 37), "SUCCESS", -1, 0, want, used)
			t.Logf("OsakaReads=%d unrelated=%d", p.reads, p.unrelated)
			if p.reads != 2 || p.unrelated != 0 {
				t.Fatal("want one Osaka read per execution including both frames")
			}
		})
	}
}

func TestManagerCLZEvidence(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(fmt.Sprintf("child%t", nested), func(t *testing.T) {
			code := clzProgram([32]byte{})
			p := &clzPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}}
			parent := code
			if nested {
				parent = priceCall(0xf1) // CALL's status is discarded: it could hide a VM fault.
			}
			m := clzManager(t, p, parent)
			if nested {
				selfBalanceSeed(t, m, addrB, 500)
				if err := m.state.Contracts.PutCode(addrB, code); err != nil {
					t.Fatal(err)
				}
			}
			b := chainIDTrigger(t, m, 37)
			reject := func(reason string) { rejectPriceInput(t, m, b, "CLZ pc=33: "+reason) }
			reject("checkpoint: missing " + osakaProposal)
			p.unavailable = "p/" + osakaProposal
			reject("read " + osakaProposal + ": uncaptured historical point")
			p.unavailable = ""
			p.fault = errors.New("controlled I/O failure")
			reject("read " + osakaProposal + ": controlled I/O failure")
			p.fault = nil
			if err := m.db.Put([]byte("p/"+osakaProposal), []byte{1}); err != nil {
				t.Fatal(err)
			}
			reject("read " + osakaProposal + ": property \"" + osakaProposal + "\": want 8 bytes, got 1")
			for _, bad := range []int64{-1, 2} {
				putMemoTestProperty(t, m.state.Properties, osakaProposal, bad)
				reject(fmt.Sprintf("invalid %s %d", osakaProposal, bad))
			}
			putMemoTestProperty(t, m.state.Properties, osakaProposal, 1)
			recovered := int64(21)
			if nested {
				recovered += 7*3 + 40 + 3 + 2 + 6
			}
			blobRun(t, m, b, "SUCCESS", -1, 0, priceWord(256), recovered)
			putMemoTestProperty(t, m.state.Properties, osakaProposal, 0)
			b = chainIDTrigger(t, m, 18)
			if nested {
				// An actual disabled child burns its forwarded budget and can be caught.
				blobRun(t, m, b, "SUCCESS", -1, 0, priceWord(0), 72+256)
			} else {
				blobRun(t, m, b, "ILLEGAL_OPERATION", 33, 0x1e, nil, 100_000)
			}
			if p.unrelated != 0 {
				t.Fatal("consulted another proposal")
			}
		})
	}
}
