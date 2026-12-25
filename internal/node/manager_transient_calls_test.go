package node

import (
	"bytes"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
)

// C starts with slot 0 = 7. Return child's payload, call result bit, C's
// final slot 0. The output allocation happens before the child executes.
func transientCaller(op byte, gasHigh byte) []byte {
	code := []byte{0x60, 7, 0x60, 0, 0x5d}
	call := priceCall(op)
	call[len(call)-9] = gasHigh // PUSH2 gasHigh:00
	code = append(code, call[:len(call)-6]...)
	return append(code, 0x60, 32, 0x52, 0x60, 0, 0x5c, 0x60, 64, 0x52, 0x60, 96, 0x60, 0, 0xf3)
}

func transientTriplet(child, success, parent int64) []byte {
	return bytes.Join([][]byte{priceWord(child), priceWord(success), priceWord(parent)}, nil)
}

func TestManagerTransientCalls(t *testing.T) {
	for _, tc := range []struct {
		name           string
		op, value, end byte
		returned, ok   int64
		final, child   int64
	}{
		{"call", 0xf1, 42, 0xf3, 0, 1, 7, 222},
		{"callcode", 0xf2, 42, 0xf3, 7, 1, 42, 222},
		{"delegate", 0xf4, 42, 0xf3, 7, 1, 42, 222},
		{"clear", 0xf4, 0, 0xf3, 7, 1, 0, 222},
		{"revert", 0xf4, 42, 0xfd, 7, 0, 7, 222},
		{"fault", 0xf4, 42, 0xfe, 0, 0, 7, 256},
		{"static-write", 0xfa, 42, 0xf3, 0, 0, 7, 256},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := transientLedger(t, transientCaller(tc.op, 1))
			// Read original slot first, then attempt to change it.
			code := transientProgram(false)[:6:6]
			code = append(code, 0x60, tc.value, 0x60, 0, 0x5d, 0x60, 32, 0x60, 0, tc.end)
			if err := m.state.Contracts.PutCode(addrB, code); err != nil {
				t.Fatal(err)
			}
			// Store 106; 6 pushes + CALL + expansion; flag 7;
			// read/output 110; return 6. CALL/CALLCODE push value too.
			parent := int64(106 + 18 + 40 + 3 + 7 + 110 + 6)
			if tc.op == 0xf1 || tc.op == 0xf2 {
				parent += 3
			}
			want := transientTriplet(tc.returned, tc.ok, tc.final)
			checkTransientBlock(t, m, chainIDTrigger(t, m, 37), transientOutput{want, parent + tc.child})
		})
	}
}

func TestManagerTransientSiblings(t *testing.T) {
	// First CALL to B supplies one zero byte (write branch). STATICCALL
	// with empty input must see B's committed slot from the prior sibling.
	write, read := priceCall(0xf1), priceCall(0xfa)
	write[5] = 1
	read[3] = 32
	code := append(write[:len(write)-5], read[:len(read)-5]...)
	code = append(code, 0x60, 64, 0x60, 0, 0xf3)
	m := transientLedger(t, code)
	if err := m.state.Contracts.PutCode(addrB, transientBranch()); err != nil {
		t.Fatal(err)
	}
	// CALL+POP 66, child 238; STATICCALL+POP 63, child 131; RETURN 6.
	want := append(priceWord(42), priceWord(42)...)
	checkTransientBlock(t, m, chainIDTrigger(t, m, 37), transientOutput{want, 504})
}

func TestManagerTransientAncestor(t *testing.T) {
	for _, tc := range []struct {
		name      string
		halt      byte
		ok, final int64
	}{
		{"commit", 0xf3, 1, 42},
		{"rollback", 0xfd, 0, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// C delegates to B, B delegates to D. D writes in C's
			// context and succeeds; B observes 42 before returning/reverting.
			m := transientLedger(t, transientCaller(0xf4, 4))
			d := bytes.Clone(addrB)
			d[1] = 0xdd
			selfBalanceSeed(t, m, d, 0)
			if err := m.state.Contracts.PutCode(d, transientProgram(true)[:5]); err != nil {
				t.Fatal(err)
			}
			middle := priceCall(0xf4)
			middle[1] = 0 // child returns no data
			copy(middle[9:29], d[1:])
			middle = append(middle[:len(middle)-5], transientProgram(false)...)
			middle[len(middle)-1] = tc.halt
			if err := m.state.Contracts.PutCode(addrB, middle); err != nil {
				t.Fatal(err)
			}
			want := transientTriplet(42, tc.ok, tc.final)
			checkTransientBlock(t, m, chainIDTrigger(t, m, 37), transientOutput{want, 290 + 18 + 40 + 2 + 106 + 116})
		})
	}
}

func TestManagerTransientSharedProposal(t *testing.T) {
	p := &mcopyPoints{chainIDPoints: &chainIDPoints{KV: db.NewMemKV()}}
	if err := p.KV.Put([]byte("p/"+mcopyProposal), []byte{0, 0, 0, 0, 0, 0, 0, 1}); err != nil {
		t.Fatal(err)
	}
	// Child TSTORE/TLOAD returns 42. The parent copies the whole word
	// from 0 to 32. All three opcodes must share one Cancun observation.
	code := priceCall(0xf1)
	code = append(code[:len(code)-5], 0x60, 32, 0x60, 0, 0x60, 32, 0x5e, 0x60, 32, 0x60, 32, 0xf3)
	m := priceManager(t, "nile", p, code)
	selfBalanceSeed(t, m, addrB, 500)
	putMemoTestProperty(t, m.state.Properties, memoryProposal, 1)
	if err := m.state.Contracts.PutCode(addrB, transientProgram(true)); err != nil {
		t.Fatal(err)
	}
	// CALL+POP 66, child 222, 3 pushes and MCOPY 18, return 6.
	r := priceRun(t, m, chainIDTrigger(t, m, 37), priceWord(42), 0, -1, 312, 312, 100)
	t.Logf("CancunReads=%d", p.reads)
	if p.reads != 2 || len(r.StorageChanges)+len(r.StorageWrites) != 0 {
		t.Fatal("not a single Cancun read per execution or leaked a persistent write")
	}
}
