package tvm

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"math/big"
)

// p256Verify implements the EIP-7951 / RIP-7212 secp256r1 (P-256) signature
// verification precompile at address 0x0100, gated by ALLOW_TVM_OSAKA
// (java-tron PrecompiledContracts.P256Verify).
//
// Input (exact 160 bytes): hash(32) || r(32) || s(32) || qx(32) || qy(32).
// Fixed energy cost: 6900.
// Output: 32-byte big-endian 1 on valid signature, empty slice otherwise
// (never reverts or fails the CALL).
type p256Verify struct{}

const (
	p256InputLen = 160
	p256Energy   = 6900
)

func (p256Verify) RequiredEnergy(_ []byte) uint64 { return p256Energy }

func (p256Verify) Run(in []byte) ([]byte, error) {
	if len(in) != p256InputLen {
		return nil, nil
	}
	curve := elliptic.P256()
	params := curve.Params()

	hash := in[0:32]
	r := new(big.Int).SetBytes(in[32:64])
	s := new(big.Int).SetBytes(in[64:96])
	qx := new(big.Int).SetBytes(in[96:128])
	qy := new(big.Int).SetBytes(in[128:160])

	if r.Sign() <= 0 || r.Cmp(params.N) >= 0 || s.Sign() <= 0 || s.Cmp(params.N) >= 0 {
		return nil, nil
	}
	if qx.Sign() < 0 || qx.Cmp(params.P) >= 0 || qy.Sign() < 0 || qy.Cmp(params.P) >= 0 {
		return nil, nil
	}
	if qx.Sign() == 0 && qy.Sign() == 0 {
		return nil, nil
	}
	if !curve.IsOnCurve(qx, qy) {
		return nil, nil
	}

	pub := &ecdsa.PublicKey{Curve: curve, X: qx, Y: qy}
	if !ecdsa.Verify(pub, hash, r, s) {
		return nil, nil
	}
	out := make([]byte, 32)
	out[31] = 1
	return out, nil
}
