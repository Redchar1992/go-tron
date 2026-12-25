package tvm

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"math/big"
	"testing"
)

func TestP256VerifyPrecompile(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte("gotron-p256-osaka-test"))
	r, s, err := ecdsa.Sign(rand.Reader, priv, hash[:])
	if err != nil {
		t.Fatal(err)
	}

	encode := func(h []byte, rv, sv, qx, qy *big.Int) []byte {
		buf := make([]byte, 160)
		copy(buf[0:32], h)
		rv.FillBytes(buf[32:64])
		sv.FillBytes(buf[64:96])
		qx.FillBytes(buf[96:128])
		qy.FillBytes(buf[128:160])
		return buf
	}

	in := encode(hash[:], r, s, priv.X, priv.Y)
	pc := p256Verify{}
	if got := pc.RequiredEnergy(in); got != 6900 {
		t.Fatalf("energy = %d, want 6900", got)
	}

	// Valid signature -> 32-byte 1.
	out, err := pc.Run(in)
	if err != nil || len(out) != 32 || out[31] != 1 {
		t.Fatalf("valid sig: out=%x err=%v, want 32-byte 1", out, err)
	}

	// High-s malleable signature (N - s) must also verify (EIP-7951 / BouncyCastle).
	nMinusS := new(big.Int).Sub(elliptic.P256().Params().N, s)
	outHigh, err := pc.Run(encode(hash[:], r, nMinusS, priv.X, priv.Y))
	if err != nil || len(outHigh) != 32 || outHigh[31] != 1 {
		t.Fatalf("high-s sig: out=%x err=%v, want 32-byte 1", outHigh, err)
	}

	// Wrong length, bad signature, point at infinity, off-curve point -> (nil, nil).
	cases := []struct {
		name string
		data []byte
	}{
		{"short", in[:159]},
		{"long", append(append([]byte(nil), in...), 0)},
		{"bad-hash", func() []byte { b := append([]byte(nil), in...); b[0] ^= 1; return b }()},
		{"zero-r", encode(hash[:], big.NewInt(0), s, priv.X, priv.Y)},
		{"zero-point", encode(hash[:], r, s, big.NewInt(0), big.NewInt(0))},
		{"off-curve", encode(hash[:], r, s, priv.X, new(big.Int).Add(priv.Y, big.NewInt(1)))},
	}
	for _, tc := range cases {
		out, err := pc.Run(tc.data)
		if err != nil || len(out) != 0 {
			t.Fatalf("%s: out=%x err=%v, want empty nil", tc.name, out, err)
		}
	}

	// Gating: only active when AllowOsaka is set.
	addr := precompileAddr(0x0100)
	if got := lookupPrecompile(addr, LatestVMConfig(), nil); got != nil {
		t.Fatalf("expected nil without AllowOsaka, got %T", got)
	}
	cfg := LatestVMConfig()
	cfg.AllowOsaka = true
	if got := lookupPrecompile(addr, cfg, nil); got == nil {
		t.Fatal("expected p256Verify with AllowOsaka=true")
	}
}
