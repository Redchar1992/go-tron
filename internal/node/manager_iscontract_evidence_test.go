package node

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

func isContractTarget() []byte {
	return append([]byte{0x41, 0xdd}, make([]byte, 19)...)
}

// Like the portable checkpoint reader, a point not supplied by this
// fixture is unknown; only the explicit absence control returns NotFound.
type isContractPoints struct {
	db.KV
	target                  string
	absent                  bool
	gateErr, recordErr      error
	gateReads, recordReads  int
	accountReads, codeReads int
}

func newISContractPoints(addr []byte) *isContractPoints {
	return &isContractPoints{KV: db.NewMemKV(), target: string(addr)}
}

func (*isContractPoints) CheckpointView() {}

func (p *isContractPoints) Get(k []byte) ([]byte, error) {
	switch string(k) {
	case "p/" + solidity059Proposal:
		p.gateReads++
		if p.gateErr != nil {
			return nil, p.gateErr
		}
	case "m/" + p.target:
		p.recordReads++
		if p.recordErr != nil {
			return nil, p.recordErr
		}
		v, err := p.KV.Get(k)
		if errors.Is(err, db.ErrNotFound) && !p.absent {
			return nil, errors.New("uncaptured contract point (not an observed absence)")
		}
		return v, err
	case "a/" + p.target:
		p.accountReads++
	case "c/" + p.target:
		p.codeReads++
	}
	return p.KV.Get(k)
}

func (p *isContractPoints) switchValue(t *testing.T, on byte) {
	t.Helper()
	if err := p.Put([]byte("p/"+solidity059Proposal), []byte{0, 0, 0, 0, 0, 0, 0, on}); err != nil {
		t.Fatal(err)
	}
}

func (p *isContractPoints) record(t *testing.T, m *core.SmartContract) {
	t.Helper()
	raw, err := proto.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Put([]byte("m/"+p.target), raw); err != nil {
		t.Fatal(err)
	}
}

func checkISContractReads(t *testing.T, p *isContractPoints, gate, record int) {
	t.Helper()
	t.Logf("proposalReads=%d metadataReads=%d accountReads=%d codeReads=%d",
		p.gateReads, p.recordReads, p.accountReads, p.codeReads)
	if p.gateReads != gate || p.recordReads != record || p.accountReads != 0 || p.codeReads != 0 {
		t.Fatalf("want proposal/metadata reads %d/%d and no target account/code reads", gate, record)
	}
}

func TestManagerIsContractStack(t *testing.T) {
	p := newISContractPoints(isContractTarget())
	m := isContractManager(t, p, []byte{0xd4})
	b := chainIDTrigger(t, m, 37)
	rejectPriceInput(t, m, b, "ISCONTRACT pc=0: checkpoint: missing "+solidity059Proposal)
	p.switchValue(t, 0)
	blobRun(t, m, b, "ILLEGAL_OPERATION", 0, 0xd4, nil, 100_000)
	p.switchValue(t, 1)
	blobRun(t, m, chainIDTrigger(t, m, 37), "STACK_TOO_SMALL", 0, 0xd4, nil, 100_000)
	checkISContractReads(t, p, 6, 0)
}

func TestManagerIsContractLazy(t *testing.T) {
	p := newISContractPoints(isContractTarget())
	p.gateErr, p.recordErr = errors.New("unexpected proposal read"), errors.New("unexpected metadata read")
	m := isContractManager(t, p, []byte{0x60, 0xd4, 0x50, 0, 0xd4}) // PUSH data and after STOP
	blobRun(t, m, chainIDTrigger(t, m, 37), "SUCCESS", -1, 0, nil, 5)
	checkISContractReads(t, p, 0, 0)
}

func TestManagerIsContractCalls(t *testing.T) {
	for _, op := range []byte{0xf1, 0xf4, 0xfa} {
		t.Run(fmt.Sprintf("%02x", op), func(t *testing.T) {
			addr := isContractTarget()
			p := newISContractPoints(addr)
			p.switchValue(t, 1)
			p.record(t, isContractMeta(addr))
			code := priceCall(op)
			code = append(code[:len(code)-6], 0x60, 32, 0x52, 0x73)
			code = append(code, addr[1:]...)
			code = append(code, 0xd4, 0x60, 64, 0x52, 0x60, 96, 0x60, 0, 0xf3)
			m := isContractManager(t, p, code)
			selfBalanceSeed(t, m, addrB, 500)
			// The child passes a full word with a noncanonical high prefix.
			if err := m.state.Contracts.PutCode(addrB, isContractCode(append(bytes.Repeat([]byte{0xff}, 12), addr[1:]...))); err != nil {
				t.Fatal(err)
			}
			defer unchangedISContractRows(t, m)()
			// Child return, CALL-family success bit, parent return.
			want := append(append(priceWord(1), priceWord(1)...), priceWord(1)...)
			units := int64(6*3 + 40 + 3 + 2*7 + 36 + 3 + 20 + 6)
			if op == 0xf1 {
				units += 3
			}
			blobRun(t, m, chainIDTrigger(t, m, 37), "SUCCESS", -1, 0, want, units)
			checkISContractReads(t, p, 2, 4)
		})
	}
}

func TestManagerIsContractEvidence(t *testing.T) {
	for _, child := range []bool{false, true} {
		t.Run(fmt.Sprintf("child%t", child), func(t *testing.T) {
			addr := isContractTarget()
			p := newISContractPoints(addr)
			query := isContractCode(addr[1:])
			code := query
			if child {
				code = priceCall(0xf1) // drops status; a caught failure would look like a zero word
			}
			m := isContractManager(t, p, code)
			if child {
				selfBalanceSeed(t, m, addrB, 500)
				if err := m.state.Contracts.PutCode(addrB, query); err != nil {
					t.Fatal(err)
				}
			}
			b := chainIDTrigger(t, m, 37)
			rejectGate := func(reason string) { rejectPriceInput(t, m, b, "ISCONTRACT pc=21: "+reason) }
			rejectRecord := func(reason string) {
				rejectPriceInput(t, m, b, fmt.Sprintf("ISCONTRACT pc=21 contract=%x: %s", addr, reason))
			}
			rejectGate("checkpoint: missing " + solidity059Proposal)
			p.gateErr = errors.New("controlled proposal read failure")
			rejectGate("read " + solidity059Proposal + ": controlled proposal read failure")
			p.gateErr = nil
			if err := p.Put([]byte("p/"+solidity059Proposal), []byte{1}); err != nil {
				t.Fatal(err)
			}
			rejectGate("read " + solidity059Proposal + ": property \"" + solidity059Proposal + "\": want 8 bytes, got 1")
			p.switchValue(t, 2)
			rejectGate("invalid " + solidity059Proposal + " 2")
			p.switchValue(t, 1)
			if p.recordReads != 0 {
				t.Fatal("metadata read before proving activation")
			}

			rejectRecord("uncaptured contract point")
			p.recordErr = errors.New("controlled metadata read failure")
			rejectRecord(p.recordErr.Error())
			p.recordErr = nil
			if err := p.Put([]byte("m/"+p.target), []byte{0xff}); err != nil {
				t.Fatal(err)
			}
			rejectRecord("proto:")
			p.record(t, isContractMeta(addrB)) // valid wire data, invalid binding
			rejectRecord("contract metadata address mismatch")

			p.record(t, isContractMeta(addr))
			defer unchangedISContractRows(t, m)()
			used := int64(36)
			if child {
				used += 7*3 + 40 + 3 + 2 + 6
			}
			blobRun(t, m, b, "SUCCESS", -1, 0, priceWord(1), used)
			checkISContractReads(t, p, 18, 10)
		})
	}
}

func isContractProvider(t *testing.T, addr []byte, exists bool) *replay.MapProvider {
	t.Helper()
	acc := replay.PreAccount{Balance: 1, Code: "00"}
	if exists {
		acc.Contract = &replay.PreContract{OriginAddress: fmt.Sprintf("%x", addrA), ConsumeUserResourcePercent: 100}
	}
	p, err := replay.NewMapProvider(&replay.PreState{Accounts: map[string]replay.PreAccount{fmt.Sprintf("%x", addr): acc}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestManagerIsContractObservedAbsence(t *testing.T) {
	addr := isContractTarget()
	p := newISContractPoints(addr)
	m := isContractManager(t, p, isContractCode(addr[1:]))
	p.switchValue(t, 1)
	b := chainIDTrigger(t, m, 37)
	m.SetStateProvider(isContractProvider(t, addr, true))
	// Neither secondary metadata nor code can mask an unknown strict point.
	rejectPriceInput(t, m, b, "uncaptured contract point")
	p.absent = true
	defer unchangedISContractRows(t, m)()
	blobRun(t, m, b, "SUCCESS", -1, 0, priceWord(0), 36)
	checkISContractReads(t, p, 4, 4)
}

func TestManagerIsContractProvider(t *testing.T) {
	addr := isContractTarget()
	m := isContractManager(t, db.NewMemKV(), isContractCode(addr[1:]))
	putMemoTestProperty(t, m.state.Properties, solidity059Proposal, 1)
	b := chainIDTrigger(t, m, 37)
	m.SetStateProvider(isContractProvider(t, addr, false))
	rejectPriceInput(t, m, b, "missing historical contract metadata evidence")
	m.SetStateProvider(isContractProvider(t, addr, true))
	defer unchangedISContractRows(t, m)()
	blobRun(t, m, b, "SUCCESS", -1, 0, priceWord(1), 36)
}
