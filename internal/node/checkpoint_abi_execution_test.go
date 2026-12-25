package node

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type strictABIView struct {
	*extPoints
	observed   map[string]bool
	applied    map[string]db.Mutation
	failApply  bool
	applyCalls int
}

func newStrictABIView(addr []byte) *strictABIView {
	return &strictABIView{extPoints: newExtPoints(addr), observed: map[string]bool{}}
}

func (*strictABIView) CheckpointView() {}

func (p *strictABIView) Get(k []byte) ([]byte, error) {
	if bytes.HasPrefix(k, []byte("abi/")) && !p.observed[string(k)] {
		if string(k[4:]) == string(p.addr) {
			p.trace = append(p.trace, 'B')
		}
		return nil, fmt.Errorf("unknown checkpoint point abi:%x", k[4:])
	}
	return p.extPoints.Get(k)
}

func (p *strictABIView) Apply(rows []db.Mutation) error {
	p.applyCalls++
	if p.failApply {
		return errors.New("synthetic atomic batch refusal")
	}
	if err := p.KV.(db.AtomicKV).Apply(rows); err != nil {
		return err
	}
	p.applied = make(map[string]db.Mutation, len(rows))
	for _, m := range rows {
		p.applied[string(m.Key)] = m
	}
	return nil
}

func abiLegacyMeta(t *testing.T, addr []byte, embedded bool) *core.SmartContract {
	t.Helper()
	m := isContractMeta(addr)
	m.Name = "legacy hash capsule"
	m.ProtoReflect().SetUnknown([]byte{0xa0, 0x06, 1})
	if embedded {
		m.Abi = new(core.SmartContract_ABI)
		if err := proto.Unmarshal([]byte{0x0a, 0, 0x18, 7}, m.Abi); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func TestManagerCheckpointABIBatch(t *testing.T) {
	for _, tc := range []struct {
		name     string
		present  bool
		raw      []byte
		embedded bool
		want     []byte
	}{
		{"existing_empty", true, []byte{}, true, []byte{}},
		{"existing_nonempty", true, []byte{0x0a, 0}, true, []byte{0x0a, 0}},
		{"proved_absent", false, nil, false, []byte{}},
		{"proved_absent_legacy_ABI", false, nil, true, []byte{0x0a, 0, 0x18, 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := isContractTarget()
			ak, mk := "abi/"+string(addr), "m/"+string(addr)
			p := newStrictABIView(addr)
			p.lazy(t)
			meta := abiLegacyMeta(t, addr, tc.embedded)
			p.record(t, meta)
			p.observed[ak] = true
			if tc.present {
				p.put(t, "abi", tc.raw)
			}
			m := shiftManager(t, p, extProgram(addr[1:]))
			b := chainIDTrigger(t, m, 37)
			hash := extWord(t, stopCodeHashHex)
			original, err := p.KV.Get([]byte(mk))
			if err != nil {
				t.Fatal(err)
			}
			extRun(t, m, b, extSuccess(hash, 416))
			p.checkTrace(t, "PAMCB")
			if p.applyCalls != 0 {
				t.Fatal("apply escaped the revoking overlay")
			}
			// A physical batch failure must expose neither key; the same
			// staged success is then collected through one AtomicKV.Apply.
			d := m.db.Depth()
			p.failApply = true
			if err := m.db.CommitAllAtomic(nil); err == nil || err.Error() != "synthetic atomic batch refusal" ||
				m.db.Depth() != d || len(p.applied) != 0 {
				t.Fatalf("atomic failure lost the session: %v", err)
			}
			got, err := p.KV.Get([]byte(mk))
			if err != nil || !bytes.Equal(got, original) {
				t.Fatal("failed batch leaked an m/ write")
			}
			old, err := p.KV.Get([]byte(ak))
			if (err == nil) != tc.present || (!tc.present && !errors.Is(err, db.ErrNotFound)) || !bytes.Equal(old, tc.raw) {
				t.Fatalf("failed batch changed ABI: %x (%v)", old, err)
			}
			p.failApply = false
			if err := m.db.CommitAllAtomic(nil); err != nil {
				t.Fatal(err)
			}
			gotMeta, err := m.state.Contracts.GetMetadata(addr)
			wantMeta := proto.CloneOf(meta)
			wantMeta.Abi, wantMeta.CodeHash = nil, hash
			if err != nil || !proto.Equal(gotMeta, wantMeta) {
				t.Fatalf("hash, embedded ABI or contract unknown fields wrong: %v %v", gotMeta, err)
			}
			abi, err := p.KV.Get([]byte(ak))
			mw, mwOK := p.applied[mk]
			aw, awOK := p.applied[ak]
			if err != nil || !bytes.Equal(abi, tc.want) || !mwOK || mw.Delete ||
				awOK == tc.present || (awOK && (aw.Delete || !bytes.Equal(aw.Value, tc.want))) || p.applyCalls != 2 {
				t.Fatalf("incorrect batch: abi=%x %v metadataPut=%t abiPut=%t", abi, err, mwOK, awOK)
			}
			t.Logf("committed metadataPut=%t abiPut=%t abiDelete=%t abiPresent=%t abiBytes=%x calls=%d hash=%x",
				mwOK, awOK, aw.Delete, err == nil, abi, p.applyCalls, gotMeta.GetCodeHash())
		})
	}
}

func TestManagerCheckpointABIRejectRestore(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(fmt.Sprintf("nested%t", nested), func(t *testing.T) {
			addr := isContractTarget()
			p := newStrictABIView(addr)
			p.lazy(t)
			q := extProgram(addr[1:])
			code, cost := q, int64(416)
			if nested {
				code = priceCall(0xf1)
				code[len(code)-9], code[len(code)-8] = 2, 0
				cost += 72
			}
			m := shiftManager(t, p, code)
			if nested {
				selfBalanceSeed(t, m, addrB, 500)
				if err := m.state.Contracts.PutCode(addrB, q); err != nil {
					t.Fatal(err)
				}
			}
			b := chainIDTrigger(t, m, 37)
			rejectPriceInput(t, m, b, "unknown checkpoint point abi:")
			p.trace = nil
			p.observed["abi/"+string(addr)] = true
			p.fault['B'] = errors.New("controlled ABI store read failure")
			rejectPriceInput(t, m, b, "controlled ABI store read failure")
			p.trace = nil
			delete(p.fault, 'B')
			hash := extWord(t, stopCodeHashHex)
			extRun(t, m, b, extSuccess(hash, cost))
			p.checkTrace(t, "PAMCB")
			if value, err := m.db.Get(append([]byte("abi/"), addr...)); err != nil || len(value) != 0 {
				t.Fatalf("missing observed empty insert: %v", err)
			}
			t.Log("original candidate recovered with an observed missing ABI row")
		})
	}
}

func TestManagerCheckpointABIFrames(t *testing.T) {
	for _, kind := range []string{"repeat", "static", "child_revert", "top_revert"} {
		t.Run(kind, func(t *testing.T) {
			addr := isContractTarget()
			p := newStrictABIView(addr)
			p.lazy(t)
			insert := kind == "repeat" || kind == "static"
			p.observed["abi/"+string(addr)] = insert // reverted frames lack any ABI observation
			q := extProgram(addr[1:])
			code, child, lookup := append([]byte(nil), q...), []byte(nil), "PAMC"
			hash := extWord(t, stopCodeHashHex)
			want := extSuccess(hash, 416)
			switch kind {
			case "repeat":
				code = append(extQuery(addr[1:]), 0x60, 0, 0x52)
				code = append(code, extQuery(addr[1:])...)
				code = append(code, 0x60, 32, 0x52, 0x60, 64, 0x60, 0, 0xf3)
				want, lookup = extSuccess(append(hash[:32:32], hash...), 826), "PAMCAB"
			case "static", "child_revert":
				op, cost := byte(0xfa), int64(69)
				child = q
				if kind == "child_revert" {
					op, cost = 0xf1, 72
					child[len(child)-1] = 0xfd
				} else {
					lookup = "PAMCB"
				}
				code = priceCall(op)
				code[len(code)-9], code[len(code)-8] = 2, 0
				want = extSuccess(hash, cost+416)
			case "top_revert":
				code[len(code)-1] = 0xfd
				want.result = "REVERT"
			}
			m := shiftManager(t, p, code)
			if child != nil {
				selfBalanceSeed(t, m, addrB, 500)
				if err := m.state.Contracts.PutCode(addrB, child); err != nil {
					t.Fatal(err)
				}
			}
			extRun(t, m, chainIDTrigger(t, m, 37), want)
			p.checkTrace(t, lookup)
			if err := m.db.CommitAllAtomic(nil); err != nil {
				t.Fatal(err)
			}
			abi, aby := p.applied["abi/"+string(addr)]
			meta, mey := p.applied["m/"+string(addr)]
			if aby != insert || mey != insert || abi.Delete || meta.Delete || len(abi.Value) != 0 {
				t.Fatalf("rollback or repeated-read batch mismatch: ABI=%t metadata=%t", aby, mey)
			}
			t.Logf("frame writes: abi=%t metadata=%t", aby, mey)
		})
	}
}

func TestManagerCheckpointABIMultiRow(t *testing.T) {
	first, second := isContractTarget(), append([]byte{0x41, 0xee}, make([]byte, 19)...)
	p := newStrictABIView(first)
	p.lazy(t)
	p.observed["abi/"+string(first)] = true
	var err error
	for key, value := range map[string][]byte{
		"a/" + string(second): enc(t, &core.Account{Address: second, Balance: 1}),
		"m/" + string(second): enc(t, isContractMeta(second)),
		"c/" + string(second): {0},
	} {
		if err = p.Put([]byte(key), value); err != nil {
			t.Fatal(err)
		}
	}
	code := append(extQuery(first[1:]), 0x50)
	code = append(code, extProgram(second[1:])...)
	m := shiftManager(t, p, code)
	b := chainIDTrigger(t, m, 37)
	// Test flush without the Manager's outer error cleanup as well. The
	// first pair is staged before the second read fails in lexical order.
	m.db.BuildSession()
	rows, depth := trcState(t, m), m.db.Depth()
	_, err = actuator.Apply(m.state, b.Transactions[0], chainIDPending(m))
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("unknown checkpoint point abi:%x", second)) ||
		depth != m.db.Depth() || !reflect.DeepEqual(rows, trcState(t, m)) {
		t.Fatalf("partial flush leaked in the open outer session: %v", err)
	}
	t.Logf("direct flush rolled back first pair: %v", err)
	m.db.Revoke()
	rejectPriceInput(t, m, b, fmt.Sprintf("unknown checkpoint point abi:%x", second))
	p.observed["abi/"+string(second)] = true
	extRun(t, m, b, extSuccess(extWord(t, stopCodeHashHex), 403+2+416))
	if err := m.db.CommitAllAtomic(nil); err != nil {
		t.Fatal(err)
	}
	for _, a := range [][]byte{first, second} {
		abi, aok := p.applied["abi/"+string(a)]
		meta, mok := p.applied["m/"+string(a)]
		if !aok || !mok || abi.Delete || meta.Delete || len(abi.Value) != 0 {
			t.Fatalf("incomplete committed pair %x", a)
		}
	}
	t.Logf("one batch with both recovered pairs: calls=%d", p.applyCalls)
}

func TestManagerCheckpointABIStagedDeployment(t *testing.T) {
	p := newStrictABIView(isContractTarget())
	p.gate(t, 1)
	m := shiftManager(t, p, []byte{0})
	putMemoTestProperty(t, m.state.Properties, "ALLOW_TVM_COMPATIBLE_EVM", 0)
	tx := activationContract(t, core.Transaction_Contract_CreateSmartContract, &core.CreateSmartContract{
		OwnerAddress: addrA,
		NewContract: &core.SmartContract{OriginAddress: addrA, ConsumeUserResourcePercent: 100,
			Bytecode: []byte{0x30, 0x3f, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3}},
	})
	parent := m.Head()
	ms := parent.Block.BlockHeader.RawData.Timestamp
	tx.RawData.Timestamp, tx.RawData.Expiration, tx.RawData.FeeLimit = ms, ms+60_000, 10_000_000
	b := mkBlock(t, parent.Num+1, parent.ID, ms+3000, tx)
	b.BlockHeader.RawData.Version = 37
	rejectPriceInput(t, m, b, "checkpoint: EXTCODEHASH ABI refresh of a staged deployment is not supported")
	p.checkTrace(t, "P")
}
