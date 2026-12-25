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

const selfIstanbul = "ALLOW_TVM_ISTANBUL"

// A point-read substitute, not a signed checkpoint. Count base lookups so
// a second read per opcode/frame cannot masquerade as a shared snapshot.
type selfPoints struct {
	*chainIDPoints
	reads [3]int
}

func (p *selfPoints) Get(k []byte) ([]byte, error) {
	switch string(k) {
	case "p/" + selfIstanbul:
		p.reads[0]++
	case "p/ALLOW_TVM_COMPATIBLE_EVM":
		p.reads[1]++
	case "p/ALLOW_OPTIMIZED_RETURN_VALUE_OF_CHAIN_ID":
		p.reads[2]++
	}
	return p.chainIDPoints.Get(k)
}

func TestManagerSelfBalanceSharedProposal(t *testing.T) {
	for _, net := range []string{"nile", "mainnet"} {
		run := func(t *testing.T, tier int64) {
			root, id := chainIDRoot(t, net)
			p := &selfPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}}
			m := NewManager(db.NewDatabase(p), 0)
			if err := m.Start(root); err != nil {
				t.Fatal(err)
			}
			// SELF; CHAINID; SELF. 5+2+5 opcodes, 15 for pushes,
			// 9 expansion, zero or three MSTORE surcharges.
			code := []byte{0x47, 0x60, 0, 0x52, 0x46, 0x60, 32, 0x52, 0x47, 0x60, 64, 0x52, 0x60, 96, 0x60, 0, 0xf3}
			seedChainIDContract(t, m, code)
			selfBalanceSeed(t, m, addrC, 1_234_567)
			putChainIDFlags(t, m, 1, 0, 0)
			putMemoTestProperty(t, m.state.Properties, "ENERGY_FEE", 100)
			b := chainIDTrigger(t, m, 37)
			p.reads = [3]int{}
			memoryReject(t, m, b, "opcode=0x52 pc=3", "checkpoint: missing "+memoryProposal)
			// The first store fails before either CHAINID formatting flag.
			if p.reads != [3]int{2, 0, 0} {
				t.Fatalf("missing-tier proposal reads %v", p.reads)
			}
			t.Logf("missing-tier proposal reads=%v", p.reads)
			putMemoTestProperty(t, m.state.Properties, memoryProposal, tier)
			p.reads = [3]int{}
			want := append(priceWord(1_234_567), id...)
			want = append(want, priceWord(1_234_567)...)
			used := 5 + 2 + 5 + 15 + 9 + 3*tier
			priceRun(t, m, b, want, 0, -1, used, used, 100)
			if p.reads != [3]int{2, 2, 2} {
				t.Fatalf("pre+block proposal reads %v", p.reads)
			}
			t.Logf("pre+block proposal reads=%v", p.reads)
			// Change the same proposal in the next parent. Disabled
			// instructions must fault at the first opcode, in either order.
			putMemoTestProperty(t, m.state.Properties, selfIstanbul, 0)
			priceRun(t, m, chainIDTrigger(t, m, 37), nil, 0x47, 0, 100_000, 100_000, 100)
			code[0], code[4] = code[4], code[0]
			if err := m.state.Contracts.PutCode(addrC, code); err != nil {
				t.Fatal(err)
			}
			priceRun(t, m, chainIDTrigger(t, m, 37), nil, 0x46, 0, 100_000, 100_000, 100)
			putChainIDFlags(t, m, 1, 0, 1)
			selfBalanceSeed(t, m, addrC, 0)
			want = make([]byte, 96)
			copy(want[28:32], id[28:])
			// The same explicit memory tier applies after changing version.
			priceRun(t, m, chainIDTrigger(t, m, 18), want, 0, -1, used, used, 100)
		}
		t.Run(net+"/tier-0", func(t *testing.T) { run(t, 0) })
		t.Run(net+"/tier-1", func(t *testing.T) { run(t, 1) })
	}
}

func selfReject(t *testing.T, m *Manager, b *core.Block, reason string) {
	t.Helper()
	rows, depth, head := trcState(t, m), m.db.Depth(), m.Head().ID
	m.SetReceiptSink(func(int64, []*actuator.Receipt) { t.Error("published failed VM result") })
	m.SetFeeReceiptSink(func(int64, []bandwidth.Receipt) { t.Error("published failed fee result") })
	defer m.SetReceiptSink(nil)
	defer m.SetFeeReceiptSink(nil)
	for i, run := range []func() error{
		func() error { return m.preExecuteTransaction(b.Transactions[0], chainIDPending(m)) },
		func() error { return m.PushBlock(b) },
	} {
		err := run()
		t.Logf("stage=%d rejected: %v", i, err)
		if err == nil || !strings.Contains(err.Error(), "SELFBALANCE pc=0") || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected SELFBALANCE input rejection for %s", reason)
		}
		if !bytes.Equal(m.Head().ID, head) || m.db.Depth() != depth || !reflect.DeepEqual(rows, trcState(t, m)) || m.khaos.Contains(mustBlockID(b)) {
			t.Fatal("failed observation changed ledger, head or fork tree")
		}
	}
}

func TestManagerSelfBalanceRequiredPoints(t *testing.T) {
	p := &selfPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}}
	// No genesis ID or chain-ID return flags are available. The CALL
	// wrapper discards its status, so input errors must survive the child.
	m := NewManager(db.NewDatabase(p), 0)
	if err := m.Start(historyBlock(t, 7, make([]byte, 32), 7000)); err != nil {
		t.Fatal(err)
	}
	seedChainIDContract(t, m, priceCall(0xf1))
	selfBalanceSeed(t, m, addrB, 567)
	if err := m.state.Contracts.PutCode(addrB, priceCode(0x47)); err != nil {
		t.Fatal(err)
	}
	b := chainIDTrigger(t, m, 37)
	key := "p/" + selfIstanbul
	selfReject(t, m, b, "missing "+selfIstanbul)
	p.unavailable = key
	selfReject(t, m, b, "uncaptured historical point")
	p.unavailable = ""
	if err := m.db.Put([]byte(key), []byte{1}); err != nil {
		t.Fatal(err)
	}
	selfReject(t, m, b, "want 8 bytes")
	for _, n := range []int64{-1, 2} {
		putMemoTestProperty(t, m.state.Properties, selfIstanbul, n)
		selfReject(t, m, b, "invalid "+selfIstanbul)
	}
	putMemoTestProperty(t, m.state.Properties, selfIstanbul, 1)
	row := append([]byte("a/"), addrB...)
	p.unavailable = string(row)
	selfReject(t, m, b, "uncaptured historical point")
	p.unavailable = ""
	if err := m.db.Put(row, []byte{0xff}); err != nil {
		t.Fatal(err)
	}
	selfReject(t, m, b, "invalid wire-format")
	if err := m.db.Put(row, enc(t, &core.Account{Address: addrC, Balance: 567})); err != nil {
		t.Fatal(err)
	}
	selfReject(t, m, b, "account address mismatch")
	if err := m.db.Delete(row); err != nil {
		t.Fatal(err)
	}
	selfReject(t, m, b, db.ErrNotFound.Error())
	selfBalanceSeed(t, m, addrB, 567)
	memoryReject(t, m, b, "opcode=0x52 pc=3", "checkpoint: missing "+memoryProposal)
	putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
	// 72 in the CALL wrapper, 5 + 9 + 3 + 1 in the child.
	priceRun(t, m, b, priceWord(567), 0, -1, 90, 90, 100)
	// A real disabled child is catchable. Its complete 256-unit budget
	// is spent; the parent still succeeds, unlike a missing proposal.
	putMemoTestProperty(t, m.state.Properties, selfIstanbul, 0)
	priceRun(t, m, chainIDTrigger(t, m, 37), priceWord(0), 0, -1, 328, 328, 100)
	if p.reads[1] != 0 || p.reads[2] != 0 {
		t.Fatalf("chain-ID-only reads: %v", p.reads)
	}
	t.Logf("strict point substitute reads=%v", p.reads)
}

func TestManagerSelfBalancePresets(t *testing.T) {
	// A local store without the proposal retains the diagnostic version
	// preset. A checkpoint cannot infer it, even for the same version.
	m := priceManager(t, "nile", db.NewMemKV(), priceCode(0x47))
	selfBalanceSeed(t, m, addrC, 412)
	priceRun(t, m, chainIDTrigger(t, m, 37), priceWord(412), 0, -1, 18, 18, 100)
	root, _ := chainIDRoot(t, "mainnet")
	m = NewManager(db.NewDatabase(db.NewMemKV()), 0)
	if err := m.Start(root); err != nil {
		t.Fatal(err)
	}
	seedChainIDContract(t, m, priceCode(0x47))
	priceRun(t, m, chainIDTrigger(t, m, 18), nil, 0x47, 0, 100_000, 100_000, 100)
	p := &selfPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV(), unavailable: "p/" + selfIstanbul}}
	m = priceManager(t, "nile", p, []byte{0x60, 0x47, 0x50, 0, 0x47})
	priceRun(t, m, chainIDTrigger(t, m, 37), nil, 0, -1, 5, 5, 100)
	if p.reads != [3]int{} {
		t.Fatalf("PUSH or unreachable opcode triggered reads: %v", p.reads)
	}
}

func TestManagerSelfBalanceOpening(t *testing.T) {
	empty, err := replay.NewMapProvider(&replay.PreState{})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("historical", func(t *testing.T) {
		m := priceManager(t, "nile", db.NewMemKV(), priceCode(0x47))
		if err := m.db.Delete(append([]byte("a/"), addrC...)); err != nil {
			t.Fatal(err)
		}
		m.SetStateProvider(empty)
		b := chainIDTrigger(t, m, 37)
		selfReject(t, m, b, db.ErrNotFound.Error())
		provider, err := replay.NewMapProvider(&replay.PreState{Accounts: map[string]replay.PreAccount{
			hex.EncodeToString(addrC): {Balance: 4321},
		}})
		if err != nil {
			t.Fatal(err)
		}
		m.SetStateProvider(provider)
		priceRun(t, m, b, priceWord(4321), 0, -1, 18, 18, 100)
	})
	t.Run("constructor", func(t *testing.T) {
		// For a new address an observed absence is a valid starting
		// balance, whereas a partial historical map proves nothing.
		m := priceManager(t, "nile", db.NewMemKV(), []byte{0})
		tx := activationContract(t, core.Transaction_Contract_CreateSmartContract, &core.CreateSmartContract{
			OwnerAddress: addrA, NewContract: &core.SmartContract{OriginAddress: addrA,
				ConsumeUserResourcePercent: 100, Bytecode: priceCode(0x47)},
		})
		head := m.Head()
		ms := head.Block.BlockHeader.RawData.Timestamp
		tx.RawData.Timestamp, tx.RawData.Expiration, tx.RawData.FeeLimit = ms, ms+60_000, 10_000_000
		b := historyBlock(t, 2, head.ID, ms+3000, tx)
		m.SetStateProvider(empty)
		selfReject(t, m, b, db.ErrNotFound.Error())
		p := &chainIDPoints{KV: db.NewMemKV()}
		fresh := priceManager(t, "nile", p, []byte{0})
		putChainIDFlags(t, fresh, 1, 0, 0)
		memoryReject(t, fresh, b, "opcode=0x52 pc=3", "checkpoint: missing "+memoryProposal)
		putMemoTestProperty(t, fresh.state.Properties, memoryProposal, 1)
		// 18 for the constructor + 32 * 200 for the returned code.
		r := priceRun(t, fresh, b, priceWord(0), 0, -1, 6418, 6418, 100)
		if got := bal(t, fresh, r.ContractAddress); got != 0 {
			t.Fatalf("fresh balance %d", got)
		}
	})
}
