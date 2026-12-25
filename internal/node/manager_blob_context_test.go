package node

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/resource"
)

func TestManagerBlobStack(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   byte
		cost int64
	}{
		{"wide-index", 0x49, 6*3 + 3 + 8},
		{"no-index", 0x4a, 5*3 + 2 + 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Return the result and the sentinel below it. A push without
			// consuming the full 256-bit index would return ff...ff instead.
			code := []byte{0x60, 77}
			if tc.op == 0x49 {
				code = append(code, 0x7f)
				code = append(code, bytes.Repeat([]byte{0xff}, 32)...)
			}
			code = append(code, tc.op, 0x60, 0, 0x52, 0x60, 32, 0x52, 0x60, 64, 0x60, 0, 0xf3)
			m := priceManager(t, "mainnet", db.NewMemKV(), code)
			putMemoTestProperty(t, m.state.Properties, blobProposal, 1)
			putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
			blobRun(t, m, chainIDTrigger(t, m, 18), "SUCCESS", -1, 0, append(priceWord(0), priceWord(77)...), tc.cost)
		})
	}
	t.Run("empty", func(t *testing.T) {
		m := priceManager(t, "nile", db.NewMemKV(), []byte{0x49})
		// Absent ordinary local switch, explicit enable, explicit disable.
		blobRun(t, m, chainIDTrigger(t, m, 37), "ILLEGAL_OPERATION", 0, 0x49, nil, 100_000)
		putMemoTestProperty(t, m.state.Properties, blobProposal, 1)
		blobRun(t, m, chainIDTrigger(t, m, 18), "STACK_TOO_SMALL", 0, 0x49, nil, 100_000)
		putMemoTestProperty(t, m.state.Properties, blobProposal, 0)
		blobRun(t, m, chainIDTrigger(t, m, 37), "ILLEGAL_OPERATION", 0, 0x49, nil, 100_000)
	})
	for _, op := range []byte{0x49, 0x4a} {
		t.Run(fmt.Sprintf("full-%02x", op), func(t *testing.T) {
			code := append(bytes.Repeat([]byte{0x60, 42}, 1024), op)
			m := priceManager(t, "nile", db.NewMemKV(), code)
			putMemoTestProperty(t, m.state.Properties, blobProposal, 1)
			b := chainIDTrigger(t, m, 37)
			if op == 0x49 {
				blobRun(t, m, b, "SUCCESS", -1, 0, nil, 1024*3+3)
			} else {
				blobRun(t, m, b, "STACK_TOO_LARGE", 2048, op, nil, 100_000)
			}
		})
	}
}

func TestManagerBlobBudget(t *testing.T) {
	for _, tc := range []struct {
		code []byte
		need int64
	}{
		{[]byte{0x60, 42, 0x49}, 3 + 3},
		{[]byte{0x4a}, 2},
	} {
		for _, delta := range []int64{-1, 0, 1} {
			pc := len(tc.code) - 1
			t.Run(fmt.Sprintf("%02x-%+d", tc.code[pc], delta), func(t *testing.T) {
				// No memory word access and no Cancun point in this strict view.
				m := priceManager(t, "nile", &chainIDPoints{KV: db.NewMemKV()}, tc.code)
				putMemoTestProperty(t, m.state.Properties, blobProposal, 1)
				limit := tc.need*100 + delta
				if delta < 0 {
					memoryBill(t, m, limit, tc.need-1, 0, nil, pc, tc.code[pc])
				} else {
					memoryBill(t, m, limit, tc.need, 0, nil, -1, 0)
				}
			})
		}
	}
}

func TestManagerBlobDynamic(t *testing.T) {
	for _, tc := range []struct {
		op            byte
		base, penalty int64
	}{
		// At 50%, pushes add one each, adjusted MSTORE adds two,
		// and the opcode adds floor(3/2) or floor(2/2).
		{0x49, 19, 4 + 2 + 1},
		{0x4a, 15, 3 + 2 + 1},
	} {
		t.Run(fmt.Sprintf("%02x", tc.op), func(t *testing.T) {
			m := priceManager(t, "mainnet", db.NewMemKV(), blobProgram(tc.op))
			putMemoTestProperty(t, m.state.Properties, blobProposal, 1)
			putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
			params := resource.DynamicEnergyParams{CurrentCycle: 7, Threshold: 100, IncreaseFactor: 2000, MaxFactor: 34000}
			if err := m.state.Properties.SaveDynamicEnergy(params); err != nil {
				t.Fatal(err)
			}
			initial := resource.ContractEnergyState{EnergyUsage: 10, EnergyFactor: 5000, UpdateCycle: 7}
			if err := m.state.Contracts.PutEnergyState(addrC, initial); err != nil {
				t.Fatal(err)
			}
			memoryBill(t, m, (tc.base+tc.penalty)*100, tc.base, tc.penalty, priceWord(0), -1, 0)
			got, err := m.state.Contracts.GetEnergyState(addrC)
			initial.EnergyUsage += tc.base
			t.Logf("usage=%d factor=%d", got.EnergyUsage, got.EnergyFactor)
			if err != nil || got != initial {
				t.Fatalf("got context=%v want=%v err=%v", got, initial, err)
			}
		})
	}
}

// Only the BLOB proposal may be consulted. Count native point reads
// separately from transaction-local cached observations.
type blobPoints struct {
	*chainIDPoints
	reads, unrelated int
	fault            error
}

func (p *blobPoints) Get(k []byte) ([]byte, error) {
	switch string(k) {
	case "p/" + blobProposal:
		p.reads++
		if p.fault != nil {
			return nil, p.fault
		}
	case "p/" + mcopyProposal, "p/ALLOW_TVM_LONDON":
		p.unrelated++
		return nil, errors.New("unrelated proposal")
	}
	return p.chainIDPoints.Get(k)
}

func TestManagerBlobLazy(t *testing.T) {
	p := &blobPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}, fault: errors.New("unexpected BLOB access")}
	m := priceManager(t, "nile", p, []byte{0x61, 0x49, 0x4a, 0x50, 0x00, 0x49, 0x4a})
	blobRun(t, m, chainIDTrigger(t, m, 37), "SUCCESS", -1, 0, nil, 5)
	if p.reads != 0 || p.unrelated != 0 {
		t.Fatalf("speculative reads: blob=%d unrelated=%d", p.reads, p.unrelated)
	}
}

func TestManagerBlobCalls(t *testing.T) {
	for _, op := range []byte{0xf1, 0xf4, 0xfa} {
		for _, child := range []byte{0x49, 0x4a} {
			t.Run(fmt.Sprintf("%02x-child%02x", op, child), func(t *testing.T) {
				// Child first, then the other opcode in the parent. A caught
				// failure must not masquerade as a successful all-zero result.
				code := priceCall(op)
				code = append(code[:len(code)-6], 0x60, 32, 0x52)
				if child == 0x49 {
					code = append(code, 0x4a)
				} else {
					code = append(code, 0x60, 42, 0x49)
				}
				code = append(code, 0x60, 64, 0x52, 0x60, 96, 0x60, 0, 0xf3)
				p := &blobPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}}
				if err := p.KV.Put([]byte("p/"+blobProposal), []byte{0, 0, 0, 0, 0, 0, 0, 1}); err != nil {
					t.Fatal(err)
				}
				m := priceManager(t, "nile", p, code)
				putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
				selfBalanceSeed(t, m, addrB, 500)
				if err := m.state.Contracts.PutCode(addrB, blobProgram(child)); err != nil {
					t.Fatal(err)
				}
				want := make([]byte, 96)
				want[63] = 1
				// 6 pushes (7 for CALL), call 40 + expansion 3, two stores
				// 7 each, child + second op = 19+2 or 15+6, return 6.
				used := int64(18 + 40 + 3 + 14 + 21 + 6)
				if op == 0xf1 {
					used += 3
				}
				blobRun(t, m, chainIDTrigger(t, m, 37), "SUCCESS", -1, 0, want, used)
				t.Logf("BLOBReads=%d unrelated=%d", p.reads, p.unrelated)
				if p.reads != 2 || p.unrelated != 0 {
					t.Fatal("not one independent BLOB point per execution")
				}
			})
		}
	}
}

func TestManagerBlobEvidence(t *testing.T) {
	for _, op := range []byte{0x49, 0x4a} {
		for _, child := range []bool{false, true} {
			t.Run(fmt.Sprintf("%02x-child%t", op, child), func(t *testing.T) {
				code, where, used := blobProgram(op), "BLOBBASEFEE pc=0", int64(15)
				if op == 0x49 {
					where, used = "BLOBHASH pc=2", 19
				}
				if child {
					code, used = priceCall(0xf1), used+72
				}
				p := &blobPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}}
				m := priceManager(t, "nile", p, code)
				putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
				if child {
					selfBalanceSeed(t, m, addrB, 500)
					if err := m.state.Contracts.PutCode(addrB, blobProgram(op)); err != nil {
						t.Fatal(err)
					}
				}
				b := chainIDTrigger(t, m, 37)
				reject := func(reason string) {
					t.Helper()
					rows, head, depth := trcState(t, m), m.Head().ID, m.db.Depth()
					m.SetReceiptSink(func(int64, []*actuator.Receipt) { t.Error("published rejected VM receipt") })
					m.SetFeeReceiptSink(func(int64, []bandwidth.Receipt) { t.Error("published rejected fees") })
					defer m.SetReceiptSink(nil)
					defer m.SetFeeReceiptSink(nil)
					for stage, run := range []func() error{
						func() error { return m.preExecuteTransaction(b.Transactions[0], chainIDPending(m)) },
						func() error { return m.PushBlock(b) },
					} {
						err := run()
						t.Logf("stage=%d rejected: %v", stage, err)
						if err == nil || !strings.Contains(err.Error(), where) || !strings.Contains(err.Error(), blobProposal) || !strings.Contains(err.Error(), reason) {
							t.Fatalf("expected %s: %s", where, reason)
						}
						if depth != m.db.Depth() || !bytes.Equal(head, m.Head().ID) || m.khaos.Contains(mustBlockID(b)) || !reflect.DeepEqual(rows, trcState(t, m)) {
							t.Fatal("evidence error changed ledger or head")
						}
					}
				}
				reject("checkpoint: missing")
				p.unavailable = "p/" + blobProposal
				reject("uncaptured historical point")
				p.unavailable = ""
				p.fault = errors.New("controlled I/O failure")
				reject(p.fault.Error())
				p.fault = nil
				if err := m.db.Put([]byte("p/"+blobProposal), []byte{1}); err != nil {
					t.Fatal(err)
				}
				reject("want 8 bytes")
				for _, n := range []int64{-1, 2} {
					putMemoTestProperty(t, m.state.Properties, blobProposal, n)
					reject(fmt.Sprintf("invalid %s %d", blobProposal, n))
				}
				putMemoTestProperty(t, m.state.Properties, blobProposal, 1)
				blobRun(t, m, b, "SUCCESS", -1, 0, priceWord(0), used)
				putMemoTestProperty(t, m.state.Properties, blobProposal, 0)
				next := chainIDTrigger(t, m, 18)
				switch {
				case child:
					blobRun(t, m, next, "SUCCESS", -1, 0, priceWord(0), 72+256)
				case op == 0x49:
					blobRun(t, m, next, "ILLEGAL_OPERATION", 2, op, nil, 100_000)
				default:
					blobRun(t, m, next, "ILLEGAL_OPERATION", 0, op, nil, 100_000)
				}
				if p.unrelated != 0 {
					t.Fatal("consulted another proposal")
				}
			})
		}
	}
}
