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

// Count native reads separately from any state written by a transaction.
type mcopyPoints struct {
	*chainIDPoints
	reads int
	fault error
}

func (p *mcopyPoints) Get(k []byte) ([]byte, error) {
	if string(k) == "p/"+mcopyProposal {
		p.reads++
		if p.fault != nil {
			return nil, p.fault
		}
	}
	return p.chainIDPoints.Get(k)
}

func TestManagerMCopyGate(t *testing.T) {
	// No row in an ordinary local world defaults off, even in v37.
	m := priceManager(t, "mainnet", db.NewMemKV(), mcopyProgram())
	putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
	priceRun(t, m, chainIDTrigger(t, m, 37), nil, 0x5e, 11, 100_000, 100_000, 100)
	for _, tc := range []struct {
		version int32
		on      int64
	}{{18, 1}, {37, 0}, {37, 1}, {18, 0}} {
		putMemoTestProperty(t, m.state.Properties, mcopyProposal, tc.on)
		t.Logf("switch version=%d cancun=%d", tc.version, tc.on)
		b := chainIDTrigger(t, m, tc.version)
		if tc.on == 1 {
			priceRun(t, m, b, []byte{42}, 0, -1, 34, 34, 100)
		} else {
			priceRun(t, m, b, nil, 0x5e, 11, 100_000, 100_000, 100)
		}
	}

	// PUSH data and unreachable MCOPYs impose no evidence requirement.
	p := &mcopyPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}, fault: errors.New("unexpected Cancun read")}
	m = priceManager(t, "nile", p, []byte{0x60, 0x5e, 0x50, 0, 0x5e})
	priceRun(t, m, chainIDTrigger(t, m, 37), nil, 0, -1, 5, 5, 100)
	if p.reads != 0 {
		t.Fatal("speculative Cancun read")
	}
	// v37 checks activation before stack size. Bare TLOAD/TSTORE reach
	// the stack check only with Cancun on. BLOB has its own, disabled gate.
	for _, on := range []int64{0, 1} {
		for _, op := range []byte{0x5c, 0x5d, 0x49, 0x4a} {
			t.Run(fmt.Sprintf("cancun%d-op%02x", on, op), func(t *testing.T) {
				want := "ILLEGAL_OPERATION"
				if on == 1 && (op == 0x5c || op == 0x5d) {
					want = "STACK_TOO_SMALL"
				}
				m := priceManager(t, "nile", db.NewMemKV(), []byte{op})
				putMemoTestProperty(t, m.state.Properties, mcopyProposal, on)
				putMemoTestProperty(t, m.state.Properties, "ALLOW_TVM_BLOB", 0)
				putMemoTestProperty(t, m.state.Properties, "ENERGY_FEE", 100)
				b := chainIDTrigger(t, m, 37)
				rows, parent, depth := trcState(t, m), m.Head().ID, m.db.Depth()
				before := bal(t, m, addrA)
				const units, fee = 100_000, 100_000 * 100
				check := func(stage string, r *actuator.Receipt, debit int64) {
					t.Helper()
					after := bal(t, m, addrA)
					t.Logf("stage=%s result=%s fault=%d/%02x reverted=%t return=%x used=%d fee=%d balance=%d->%d",
						stage, r.Result, r.FaultPC, r.FaultOp, r.Reverted, r.Return, r.Energy.EnergyUsageTotal, r.Energy.EnergyFee, before, after)
					if r.Result != want || r.FaultPC != 0 || r.FaultOp != op || !r.Reverted || len(r.Return) != 0 ||
						len(r.StorageWrites)+len(r.StorageChanges)+len(r.Logs) != 0 || r.EnergyLimit != units || r.BaseEnergy != units ||
						r.Energy.EnergyUsageTotal != units || r.Energy.EnergyPenaltyTotal != 0 || r.Energy.EnergyFee != fee || before-after != debit {
						t.Fatalf("%s: want %s at 0/%02x with fee %d and debit %d", stage, want, op, fee, debit)
					}
				}
				m.SetReceiptSink(func(int64, []*actuator.Receipt) { t.Error("simulation published VM receipt") })
				m.SetFeeReceiptSink(func(int64, []bandwidth.Receipt) { t.Error("simulation published fee") })
				pre, err := m.simulateTransaction(b.Transactions[0], chainIDPending(m))
				m.SetReceiptSink(nil)
				m.SetFeeReceiptSink(nil)
				if err != nil || len(pre) != 1 || !reflect.DeepEqual(rows, trcState(t, m)) || !bytes.Equal(parent, m.Head().ID) || depth != m.db.Depth() {
					t.Fatalf("simulation failed or changed state: %v", err)
				}
				check("pre", pre[0], 0)
				check("block", chainIDReceipt(t, m, b), fee)
			})
		}
	}
}

func TestManagerMCopyEvidence(t *testing.T) {
	for _, child := range []bool{false, true} {
		t.Run(fmt.Sprintf("child-%t", child), func(t *testing.T) {
			p := &mcopyPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}}
			code, want, used := mcopyProgram(), []byte{42}, int64(34)
			if child {
				code, want, used = priceCall(0xf1), make([]byte, 32), 72+34
				want[0] = 42
			}
			m := priceManager(t, "nile", p, code)
			putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
			if child {
				selfBalanceSeed(t, m, addrB, 500)
				if err := m.state.Contracts.PutCode(addrB, mcopyProgram()); err != nil {
					t.Fatal(err)
				}
			}
			b := chainIDTrigger(t, m, 37)
			reject := func(reason string) {
				t.Helper()
				before, tip, depth := trcState(t, m), m.Head().ID, m.db.Depth()
				m.SetReceiptSink(func(int64, []*actuator.Receipt) { t.Error("published VM result") })
				m.SetFeeReceiptSink(func(int64, []bandwidth.Receipt) { t.Error("published fee") })
				defer m.SetReceiptSink(nil)
				defer m.SetFeeReceiptSink(nil)
				for stage, run := range []func() error{
					func() error { return m.preExecuteTransaction(b.Transactions[0], chainIDPending(m)) },
					func() error { return m.PushBlock(b) },
				} {
					err := run()
					t.Logf("stage=%d rejected: %v", stage, err)
					if err == nil || !strings.Contains(err.Error(), "MCOPY pc=11") ||
						!strings.Contains(err.Error(), mcopyProposal) || !strings.Contains(err.Error(), reason) {
						t.Fatalf("expected MCOPY input rejection: %s", reason)
					}
					if !bytes.Equal(m.Head().ID, tip) || depth != m.db.Depth() || m.khaos.Contains(mustBlockID(b)) || !reflect.DeepEqual(before, trcState(t, m)) {
						t.Fatal("incomplete evidence leaked a block or ledger changes")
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
			for _, bad := range []int64{-1, 2} {
				putMemoTestProperty(t, m.state.Properties, mcopyProposal, bad)
				reject(fmt.Sprintf("invalid %s %d", mcopyProposal, bad))
			}
			putMemoTestProperty(t, m.state.Properties, mcopyProposal, 1)
			priceRun(t, m, b, want, 0, -1, used, used, 100)
			if child {
				// A proven disabled child IS catchable: spend its 256-unit
				// budget, and let the parent return its empty output word.
				putMemoTestProperty(t, m.state.Properties, mcopyProposal, 0)
				priceRun(t, m, chainIDTrigger(t, m, 37), priceWord(0), 0, -1, 328, 328, 100)
			}
		})
	}
}

func TestManagerMCopyNested(t *testing.T) {
	for _, revert := range []bool{false, true} {
		t.Run(fmt.Sprintf("revert-%t", revert), func(t *testing.T) {
			// Forward 111 SUN. Store the CALL bit after the output and
			// copy its first byte into a third word in the parent.
			outer := priceCall(0xf1)
			outer[9] = 111
			outer = append(outer[:len(outer)-6], 0x60, 32, 0x52,
				0x60, 1, 0x60, 0, 0x60, 64, 0x5e, 0x60, 65, 0x60, 0, 0xf3)
			p := &mcopyPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}}
			if err := p.KV.Put([]byte("p/"+mcopyProposal), []byte{0, 0, 0, 0, 0, 0, 0, 1}); err != nil {
				t.Fatal(err)
			}
			m := priceManager(t, "nile", p, outer)
			putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
			selfBalanceSeed(t, m, addrC, 300)
			selfBalanceSeed(t, m, addrB, 500)
			child := mcopyProgram()
			want := make([]byte, 65)
			want[0], want[63], want[64] = 42, 1, 42
			c, b := int64(189), int64(611)
			if revert {
				child[len(child)-1] = 0xfd
				want[63], c, b = 0, 300, 500
			}
			if err := m.state.Contracts.PutCode(addrB, child); err != nil {
				t.Fatal(err)
			}
			// CALL wrapper 21+40+3+9000-2300; flag 3+4; copy 9+9;
			// return operands 6; child 34 (also on explicit REVERT).
			priceRun(t, m, chainIDTrigger(t, m, 37), want, 0, -1, 6829, 6829, 100)
			gotC, gotB := bal(t, m, addrC), bal(t, m, addrB)
			t.Logf("C=%d B=%d CancunReads=%d", gotC, gotB, p.reads)
			if gotC != c || gotB != b || p.reads != 2 {
				t.Fatal("child value rollback or transaction-local snapshot mismatch")
			}
		})
	}
}

func TestManagerMCopyFaults(t *testing.T) {
	// The exact cap costs >18M energy: a 100k budget must fail BEFORE
	// allocation. Exceeding it by one fails earlier, during range checking.
	one := []byte{1}
	zero := []byte{0}
	top := bytes.Repeat([]byte{0xff}, 32)
	wide := append([]byte{1}, make([]byte, 8)...)
	for _, tc := range []struct {
		name   string
		args   [][]byte // push length, source, destination
		result string
	}{
		{"empty", nil, "STACK_TOO_SMALL"},
		{"one", [][]byte{one}, "STACK_TOO_SMALL"},
		{"two", [][]byte{one, zero}, "STACK_TOO_SMALL"},
		{"exact-cap", [][]byte{one, zero, {0x2f, 0xff, 0xff}}, "OUT_OF_ENERGY"},
		{"src-past-cap", [][]byte{one, {0x30, 0, 0}, zero}, "OUT_OF_MEMORY"},
		{"dst-past-cap", [][]byte{one, zero, {0x30, 0, 0}}, "OUT_OF_MEMORY"},
		{"wrap64", [][]byte{one, top[:8], zero}, "OUT_OF_MEMORY"},
		{"wide-source", [][]byte{one, wide, zero}, "OUT_OF_MEMORY"},
		{"wide-length", [][]byte{wide, zero, zero}, "OUT_OF_MEMORY"},
		{"wrap256", [][]byte{one, zero, top}, "OUT_OF_MEMORY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var code []byte
			for _, arg := range tc.args {
				code = append(code, byte(0x5f+len(arg)))
				code = append(code, arg...)
			}
			pc := len(code)
			m := priceManager(t, "nile", db.NewMemKV(), append(code, 0x5e))
			b := chainIDTrigger(t, m, 37)
			if pc == 0 {
				// Gate before stack validation, even on an empty stack.
				putMemoTestProperty(t, m.state.Properties, mcopyProposal, 0)
				priceRun(t, m, b, nil, 0x5e, 0, 100_000, 100_000, 100)
				b = chainIDTrigger(t, m, 37)
			}
			putMemoTestProperty(t, m.state.Properties, mcopyProposal, 1)
			rows, parent, depth, balance := trcState(t, m), m.Head().ID, m.db.Depth(), bal(t, m, addrA)
			dry, err := m.simulateTransaction(b.Transactions[0], chainIDPending(m))
			if err != nil || len(dry) != 1 || !bytes.Equal(parent, m.Head().ID) || depth != m.db.Depth() || !reflect.DeepEqual(rows, trcState(t, m)) {
				t.Fatalf("simulation changed state or failed: %v", err)
			}
			got := chainIDReceipt(t, m, b)
			debit := balance - bal(t, m, addrA)
			for stage, r := range []*actuator.Receipt{dry[0], got} {
				t.Logf("stage=%d result=%s fault=%d/%02x used=%d fee=%d debit=%d", stage, r.Result, r.FaultPC, r.FaultOp, r.BaseEnergy, r.Energy.EnergyFee, debit)
				if r.Result != tc.result || !r.Reverted || r.FaultPC != pc || r.FaultOp != 0x5e || len(r.Return) != 0 ||
					r.BaseEnergy != 100_000 || r.Energy.EnergyUsageTotal != 100_000 || r.Energy.EnergyFee != 10_000_000 || debit != 10_000_000 {
					t.Fatalf("want billable %s at MCOPY pc=%d", tc.result, pc)
				}
			}
		})
	}
}
