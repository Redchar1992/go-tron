package node

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"reflect"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	emptyCodeHashHex = "c5d2460186f7233c927e7db2dcc703c0e500b653ca82273b7bfad8045d85a470"
	stopCodeHashHex  = "bc36789e7a1e281436464229828f817d6612f7b477d66591ff96a9e064bcc98a"
)

func extWord(t *testing.T, h string) []byte {
	t.Helper()
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != 32 {
		t.Fatalf("invalid hash word %q: %v", h, err)
	}
	return b
}

func extQuery(operand []byte) []byte {
	code := append([]byte{0x5f + byte(len(operand))}, operand...)
	return append(code, 0x3f)
}

func extProgram(operand []byte) []byte {
	return append(extQuery(operand), 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3)
}

func extBlock(t *testing.T, m *Manager, fee int64) *core.Block {
	t.Helper()
	parent := m.Head()
	tx := chainIDTrigger(t, m, 37).Transactions[0]
	tx.RawData.FeeLimit = fee
	b := mkBlock(t, parent.Num+1, parent.ID, parent.Block.BlockHeader.RawData.Timestamp+3000, tx)
	b.BlockHeader.RawData.Version = 37
	return b
}

type extExpected struct {
	result string
	word   []byte
	units  int64
	pc     int
	op     byte
}

func extSuccess(word []byte, units int64) extExpected {
	return extExpected{result: "SUCCESS", word: word, units: units, pc: -1}
}

func extRun(t *testing.T, m *Manager, b *core.Block, want extExpected) {
	t.Helper()
	rows, depth, head, balance := trcState(t, m), m.db.Depth(), m.Head().ID, bal(t, m, addrA)
	var receipts []*actuator.Receipt
	var fees []bandwidth.Receipt
	m.SetReceiptSink(func(_ int64, rs []*actuator.Receipt) { receipts = append(receipts, rs...) })
	m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { fees = append(fees, rs...) })
	defer m.SetReceiptSink(nil)
	defer m.SetFeeReceiptSink(nil)
	dry, err := m.simulateTransaction(b.Transactions[0], chainIDPending(m))
	if err != nil || len(dry) != 1 || len(receipts)+len(fees) != 0 ||
		!bytes.Equal(m.Head().ID, head) || m.db.Depth() != depth || !reflect.DeepEqual(rows, trcState(t, m)) {
		t.Fatalf("pre-execution failed or leaked writes: %v", err)
	}
	check := func(stage string, r *actuator.Receipt, charged int64) {
		t.Helper()
		after := bal(t, m, addrA)
		t.Logf("stage=%s result=%s return=%x fault=%d/%02x reverted=%t limit=%d base=%d used=%d fee=%d balance=%d->%d slots=%d changes=%d",
			stage, r.Result, r.Return, r.FaultPC, r.FaultOp, r.Reverted, r.EnergyLimit, r.BaseEnergy,
			r.Energy.EnergyUsageTotal, r.Energy.EnergyFee, balance, after, len(r.StorageWrites), len(r.StorageChanges))
		if r.Result != want.result || !bytes.Equal(r.Return, want.word) || r.FaultPC != want.pc || r.FaultOp != want.op ||
			r.Reverted != (want.result != "SUCCESS") || r.EnergyLimit != b.Transactions[0].RawData.FeeLimit/100 ||
			r.BaseEnergy != want.units || r.Energy.EnergyUsageTotal != want.units || r.Energy.EnergyPenaltyTotal != 0 ||
			r.Energy.EnergyFee != want.units*100 || balance-after != charged ||
			len(r.StorageWrites)+len(r.StorageChanges)+len(r.Logs) != 0 {
			t.Fatalf("want %s %x pc=%d/%02x used=%d debit=%d", want.result, want.word, want.pc, want.op, want.units, charged)
		}
	}
	check("pre", dry[0], 0)
	if err := m.PushBlock(b); err != nil {
		t.Fatal(err)
	}
	if len(receipts) != 1 || len(fees) != 1 || fees[0].Fee != 0 || !bytes.Equal(m.Head().ID, historyOracle(t, b)) {
		t.Fatal("unexpected head or published receipts")
	}
	check("block", receipts[0], want.units*100)
}

// Compare the effective code/metadata/storage write set and the raw account
// of the queried address (neither fee payer nor executing frame).
func extChanges(t *testing.T, m *Manager, addr, hash []byte) func() {
	t.Helper()
	targetKey := "m/" + string(addr)
	snapshot := func() []db.KVPair {
		t.Helper()
		a, err := m.db.Scan(append([]byte("a/"), addr...))
		if err != nil {
			t.Fatal(err)
		}
		return append(isContractRows(t, m), a...)
	}
	before := snapshot()
	return func() {
		t.Helper()
		after := snapshot()
		if len(before) != len(after) {
			t.Fatal("changed cardinality of queried account or contract writes")
		}
		var initial, final []byte
		changes := 0
		for i, row := range before {
			got := after[i]
			if !bytes.Equal(row.Key, got.Key) {
				t.Fatal("different contract write-set keys")
			}
			if string(row.Key) == targetKey {
				a, b := new(core.SmartContract), new(core.SmartContract)
				if proto.Unmarshal(row.Value, a) != nil || proto.Unmarshal(got.Value, b) != nil {
					t.Fatal("corrupt contract capsule")
				}
				initial, final = a.CodeHash, b.CodeHash
				if hash != nil {
					a.CodeHash = hash
					if !proto.Equal(a, b) || bytes.Equal(row.Value, got.Value) {
						t.Fatal("did not change only the requested code_hash")
					}
					changes++
					continue
				}
			}
			if !bytes.Equal(row.Value, got.Value) {
				t.Fatalf("unexpected write %x", row.Key)
			}
		}
		if hash != nil && changes != 1 {
			t.Fatal("wanted one metadata change")
		}
		t.Logf("metadataChanges=%d prior=%x after=%x", changes, initial, final)
	}
}

func TestManagerExtCodeHashMatrix(t *testing.T) {
	for _, on := range []byte{0, 1} {
		for _, kind := range []string{"account", "stored", "lazy", "empty_code", "stored_zero_word"} {
			t.Run(fmt.Sprintf("on%d-%s", on, kind), func(t *testing.T) {
				addr := isContractTarget()
				p := newExtPoints(addr)
				p.gate(t, on)
				var meta *core.SmartContract
				prescribed := extWord(t, emptyCodeHashHex)
				delta, read := []byte(nil), "PAM" // an existing account still needs the contract lookup
				if kind != "account" {
					meta = isContractMeta(addr)
					meta.Name, meta.OriginEnergyLimit = "preserve", 123
					if kind != "empty_code" {
						p.put(t, "c", []byte{0})
						prescribed = extWord(t, stopCodeHashHex)
					}
					switch kind {
					case "stored":
						meta.CodeHash = prescribed
					case "stored_zero_word":
						prescribed = make([]byte, 32)
						meta.CodeHash = prescribed
					default:
						delta, read = prescribed, "PAMC"
					}
					p.record(t, meta)
				}
				p.account(t)
				m := shiftManager(t, p, extProgram(addr[1:]))
				b := chainIDTrigger(t, m, 37)
				if on == 0 {
					defer extChanges(t, m, addr, nil)()
					extRun(t, m, b, extExpected{result: "ILLEGAL_OPERATION", units: 100_000, pc: 21, op: 0x3f})
					p.checkTrace(t, "P")
				} else {
					defer extChanges(t, m, addr, delta)()
					extRun(t, m, b, extSuccess(prescribed, 4*3+400+3+1))
					p.checkTrace(t, read)
				}
			})
		}
	}
}

func TestManagerExtCodeHashRecords(t *testing.T) {
	for _, name := range []string{"orphan", "no-record-with-code", "stored-unrelated", "stored-short", "high-address"} {
		t.Run(name, func(t *testing.T) {
			addr := isContractTarget()
			p := newExtPoints(addr)
			p.gate(t, 1)
			p.put(t, "c", []byte{0})
			operand, out, read := addr[1:], extWord(t, stopCodeHashHex), "PAM"
			var delta []byte
			switch name {
			case "orphan":
				// A code and a metadata row alone do not prove the account exists.
				p.record(t, isContractMeta(addr))
				out, read = priceWord(0), "PA"
			case "no-record-with-code":
				p.account(t)
				out = extWord(t, emptyCodeHashHex)
			default:
				p.account(t)
				meta := isContractMeta(addr)
				switch name {
				case "stored-unrelated":
					out = bytes.Repeat([]byte{0x56}, 32)
					meta.CodeHash = out // do not recompute even if different from code
				case "stored-short":
					out, meta.CodeHash = priceWord(7), []byte{7}
				case "high-address":
					operand = append(bytes.Repeat([]byte{0xa5}, 12), addr[1:]...)
					delta, read = out, "PAMC"
				}
				p.record(t, meta)
			}
			m := shiftManager(t, p, extProgram(operand))
			t.Logf("operand=%x normalized=%x", operand, addr)
			defer extChanges(t, m, addr, delta)()
			extRun(t, m, chainIDTrigger(t, m, 37), extSuccess(out, 416))
			p.checkTrace(t, read)
		})
	}
}

func TestManagerExtCodeHashCreate(t *testing.T) {
	m := shiftManager(t, db.NewMemKV(), []byte{0})
	putMemoTestProperty(t, m.state.Properties, shiftProposal, 1)
	putMemoTestProperty(t, m.state.Properties, "ALLOW_TVM_COMPATIBLE_EVM", 0)
	code := []byte{0x30, 0x3f, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3}
	tx := activationContract(t, core.Transaction_Contract_CreateSmartContract, &core.CreateSmartContract{
		OwnerAddress: addrA,
		NewContract:  &core.SmartContract{OriginAddress: addrA, ConsumeUserResourcePercent: 100, Bytecode: code},
	})
	parent := m.Head()
	ms := parent.Block.BlockHeader.RawData.Timestamp
	tx.RawData.Timestamp, tx.RawData.Expiration, tx.RawData.FeeLimit = ms, ms+60_000, 10_000_000
	b := mkBlock(t, parent.Num+1, parent.ID, ms+3000, tx)
	b.BlockHeader.RawData.Version = 37
	before := isContractRows(t, m)
	// The constructor sees its provisional record and no installed runtime.
	want := extWord(t, emptyCodeHashHex)
	extRun(t, m, b, extSuccess(want, 2+400+9+4+32*200))
	addr := isContractCreateAddr(tx, addrA)
	checkISContractCreatedRows(t, m, before, addr, want)
	meta, err := m.state.Contracts.GetMetadata(addr)
	if err != nil || !bytes.Equal(meta.GetCodeHash(), crypto.Keccak256(want)) {
		t.Fatal("code deposit did not supersede the provisional empty-code hash")
	}
	t.Logf("deposited=%x txid=%x codeHash=%x", addr, actuator.TxID(tx), meta.CodeHash)
}

func TestManagerExtCodeHashStorageKey(t *testing.T) {
	for _, tc := range []struct {
		name         string
		storage, key int64
		code         []byte
		hash         string
		write        bool
	}{
		{"99 alone", 1, 0, nil, emptyCodeHashHex, true},
		{"102 absent code", 0, 1, nil, emptyCodeHashHex, false},
		{"both empty code", 1, 1, []byte{}, emptyCodeHashHex, false},
		{"102 STOP", 0, 1, []byte{0}, stopCodeHashHex, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := isContractTarget()
			p := newExtPoints(addr)
			p.gate(t, 1)
			p.account(t)
			p.record(t, isContractMeta(addr))
			if tc.code != nil {
				p.put(t, "c", tc.code)
			}
			m := shiftManager(t, p, extProgram(addr[1:]))
			for prop, v := range map[string]int64{"ALLOW_OPTIMIZE_TVM_STORAGE": tc.storage, "ALLOW_OPTIMIZE_TVM_STORAGE_KEY": tc.key} {
				if err := m.state.Properties.PutInt64([]byte(prop), v); err != nil {
					t.Fatal(err)
				}
			}
			word := extWord(t, tc.hash)
			var delta []byte
			if tc.write {
				delta = word
			}
			check := extChanges(t, m, addr, delta)
			extRun(t, m, chainIDTrigger(t, m, 37), extSuccess(word, 416))
			check()
		})
	}
}
