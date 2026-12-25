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
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Synthetic KV with the point-read marker only. An absent row and an
// unavailable read are different. No real checkpoint or historical defaults.
type memoryPoints struct {
	*chainIDPoints
	reads int
	fault error
}

func (p *memoryPoints) Get(k []byte) ([]byte, error) {
	switch string(k) {
	case "p/" + memoryProposal:
		p.reads++
		if p.fault != nil {
			return nil, p.fault
		}
	case "p/ALLOW_ENERGY_ADJUSTMENT":
		return nil, errors.New("unrelated proposal read")
	}
	return p.chainIDPoints.Get(k)
}

func memoryBase(t *testing.T, on byte) *memoryPoints {
	t.Helper()
	p := &memoryPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}}
	if err := p.KV.Put([]byte("p/"+memoryProposal), []byte{0, 0, 0, 0, 0, 0, 0, on}); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestManagerMemoryTierSteps(t *testing.T) {
	// Base includes pushes at 3, POP at 2 and expansion f(w)=3w+w*w/512.
	// A one-byte store at 31 fits one word; a full store at 1 needs two.
	for _, tc := range []struct {
		name              string
		code              []byte
		base, count, word int64
	}{
		{"mload", []byte{0x60, 0, 0x51, 0x50, 0x60, 32, 0x60, 0, 0xf3}, 14, 1, 0},
		{"mstore", []byte{0x60, 42, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3}, 15, 1, 42},
		{"mstore8", []byte{0x60, 42, 0x60, 31, 0x53, 0x60, 32, 0x60, 0, 0xf3}, 15, 1, 42},
		{"load-cross", []byte{0x60, 1, 0x51, 0x50, 0x60, 32, 0x60, 0, 0xf3}, 17, 1, 0},
		{"store-cross", []byte{0x60, 42, 0x60, 1, 0x52, 0x60, 32, 0x60, 1, 0xf3}, 18, 1, 42},
		{"byte-cross", []byte{0x60, 42, 0x60, 32, 0x53, 0x60, 32, 0x60, 1, 0xf3}, 18, 1, 42},
		{"word33", []byte{0x60, 42, 0x61, 4, 0, 0x52, 0x60, 32, 0x61, 4, 0, 0xf3}, 113, 1, 42},
		{"twice", append(memoryProgram()[:14], memoryProgram()...), 43, 6, 42},
	} {
		for _, on := range []byte{0, 1} {
			t.Run(fmt.Sprintf("%s-%d", tc.name, on), func(t *testing.T) {
				p := memoryBase(t, on)
				m := priceManager(t, "mainnet", p, tc.code)
				used := tc.base + tc.count*int64(on)
				priceRun(t, m, chainIDTrigger(t, m, 23), priceWord(tc.word), 0, -1, used, used, 100)
				if p.reads != 2 {
					t.Fatalf("pre+block reads=%d", p.reads)
				}
			})
		}
	}
}

func TestManagerMemoryTierSwitch(t *testing.T) {
	m := priceManager(t, "nile", db.NewMemKV(), memoryProgram())
	for _, v := range []struct {
		version int32
		on      int64
	}{{23, 1}, {37, 0}, {24, 1}, {23, 0}} {
		putMemoTestProperty(t, m.state.Properties, memoryProposal, v.on)
		putMemoTestProperty(t, m.state.Properties, "ALLOW_ENERGY_ADJUSTMENT", 1-v.on)
		used := 26 + 3*v.on
		priceRun(t, m, chainIDTrigger(t, m, v.version), priceWord(42), 0, -1, used, used, 100)
	}
}

func TestManagerMemoryTierPresets(t *testing.T) {
	// Only local worlds without the property retain the version schedule.
	m := priceManager(t, "mainnet", db.NewMemKV(), memoryProgram())
	priceRun(t, m, chainIDTrigger(t, m, 23), priceWord(42), 0, -1, 29, 26, 100)
	priceRun(t, m, chainIDTrigger(t, m, 24), priceWord(42), 0, -1, 26, 29, 100)
	// PUSH data, dead instructions and RETURN expansion do not use this proposal.
	p := &memoryPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}, fault: errors.New("unnecessary memory point")}
	code := []byte{0x62, 0x51, 0x52, 0x53, 0x50, 0x60, 32, 0x60, 0, 0xf3, 0x51, 0x52, 0x53}
	m = priceManager(t, "nile", p, code)
	priceRun(t, m, chainIDTrigger(t, m, 37), priceWord(0), 0, -1, 14, 14, 100)
	if p.reads != 0 {
		t.Fatal("unexecuted instruction caused a memory proposal read")
	}
}

func memoryReject(t *testing.T, m *Manager, b *core.Block, where, reason string) {
	t.Helper()
	rows, tip, depth := trcState(t, m), m.Head().ID, m.db.Depth()
	m.SetReceiptSink(func(int64, []*actuator.Receipt) { t.Error("published VM receipt") })
	m.SetFeeReceiptSink(func(int64, []bandwidth.Receipt) { t.Error("published fees") })
	defer m.SetReceiptSink(nil)
	defer m.SetFeeReceiptSink(nil)
	for i, run := range []func() error{
		func() error { return m.preExecuteTransaction(b.Transactions[0], chainIDPending(m)) },
		func() error { return m.PushBlock(b) },
	} {
		err := run()
		t.Logf("stage=%d rejected: %v", i, err)
		if err == nil || !strings.Contains(err.Error(), where) || !strings.Contains(err.Error(), memoryProposal) || !strings.Contains(err.Error(), reason) {
			t.Fatalf("want %s: %s", where, reason)
		}
		if !reflect.DeepEqual(rows, trcState(t, m)) || !bytes.Equal(tip, m.Head().ID) || depth != m.db.Depth() || m.khaos.Contains(mustBlockID(b)) {
			t.Fatal("input rejection leaked state or block")
		}
	}
}

func TestManagerMemoryTierRequiredPoints(t *testing.T) {
	// The outer CALL drops its success bit. An uncaptured input in its
	// child still invalidates the observation, not merely that child.
	p := &memoryPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}}
	m := priceManager(t, "nile", p, priceCall(0xf1))
	selfBalanceSeed(t, m, addrB, 500)
	if err := m.state.Contracts.PutCode(addrB, memoryProgram()); err != nil {
		t.Fatal(err)
	}
	b := chainIDTrigger(t, m, 37)
	const where = "opcode=0x52 pc=4"
	memoryReject(t, m, b, where, "checkpoint: missing")
	p.unavailable = "p/" + memoryProposal
	memoryReject(t, m, b, where, "uncaptured historical point")
	p.unavailable = ""
	p.fault = errors.New("controlled I/O failure")
	memoryReject(t, m, b, where, p.fault.Error())
	p.fault = nil
	if err := m.db.Put([]byte("p/"+memoryProposal), []byte{1}); err != nil {
		t.Fatal(err)
	}
	memoryReject(t, m, b, where, "want 8 bytes")
	for _, bad := range []int64{-1, 2} {
		putMemoTestProperty(t, m.state.Properties, memoryProposal, bad)
		memoryReject(t, m, b, where, "invalid "+memoryProposal)
	}
	putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
	priceRun(t, m, b, priceWord(42), 0, -1, 101, 101, 100)
	for _, tc := range []struct {
		code  []byte
		where string
	}{
		{[]byte{0x60, 0, 0x51, 0x50, 0}, "opcode=0x51 pc=2"},
		{[]byte{0x60, 1, 0x60, 0, 0x53, 0}, "opcode=0x53 pc=4"},
	} {
		m := priceManager(t, "mainnet", &chainIDPoints{KV: db.NewMemKV()}, tc.code)
		memoryReject(t, m, chainIDTrigger(t, m, 23), tc.where, "checkpoint: missing")
	}
}

func TestManagerMemoryTierNested(t *testing.T) {
	for _, on := range []byte{0, 1} {
		for _, revert := range []bool{false, true} {
			t.Run(fmt.Sprintf("tier%d-revert%t", on, revert), func(t *testing.T) {
				// Forward 111 SUN and place the CALL result after its payload.
				outer := priceCall(0xf1)
				outer[9] = 111
				outer = append(outer[:len(outer)-6], 0x60, 32, 0x52, 0x60, 64, 0x60, 0, 0xf3)
				p := memoryBase(t, on)
				m := priceManager(t, "nile", p, outer)
				selfBalanceSeed(t, m, addrC, 300)
				selfBalanceSeed(t, m, addrB, 500)
				child := memoryProgram()
				ok, c, b := int64(1), int64(189), int64(611)
				if revert {
					child[len(child)-1] = 0xfd
					ok, c, b = 0, 300, 500
				}
				if err := m.state.Contracts.PutCode(addrB, child); err != nil {
					t.Fatal(err)
				}
				// Parent: 21 pushes + 40 + 3 + 9000 - 2300 + 3 + 3 + 6.
				// Child: 26. One parent and three child adjustments.
				used := int64(6776+26) + 4*int64(on)
				priceRun(t, m, chainIDTrigger(t, m, 37), append(priceWord(42), priceWord(ok)...), 0, -1, used, used, 100)
				gotC, gotB := bal(t, m, addrC), bal(t, m, addrB)
				t.Logf("C=%d B=%d proposalReads=%d", gotC, gotB, p.reads)
				if gotC != c || gotB != b || p.reads != 2 {
					t.Fatal("value rollback or snapshot mismatch")
				}
			})
		}
	}
}
