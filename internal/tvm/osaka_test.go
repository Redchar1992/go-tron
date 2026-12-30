package tvm

import (
	"bytes"
	"errors"
	"math"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"

	"github.com/Redchar1992/go-tron/internal/crypto"
)

func modExpHeader(base, exp, mod int) []byte {
	return bytes.Join([][]byte{word(base), word(exp), word(mod)}, nil)
}

func TestOsakaModExpEnergy(t *testing.T) {
	// java-tron AllowTvmOsakaTest and boundaries of getIterationCountTIP7883.
	p := lookupPrecompile(precompileAddr(5), VMConfig{AllowOsaka: true}, nil)
	for _, tc := range []struct {
		base, exp, mod int
		head           []byte
		want           uint64
	}{
		{0, 0, 0, nil, 500},
		{32, 32, 32, []byte{0x80}, 4080},
		{33, 32, 1, []byte{0x80}, 12750},
		{1, 32, 33, []byte{0x80}, 12750},
		{64, 1, 64, []byte{2}, 500},
		{64, 3, 64, []byte{1, 0, 1}, 2048},
		{128, 1, 128, []byte{2}, 512},
		{256, 3, 256, []byte{1, 0, 1}, 32768},
		{512, 3, 512, []byte{1, 0, 1}, 131072},
		{1024, 3, 1024, []byte{1, 0, 1}, 524288},
		{33, 64, 33, nil, 25600},
		{64, 64, 64, nil, 65536},
		{64, 64, 64, []byte{1}, 97280},
		{64, 33, 64, append(make([]byte, 32), 0xff), 2048},
		{1024, 1024, 1024, []byte{0x80}, 32768 * 16127},
	} {
		in := append(modExpHeader(tc.base, tc.exp, tc.mod), make([]byte, tc.base)...)
		in = append(in, tc.head...)
		if got := p.RequiredEnergy(in); got != tc.want {
			t.Errorf("energy %+v = %d", tc, got)
		}
	}
	legacy := bigModExp{}
	for size, want := range map[int]uint64{32: 51, 64: 204, 128: 665} {
		in := append(modExpHeader(size, 1, size), make([]byte, size)...)
		if got := legacy.RequiredEnergy(append(in, 2)); got != want {
			t.Errorf("legacy size %d: %d, want %d", size, got, want)
		}
	}
	huge := bytes.Repeat([]byte{255}, 96)
	if got := p.RequiredEnergy(huge); got != math.MaxInt64 {
		t.Fatalf("saturation: %d", got)
	}
	if _, _, err := runPrecompile(p, huge, 1_000_000, VMConfig{}); !errors.Is(err, ErrOutOfEnergy) {
		t.Fatalf("price before execution: %v", err)
	}
}

func TestOsakaModExpBoundsAndZeroModulus(t *testing.T) {
	cfg := VMConfig{AllowOsaka: true}
	p := lookupPrecompile(precompileAddr(5), cfg, nil)
	for i := range 3 {
		lengths := [3]int{1, 1, 1}
		for _, n := range []int{1024, 1025} {
			lengths[i] = n
			b, e, m := lengths[0], lengths[1], lengths[2]
			in := append(modExpHeader(b, e, m), make([]byte, b+e+m)...)
			in[95+b], in[95+b+e], in[95+b+e+m] = 3, 2, 5
			out, err := p.Run(in)
			if n == 1024 {
				if err != nil || len(out) != m || out[m-1] != 4 {
					t.Errorf("field %d at limit: %x %v", i, out, err)
				}
			} else {
				const budget = 1_000_000
				out, used, err := runPrecompile(p, in, budget, cfg)
				if !errors.Is(err, errPrecompileFailure) || len(out) != 0 || used != budget {
					t.Errorf("field %d over limit: %x, %d, %v", i, out, used, err)
				}
				if out, err := (bigModExp{}).Run(in); err != nil || len(out) != m || out[m-1] != 4 {
					t.Errorf("legacy field %d: %x %v", i, out, err)
				}
			}
		}
		in := modExpHeader(1, 1, 1)
		in[i*32] = 1
		if _, err := p.Run(in); !errors.Is(err, errPrecompileFailure) {
			t.Errorf("ignored high bits in length %d", i)
		}
	}
	for _, in := range [][]byte{modExpHeader(1, 2, 32), modexpInput(32, 3, 2, 0)} {
		if out, used, err := runPrecompile(p, in, 500, cfg); err != nil || used != 500 || !bytes.Equal(out, make([]byte, 32)) {
			t.Errorf("zero modulus: %x %d %v", out, used, err)
		}
	}
	if out, err := p.Run(nil); err != nil || len(out) != 0 {
		t.Fatal("empty input")
	}
}

func TestOsakaSignatureCalldata(t *testing.T) {
	s := newSigner(9)
	hash := crypto.Sha256([]byte("TIP-854"))
	perm := stubPerm{threshold: 1, keys: []PermissionKey{{Address: s.addr, Weight: 1}}, ok: true}
	_, digest := encodeMultiSign(s.addr, 0, hash, nil)
	// A signature longer than the outer 68-byte limit still fits a 3-word ABI slot.
	multi, _ := encodeMultiSign(s.addr, 0, hash, [][]byte{append(s.signTron(digest), 1, 2, 3, 4)})
	batch := encodeBatch(hash, [][]byte{append(s.signTron(hash), 1, 2, 3, 4)}, [][]byte{addr32Word(s.addr)})
	for _, tc := range []struct {
		addr                          uint64
		input                         []byte
		result, itemWords, lengthWord int
	}{
		{9, batch, 0, 6, 5},
		{10, multi, 31, 5, 6},
	} {
		cfg := VMConfig{AllowSolidity059: true, AllowOsaka: true, AllowStrictECDSAValidation: true}
		p := lookupPrecompile(precompileAddr(tc.addr), cfg, perm)
		if out, used, err := runPrecompile(p, tc.input, 9000, cfg); err != nil || used != 1500 || out[tc.result] != 1 {
			t.Fatalf("canonical %d: %x %d %v", tc.addr, out, used, err)
		}
		for n := 0; n < len(tc.input); n += 32 {
			if _, err := p.Run(make([]byte, n)); !errors.Is(err, errPrecompileFailure) {
				t.Errorf("%d accepted %d bytes", tc.addr, n)
			}
		}
		legacy := lookupPrecompile(precompileAddr(tc.addr), LatestVMConfig(), perm)
		for _, extra := range []int{1, 31, 32, (tc.itemWords - 1) * 32} {
			in := append(bytes.Clone(tc.input), make([]byte, extra)...)
			if out, used, err := runPrecompile(p, in, 9000, cfg); !errors.Is(err, errPrecompileFailure) || len(out) != 0 || used != 9000 {
				t.Errorf("%d trailing %d: %x %d %v", tc.addr, extra, out, used, err)
			}
			if out, err := legacy.Run(in); err != nil || out[tc.result] != 1 {
				t.Errorf("legacy %d trailing %d: %x %v", tc.addr, extra, out, err)
			}
		}
		// TIP-854 only checks shape. An extra complete item is still accepted.
		full := append(bytes.Clone(tc.input), make([]byte, 32*tc.itemWords)...)
		if out, used, err := runPrecompile(p, full, 9000, cfg); err != nil || used != 3000 || out[tc.result] != 1 {
			t.Errorf("full item %d: %x %d %v", tc.addr, out, used, err)
		}
		bad := bytes.Clone(tc.input)
		copy(bad[tc.lengthWord*32:], word(64))
		if out, err := p.Run(bad); err != nil || !bytes.Equal(out, word(0)) {
			t.Errorf("short signature %d: %x %v", tc.addr, out, err)
		}
		cfg.AllowSelfdestructRestriction = true
		if out, err := lookupPrecompile(precompileAddr(tc.addr), cfg, perm).Run(bad); err != nil || out[tc.result] != 1 {
			t.Errorf("fixed slot %d: %x %v", tc.addr, out, err)
		}
	}
}

func TestStrictECDSAPrecompiles(t *testing.T) {
	// Vectors from PrecompiledContractsTest, BatchValidateSignContractTest
	// and ValidateMultiSignContractTest. Invalid signers are soft failures.
	hash := word(1)
	s := newSigner(7)
	infinity := append([]byte{0x41}, crypto.Keccak256(nil)[12:]...)
	sig := make([]byte, 65)
	secp256k1.Params().Gx.FillBytes(sig[:32])
	sig[63], sig[64] = 1, 27
	input := bytes.Join([][]byte{hash, word(27), sig[:64]}, nil)
	batch := encodeBatch(hash, [][]byte{s.signTron(hash), sig, s.signTron(hash)}, [][]byte{addr32Word(s.addr), addr32Word(infinity), addr32Word(s.addr)})
	_, digest := encodeMultiSign(s.addr, 0, hash, nil)
	copy(sig[32:64], digest)
	multi, _ := encodeMultiSign(s.addr, 0, hash, [][]byte{sig})
	perm := stubPerm{threshold: 1, keys: []PermissionKey{{Address: infinity, Weight: 1}}, ok: true}
	for _, strict := range []bool{false, true} {
		cfg := VMConfig{AllowSolidity059: true, AllowStrictECDSAValidation: strict}
		want := byte(1)
		if strict {
			want = 0
		}
		out, err := lookupPrecompile(precompileAddr(1), cfg, nil).Run(input)
		if err != nil || len(out) != 32*int(want) {
			t.Errorf("ecrecover strict=%v: %x %v", strict, out, err)
		}
		out, err = lookupPrecompile(precompileAddr(9), cfg, nil).Run(batch)
		if err != nil || !bytes.Equal(out[:3], []byte{1, want, 1}) {
			t.Errorf("batch strict=%v: %x %v", strict, out, err)
		}
		out, err = lookupPrecompile(precompileAddr(10), cfg, perm).Run(multi)
		if err != nil || !bytes.Equal(out, word(int(want))) {
			t.Errorf("multi strict=%v: %x %v", strict, out, err)
		}
	}
}
