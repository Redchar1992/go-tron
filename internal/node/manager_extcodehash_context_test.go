package node

import (
	"errors"
	"fmt"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type extPoints struct {
	db.KV
	addr  []byte
	trace []byte
	fault map[byte]error
}

func newExtPoints(addr []byte) *extPoints {
	return &extPoints{KV: db.NewMemKV(), addr: addr, fault: make(map[byte]error)}
}

func (p *extPoints) Get(key []byte) ([]byte, error) {
	var tag byte
	switch string(key) {
	case "p/" + shiftProposal:
		tag = 'P'
	case "a/" + string(p.addr):
		tag = 'A'
	case "m/" + string(p.addr):
		tag = 'M'
	case "c/" + string(p.addr):
		tag = 'C'
	case "abi/" + string(p.addr):
		tag = 'B'
	}
	if tag != 0 {
		p.trace = append(p.trace, tag)
		if err := p.fault[tag]; err != nil {
			return nil, err
		}
	}
	return p.KV.Get(key)
}

func (p *extPoints) gate(t *testing.T, on byte) {
	t.Helper()
	if err := p.Put([]byte("p/"+shiftProposal), []byte{0, 0, 0, 0, 0, 0, 0, on}); err != nil {
		t.Fatal(err)
	}
}

func (p *extPoints) put(t *testing.T, group string, value []byte) {
	t.Helper()
	if err := p.Put([]byte(group+"/"+string(p.addr)), value); err != nil {
		t.Fatal(err)
	}
}

func (p *extPoints) account(t *testing.T) {
	t.Helper()
	b, err := proto.Marshal(&core.Account{Address: p.addr, Balance: 1})
	if err != nil {
		t.Fatal(err)
	}
	p.put(t, "a", b)
}

func (p *extPoints) record(t *testing.T, meta *core.SmartContract) {
	t.Helper()
	b, err := proto.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	p.put(t, "m", b)
}

func (p *extPoints) lazy(t *testing.T) {
	t.Helper()
	p.gate(t, 1)
	p.account(t)
	p.record(t, isContractMeta(p.addr))
	p.put(t, "c", []byte{0})
}

func (p *extPoints) checkTrace(t *testing.T, phase string) {
	t.Helper()
	t.Logf("reads=%s", p.trace)
	if string(p.trace) != phase+phase {
		t.Fatalf("want %s for both pre-execution and apply", phase)
	}
}

// Only model the checkpoint reader's point contract. No signed admission is exercised.
type extCheckpoint struct{ *extPoints }

func (*extCheckpoint) CheckpointView() {}

func TestManagerExtCodeHashRepeat(t *testing.T) {
	for _, mode := range []string{"repeat", "shift-first"} {
		t.Run(mode, func(t *testing.T) {
			addr := isContractTarget()
			p := newExtPoints(addr)
			p.lazy(t)
			hash := extWord(t, stopCodeHashHex)
			reads, used, out := "PAMCA", int64(826), append(hash[:32:32], hash...)
			code := append(extQuery(addr[1:]), 0x60, 0, 0x52)
			code = append(code, extQuery(addr[1:])...)
			code = append(code, 0x60, 32, 0x52, 0x60, 64, 0x60, 0, 0xf3)
			if mode == "shift-first" {
				shift := append(shiftArgs(0x1b, []byte{1}, []byte{1}), 0x50)
				code = append(shift, extProgram(addr[1:])...)
				reads, used, out = "PAMC", 11+416, hash
			}
			m := shiftManager(t, p, code)
			defer extChanges(t, m, addr, hash)()
			extRun(t, m, chainIDTrigger(t, m, 37), extSuccess(out, used))
			p.checkTrace(t, reads)
		})
	}
}

func TestManagerExtCodeHashFrames(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		call                  byte
		revert, queryInParent bool
	}{
		{"call", 0xf1, false, true},
		{"delegate", 0xf4, false, true},
		{"static", 0xfa, false, true},
		{"child-revert", 0xf1, true, false},
		{"child-revert-requery", 0xf1, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := isContractTarget()
			p := newExtPoints(addr)
			p.lazy(t)
			code := priceCall(tc.call)
			// A lazy hash lookup costs 416, more than the usual 256-unit child budget.
			code[len(code)-9], code[len(code)-8] = 2, 0
			hash := extWord(t, stopCodeHashHex)
			want, update, reads, used := hash, hash, "PAMC", int64(72+416)
			if tc.revert {
				update = nil
			}
			if tc.queryInParent {
				code = append(code[:len(code)-6], 0x60, 32, 0x52)
				code = append(code, extQuery(addr[1:])...)
				code = append(code, 0x60, 64, 0x52, 0x60, 96, 0x60, 0, 0xf3)
				// CALL setup, child, status store, parent PUSH20/lookup/store, RETURN.
				used = 7*3 + 40 + 3 + 416 + 7 + (3 + 400 + 7) + 6
				if tc.call != 0xf1 {
					used -= 3
				}
				status := int64(1)
				reads = "PAMCA"
				if tc.revert {
					status, update, reads = 0, hash, "PAMCAMC"
				}
				want = append(append(hash[:32:32], priceWord(status)...), hash...)
			}
			child := extProgram(addr[1:])
			if tc.revert {
				child[len(child)-1] = 0xfd
			}
			m := shiftManager(t, p, code)
			selfBalanceSeed(t, m, addrB, 500)
			if err := m.state.Contracts.PutCode(addrB, child); err != nil {
				t.Fatal(err)
			}
			defer extChanges(t, m, addr, update)()
			extRun(t, m, chainIDTrigger(t, m, 37), extSuccess(want, used))
			p.checkTrace(t, reads)
		})
	}
}

func TestManagerExtCodeHashBudget(t *testing.T) {
	for _, cap := range []int64{40299, 40300, 40301, 40500} {
		t.Run(fmt.Sprint(cap), func(t *testing.T) {
			addr := isContractTarget()
			p := newExtPoints(addr)
			p.lazy(t)
			want, delta, trace := extSuccess(nil, 403), extWord(t, stopCodeHashHex), "PAMC"
			code := extQuery(addr[1:])
			if cap == 40299 {
				want = extExpected{result: "OUT_OF_ENERGY", units: 402, pc: 21, op: 0x3f}
				trace, delta = "P", nil
			} else if cap == 40500 {
				code = extProgram(addr[1:])
				want = extExpected{result: "OUT_OF_ENERGY", units: 405, pc: 22, op: 0x60}
				delta = nil // ran the query but could not expose its staged write
			}
			m := shiftManager(t, p, code)
			defer extChanges(t, m, addr, delta)()
			extRun(t, m, extBlock(t, m, cap), want)
			p.checkTrace(t, trace)
		})
	}
}

func TestManagerExtCodeHashRevert(t *testing.T) {
	addr := isContractTarget()
	p := newExtPoints(addr)
	p.lazy(t)
	code := extProgram(addr[1:])
	code[len(code)-1] = 0xfd
	m := shiftManager(t, p, code)
	defer extChanges(t, m, addr, nil)()
	extRun(t, m, chainIDTrigger(t, m, 37), extExpected{result: "REVERT", word: extWord(t, stopCodeHashHex), units: 416, pc: -1})
	p.checkTrace(t, "PAMC")
}

func TestManagerExtCodeHashEvidence(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(fmt.Sprintf("child%t", nested), func(t *testing.T) {
			addr := isContractTarget()
			p := newExtPoints(addr)
			q := extProgram(addr[1:])
			code, used := q, int64(416)
			if nested {
				code = priceCall(0xf1)
				code[len(code)-9], code[len(code)-8] = 2, 0
				used += 72
			}
			m := shiftManager(t, &extCheckpoint{p}, code)
			if nested {
				selfBalanceSeed(t, m, addrB, 500)
				if err := m.state.Contracts.PutCode(addrB, q); err != nil {
					t.Fatal(err)
				}
			}
			b := chainIDTrigger(t, m, 37)
			rejectPriceInput(t, m, b, "EXTCODEHASH pc=21: checkpoint: missing "+shiftProposal)
			p.gate(t, 1)
			p.fault['A'] = errors.New("unknown account point")
			rejectPriceInput(t, m, b, "account point: unknown account point")
			delete(p.fault, 'A')
			p.account(t)
			p.fault['M'] = errors.New("controlled contract point error")
			rejectPriceInput(t, m, b, "contract point: controlled contract point error")
			delete(p.fault, 'M')
			p.put(t, "m", []byte{0xff})
			rejectPriceInput(t, m, b, "contract point: proto:")
			p.record(t, isContractMeta(addrB))
			rejectPriceInput(t, m, b, "contract metadata address mismatch")
			meta := isContractMeta(addr)
			meta.CodeHash = make([]byte, 33)
			p.record(t, meta)
			rejectPriceInput(t, m, b, "contract code_hash length 33 exceeds 32 bytes")
			meta.CodeHash = make([]byte, 32)
			p.record(t, meta)
			p.fault['C'] = errors.New("stored hash must not read code")
			defer extChanges(t, m, addr, nil)()
			extRun(t, m, b, extSuccess(priceWord(0), used))
			if got, want := string(p.trace), "PP"+"PAPA"+"PAMPAM"+"PAMPAM"+"PAMPAM"+"PAMPAM"+"PAMPAM"; got != want {
				t.Fatalf("reads=%s want=%s", got, want)
			}
			t.Logf("evidenceReads=%s", p.trace)
		})
	}
}

func TestManagerExtCodeHashCodeRecovery(t *testing.T) {
	addr := isContractTarget()
	p := newExtPoints(addr)
	p.lazy(t)
	p.fault['C'] = errors.New("controlled code point error")
	m := shiftManager(t, p, extProgram(addr[1:]))
	b := chainIDTrigger(t, m, 37)
	rejectPriceInput(t, m, b, "code point: controlled code point error")
	delete(p.fault, 'C')
	hash := extWord(t, stopCodeHashHex)
	defer extChanges(t, m, addr, hash)()
	extRun(t, m, b, extSuccess(hash, 416))
	if string(p.trace) != "PAMCPAMCPAMCPAMC" {
		t.Fatalf("unexpected code recovery reads %s", p.trace)
	}
	t.Logf("evidenceReads=%s", p.trace)
}

func TestManagerExtCodeHashStrictAbsent(t *testing.T) {
	for _, present := range []bool{false, true} {
		t.Run(fmt.Sprintf("account%t", present), func(t *testing.T) {
			addr := isContractTarget()
			p := newExtPoints(addr)
			p.gate(t, 1)
			p.fault['C'] = errors.New("this proven absence does not require code")
			want, trace := priceWord(0), "PA"
			if present {
				p.account(t) // contract capsule is observed absent
				want, trace = extWord(t, emptyCodeHashHex), "PAM"
			} else {
				p.fault['M'] = errors.New("the account was already observed absent")
			}
			m := shiftManager(t, &extCheckpoint{p}, extProgram(addr[1:]))
			defer extChanges(t, m, addr, nil)()
			extRun(t, m, chainIDTrigger(t, m, 37), extSuccess(want, 416))
			p.checkTrace(t, trace)
		})
	}
}

func TestManagerExtCodeHashABIBoundary(t *testing.T) {
	addr := isContractTarget()
	p := newExtPoints(addr)
	p.lazy(t)
	p.fault['B'] = errors.New("unknown checkpoint ABI point (not an observed absence)")
	m := shiftManager(t, &extCheckpoint{p}, extProgram(addr[1:]))
	b := chainIDTrigger(t, m, 37)
	defer extChanges(t, m, addr, nil)()
	rejectPriceInput(t, m, b, "unknown checkpoint ABI point (not an observed absence)")
	p.checkTrace(t, "PAMCB") // commit needs proof; neither a partial m/ nor an ABI row survives
}

func TestManagerExtCodeHashHistoricalProvider(t *testing.T) {
	addr := isContractTarget()
	p := newExtPoints(addr)
	p.gate(t, 1)
	p.account(t)
	m := shiftManager(t, p, extProgram(addr[1:]))
	m.SetStateProvider(isContractProvider(t, addr, true))
	b := chainIDTrigger(t, m, 37)
	rejectPriceInput(t, m, b, "missing historical contract capsule")
	meta := isContractMeta(addr)
	meta.CodeHash = make([]byte, 32)
	p.record(t, meta)
	defer extChanges(t, m, addr, nil)()
	extRun(t, m, b, extSuccess(priceWord(0), 416))
	t.Logf("evidenceReads=%s", p.trace)
	if string(p.trace) != "PAMPAMPAMPAM" {
		t.Fatal("unproven or unexpected historical lookup")
	}
}
