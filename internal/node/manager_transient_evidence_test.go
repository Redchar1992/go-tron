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
)

type transientPoints struct {
	*mcopyPoints
	storageReads int
}

func (p *transientPoints) Get(k []byte) ([]byte, error) {
	if bytes.HasPrefix(k, []byte("s/")) {
		p.storageReads++
		return nil, errors.New("unexpected persistent storage read")
	}
	return p.mcopyPoints.Get(k)
}

func TestManagerTransientEvidence(t *testing.T) {
	for _, write := range []bool{false, true} {
		for _, child := range []bool{false, true} {
			t.Run(fmt.Sprintf("write%t-child%t", write, child), func(t *testing.T) {
				p := &transientPoints{mcopyPoints: &mcopyPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}}}
				code := transientProgram(write)
				where, value, used := "TLOAD pc=2", int64(0), int64(116)
				if write {
					where, value, used = "TSTORE pc=4", 42, 222
				}
				if child {
					code = priceCall(0xf1)
					used += 72
				}
				m := priceManager(t, "mainnet", p, code)
				putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
				if child {
					selfBalanceSeed(t, m, addrB, 500)
					if err := m.state.Contracts.PutCode(addrB, transientProgram(write)); err != nil {
						t.Fatal(err)
					}
				}
				b := chainIDTrigger(t, m, 37)
				reject := func(reason string) {
					t.Helper()
					rows, head, depth := trcState(t, m), m.Head().ID, m.db.Depth()
					m.SetReceiptSink(func(int64, []*actuator.Receipt) { t.Error("published rejected VM result") })
					m.SetFeeReceiptSink(func(int64, []bandwidth.Receipt) { t.Error("published rejected fees") })
					defer m.SetReceiptSink(nil)
					defer m.SetFeeReceiptSink(nil)
					for stage, run := range []func() error{
						func() error { return m.preExecuteTransaction(b.Transactions[0], chainIDPending(m)) },
						func() error { return m.PushBlock(b) },
					} {
						err := run()
						t.Logf("stage=%d rejected: %v", stage, err)
						if err == nil || !strings.Contains(err.Error(), where) ||
							!strings.Contains(err.Error(), mcopyProposal) || !strings.Contains(err.Error(), reason) {
							t.Fatalf("expected %s: %s", where, reason)
						}
						if depth != m.db.Depth() || m.khaos.Contains(mustBlockID(b)) ||
							!bytes.Equal(head, m.Head().ID) || !reflect.DeepEqual(rows, trcState(t, m)) {
							t.Fatal("rejection changed state")
						}
					}
				}
				reject("checkpoint: missing")
				p.unavailable = "p/" + mcopyProposal
				reject("uncaptured historical point")
				p.unavailable = ""
				p.fault = errors.New("controlled I/O failure")
				reject(p.fault.Error())
				p.fault = nil
				if err := m.db.Put([]byte("p/"+mcopyProposal), []byte{1}); err != nil {
					t.Fatal(err)
				}
				reject("want 8 bytes")
				for _, n := range []int64{-1, 2} {
					putMemoTestProperty(t, m.state.Properties, mcopyProposal, n)
					reject(fmt.Sprintf("invalid %s %d", mcopyProposal, n))
				}
				putMemoTestProperty(t, m.state.Properties, mcopyProposal, 1)
				r := priceRun(t, m, b, priceWord(value), 0, -1, used, used, 100)
				if len(r.StorageChanges)+len(r.StorageWrites) != 0 {
					t.Fatal("transient slots appeared in a receipt")
				}
				if child {
					// A real disabled opcode, unlike unavailable evidence, can
					// be caught and costs the full child allowance.
					putMemoTestProperty(t, m.state.Properties, mcopyProposal, 0)
					priceRun(t, m, chainIDTrigger(t, m, 37), priceWord(0), 0, -1, 328, 328, 100)
				}
				t.Logf("persistentReads=%d", p.storageReads)
				if p.storageReads != 0 {
					t.Fatal("transient operation read persistent storage")
				}
			})
		}
	}
}

func TestManagerTransientGate(t *testing.T) {
	p := &mcopyPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}, fault: errors.New("unrelated proposal read")}
	m := priceManager(t, "nile", p, []byte{0x61, 0x5c, 0x5d, 0x50, 0, 0x5d, 0x5c})
	priceRun(t, m, chainIDTrigger(t, m, 37), nil, 0, -1, 5, 5, 100)
	if p.reads != 0 {
		t.Fatal("read triggered by dead code or PUSH operand")
	}
	for _, op := range []byte{0x49, 0x4a} {
		m := priceManager(t, "nile", db.NewMemKV(), []byte{op})
		putMemoTestProperty(t, m.state.Properties, mcopyProposal, 1)
		priceRun(t, m, chainIDTrigger(t, m, 37), nil, op, 0, 100_000, 100_000, 100)
	}
}

func TestManagerTransientStack(t *testing.T) {
	// VM.play checks the proposal before stack size. Identical empty-stack
	// instructions change from ILLEGAL_OPERATION to STACK_TOO_SMALL.
	for _, code := range [][]byte{{0x5c}, {0x5d}, {0x60, 0, 0x5d}} {
		t.Run(fmt.Sprintf("%x", code), func(t *testing.T) {
			m := priceManager(t, "nile", db.NewMemKV(), code)
			pc, op := len(code)-1, code[len(code)-1]
			putMemoTestProperty(t, m.state.Properties, mcopyProposal, 0)
			priceRun(t, m, chainIDTrigger(t, m, 37), nil, op, pc, 100_000, 100_000, 100)
			putMemoTestProperty(t, m.state.Properties, mcopyProposal, 1)
			b := chainIDTrigger(t, m, 37)
			rows, head, depth := trcState(t, m), m.Head().ID, m.db.Depth()
			balance := bal(t, m, addrA)
			pre, err := m.simulateTransaction(b.Transactions[0], chainIDPending(m))
			if err != nil || len(pre) != 1 || !bytes.Equal(head, m.Head().ID) || depth != m.db.Depth() || !reflect.DeepEqual(rows, trcState(t, m)) {
				t.Fatalf("simulation changed state or failed: %v", err)
			}
			r := chainIDReceipt(t, m, b)
			debit := balance - bal(t, m, addrA)
			for stage, got := range []*actuator.Receipt{pre[0], r} {
				t.Logf("stage=%d result=%s pc=%d op=%02x energy=%d debit=%d", stage, got.Result, got.FaultPC, got.FaultOp, got.Energy.EnergyUsageTotal, debit)
				if got.Result != "STACK_TOO_SMALL" || got.FaultPC != pc || got.FaultOp != op || !got.Reverted ||
					len(got.Return)+len(got.StorageChanges)+len(got.StorageWrites) != 0 ||
					got.Energy.EnergyUsageTotal != 100_000 || got.Energy.EnergyFee != 10_000_000 || debit != 10_000_000 {
					t.Fatal("wrong stack exception or fee")
				}
			}
		})
	}
}
