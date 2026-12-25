package node

import (
	"bytes"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// Advance an empty block to give both the pending and canonical runs the
// same memory-cost schedule. All callers are unstaked and use free bandwidth.
func priceManager(t *testing.T, net string, kv db.KV, code []byte) *Manager {
	t.Helper()
	root, _ := chainIDRoot(t, net)
	m := NewManager(db.NewDatabase(kv), 0)
	if err := m.Start(root); err != nil {
		t.Fatal(err)
	}
	seedChainIDContract(t, m, code)
	for _, key := range []string{"FREE_NET_LIMIT", "PUBLIC_NET_LIMIT"} {
		putMemoTestProperty(t, m.state.Properties, key, 100_000)
	}
	first := mkBlock(t, 1, m.Head().ID, root.BlockHeader.RawData.Timestamp+3000)
	first.BlockHeader.RawData.Version = 37
	if err := m.PushBlock(first); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestManagerVMPriceChanges(t *testing.T) {
	// Return GASPRICE and BASEFEE in consecutive words; BASEFEE is at PC 4.
	code := []byte{0x3a, 0x60, 0, 0x52, 0x48, 0x60, 32, 0x52, 0x60, 64, 0x60, 0, 0xf3}
	for _, net := range []string{"mainnet", "nile"} {
		t.Run(net, func(t *testing.T) {
			m := priceManager(t, net, db.NewMemKV(), code)
			for _, step := range []struct {
				cv                             int32
				compat, london, raw, gas, rate int64
			}{
				{1, 1, 1, 420, 420, 420},
				{1, 0, 1, 337, 0, 337},
				{2, 1, 1, 10, 0, 10},
				{1, 1, 1, 0, 0, 100},
				{1, 1, 1, -1, -1, 100}, // synthetic long; Java pads only the low eight bytes
				{1, 1, 0, 100, 100, 100},
				{1, 1, 1, 100, 100, 100},
			} {
				priceMetadata(t, m, addrC, step.cv)
				priceParams(t, m, step.compat, step.london, step.raw)
				b := chainIDTrigger(t, m, 37)
				if step.london == 0 {
					priceRun(t, m, b, nil, 0x48, 4, 100_000, 100_000, step.rate)
					continue
				}
				// 2 x (2 opcode + 3 PUSH1 + 1 MSTORE + 3 expansion) + 6.
				want := append(priceWord(step.gas), priceWord(step.raw)...)
				priceRun(t, m, b, want, 0, -1, 24, 24, step.rate)
			}
		})
	}
}

// Discard the CALL-family status and return its output. Missing historical
// input must not silently look like a catchable VM exception returning zero.
func priceCall(op byte) []byte {
	c := []byte{0x60, 32, 0x60, 0, 0x60, 0, 0x60, 0}
	if op == 0xf1 || op == 0xf2 {
		c = append(c, 0x60, 0)
	}
	c = append(c, 0x73)
	c = append(c, addrB[1:]...)
	return append(c, 0x61, 1, 0, op, 0x50, 0x60, 32, 0x60, 0, 0xf3)
}

func TestManagerVMPriceCalls(t *testing.T) {
	for _, tc := range []struct {
		name               string
		call, op           byte
		parent, child      int32
		london, want, used int64
	}{
		{"call", 0xf1, 0x3a, 0, 1, 0, 420, 87},
		{"callcode", 0xf2, 0x3a, 1, 0, 1, 0, 87},
		{"delegate", 0xf4, 0x3a, 0, 1, 0, 420, 84},
		{"static", 0xfa, 0x3a, 1, 0, 0, 0, 84},
		{"base-no-version", 0xf4, 0x48, 1, -1, 1, 420, 84},
		{"base-disabled-caught", 0xf1, 0x48, 0, -1, 0, 0, 328},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := priceManager(t, "nile", db.NewMemKV(), priceCall(tc.call))
			priceMetadata(t, m, addrC, tc.parent)
			if tc.child >= 0 {
				priceMetadata(t, m, addrB, tc.child)
			}
			if err := m.state.Contracts.PutCode(addrB, priceCode(tc.op)); err != nil {
				t.Fatal(err)
			}
			priceParams(t, m, 1, tc.london, 420)
			// 7 (or 6) PUSH + 40 CALL + 3 memory + 2 POP + 6 return
			// operands + 15 child (or all 256 forwarded units on a fault).
			priceRun(t, m, chainIDTrigger(t, m, 37), priceWord(tc.want), 0, -1, tc.used, tc.used, 420)
		})
	}
}

func TestManagerVMPriceCaughtFaultMemory(t *testing.T) {
	for _, size := range []byte{0, 32} {
		c := priceCall(0xf1)
		c[1] = size
		// After POP, record MSIZE in the output before RETURN. The charged
		// output range exists even though the disabled child returned nothing.
		c = append(c[:len(c)-5], 0x59, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3)
		m := priceManager(t, "nile", db.NewMemKV(), c)
		if err := m.state.Contracts.PutCode(addrB, priceCode(0x48)); err != nil {
			t.Fatal(err)
		}
		priceParams(t, m, 0, 0, 100)
		// One expansion only, whether paid by CALL (32) or MSTORE (0).
		priceRun(t, m, chainIDTrigger(t, m, 37), priceWord(int64(size)), 0, -1, 334, 334, 100)
	}
}

func rejectPriceInput(t *testing.T, m *Manager, b *core.Block, reason string) {
	t.Helper()
	before, depth, parent := trcState(t, m), m.db.Depth(), m.Head().ID
	m.SetFeeReceiptSink(func(int64, []bandwidth.Receipt) { t.Error("published rejected fee") })
	m.SetReceiptSink(func(int64, []*actuator.Receipt) { t.Error("published rejected VM result") })
	defer m.SetFeeReceiptSink(nil)
	defer m.SetReceiptSink(nil)
	for i, run := range []func() error{
		func() error { return m.preExecuteTransaction(b.Transactions[0], chainIDPending(m)) },
		func() error { return m.PushBlock(b) },
	} {
		err := run()
		t.Logf("stage=%d rejected: %v", i, err)
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected %s", reason)
		}
		if !reflect.DeepEqual(before, trcState(t, m)) || !bytes.Equal(parent, m.Head().ID) || m.db.Depth() != depth || m.khaos.Contains(mustBlockID(b)) {
			t.Fatal("rejected input changed ledger")
		}
	}
}

func TestManagerVMPriceEvidence(t *testing.T) {
	// Emulate only checkpoint point reads, never signed header admission.
	for _, tc := range []struct {
		name string
		op   byte
		key  string
	}{
		{"gas", 0x3a, "ALLOW_TVM_COMPATIBLE_EVM"},
		{"base", 0x48, "ALLOW_TVM_LONDON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			points := &chainIDPoints{KV: db.NewMemKV()}
			m := priceManager(t, "mainnet", points, priceCode(tc.op))
			b := chainIDTrigger(t, m, 37)
			k := "p/" + tc.key
			rejectPriceInput(t, m, b, "missing "+tc.key)
			points.unavailable = k
			rejectPriceInput(t, m, b, "uncaptured historical point")
			points.unavailable = ""
			if err := m.db.Put([]byte(k), []byte{1}); err != nil {
				t.Fatal(err)
			}
			rejectPriceInput(t, m, b, "want 8 bytes")
			putMemoTestProperty(t, m.state.Properties, tc.key, 2)
			rejectPriceInput(t, m, b, "invalid "+tc.key)
			putMemoTestProperty(t, m.state.Properties, tc.key, 1)
			if tc.op == 0x3a {
				rejectPriceInput(t, m, b, "contract metadata")
				priceMetadata(t, m, addrC, 1)
			}
			rejectPriceInput(t, m, b, "missing ENERGY_FEE")
			if err := m.db.Put([]byte("p/ENERGY_FEE"), []byte{1}); err != nil {
				t.Fatal(err)
			}
			rejectPriceInput(t, m, b, "want 8 bytes")
			putMemoTestProperty(t, m.state.Properties, "ENERGY_FEE", 337)
			memoryReject(t, m, b, "opcode=0x52 pc=3", "checkpoint: missing "+memoryProposal)
			putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
			// The unrelated proposal is still absent, and BASEFEE has no metadata.
			// 2 + 9 + 3 + 1 = 15 energy at 337 SUN/energy.
			priceRun(t, m, b, priceWord(337), 0, -1, 15, 15, 337)
		})
	}
	t.Run("ignored-delegate-failure", func(t *testing.T) {
		m := priceManager(t, "nile", db.NewMemKV(), priceCall(0xf4))
		priceParams(t, m, 1, 0, 100)
		priceMetadata(t, m, addrC, 0)
		if err := m.state.Contracts.PutCode(addrB, priceCode(0x3a)); err != nil {
			t.Fatal(err)
		}
		b := chainIDTrigger(t, m, 37)
		rejectPriceInput(t, m, b, "GASPRICE: missing")
		other, err := m.db.Get(append([]byte("m/"), addrC...))
		if err != nil {
			t.Fatal(err)
		}
		if err := m.db.Put(append([]byte("m/"), addrB...), other); err != nil {
			t.Fatal(err)
		}
		rejectPriceInput(t, m, b, "mismatched contract metadata")
		priceMetadata(t, m, addrB, 1)
		priceRun(t, m, b, priceWord(100), 0, -1, 84, 84, 100)
	})
	t.Run("dead-immediates", func(t *testing.T) {
		m := priceManager(t, "nile", &chainIDPoints{KV: db.NewMemKV()}, []byte{0x61, 0x48, 0x3a, 0x50, 0})
		putMemoTestProperty(t, m.state.Properties, "ENERGY_FEE", 420)
		priceRun(t, m, chainIDTrigger(t, m, 37), nil, 0, -1, 5, 5, 420)
	})
	t.Run("legacy-billing-only", func(t *testing.T) {
		m := priceManager(t, "nile", db.NewMemKV(), priceCode(0x3a))
		provider, err := replay.NewMapProvider(&replay.PreState{Accounts: map[string]replay.PreAccount{
			hex.EncodeToString(addrC): {Contract: &replay.PreContract{OriginAddress: hex.EncodeToString(addrA), ConsumeUserResourcePercent: 100}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		m.SetStateProvider(provider)
		priceParams(t, m, 1, 0, 100)
		b := chainIDTrigger(t, m, 37)
		rejectPriceInput(t, m, b, "contract metadata")
		// The actual persisted zero-version capsule is positive evidence.
		priceMetadata(t, m, addrC, 0)
		priceRun(t, m, b, priceWord(0), 0, -1, 15, 15, 100)
	})
}
