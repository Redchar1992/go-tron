package tvm

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"math/big"
	"sync"

	bls "github.com/consensys/gnark-crypto/ecc/bls12-381"
	"github.com/consensys/gnark-crypto/ecc/bls12-381/fr"
	jubjub "github.com/consensys/gnark-crypto/ecc/bls12-381/twistededwards"
)

// Bellman verification-key prefixes of the public Sapling parameters. See
// sapling/README.md for provenance and exact lengths. No proving data is used.
//
//go:embed sapling/output.vk
var saplingOutputVK []byte

//go:embed sapling/spend.vk
var saplingSpendVK []byte

var (
	outputVerifier = sync.OnceValue(func() *saplingVerifier { return loadSaplingVK(saplingOutputVK, 5) })
	spendVerifier  = sync.OnceValue(func() *saplingVerifier { return loadSaplingVK(saplingSpendVK, 7) })
)

type saplingVerifier struct {
	alpha              bls.G1Affine
	beta, gamma, delta bls.G2Affine
	ic                 []bls.G1Affine
}

// The two extra G1 points in Bellman's encoding are unused by the verifier.
func loadSaplingVK(data []byte, inputs int) *saplingVerifier {
	if len(data) != 868+96*(inputs+1) || binary.BigEndian.Uint32(data[864:868]) != uint32(inputs+1) {
		panic("invalid embedded Sapling verification key size")
	}
	var vk saplingVerifier
	var unused bls.G1Affine
	r := bytes.NewReader(data)
	decoder := bls.NewDecoder(r)
	for _, p := range []any{&vk.alpha, &unused, &vk.beta, &vk.gamma, &unused, &vk.delta, &vk.ic} {
		if err := decoder.Decode(p); err != nil {
			panic(err)
		}
	}
	if r.Len() != 0 || len(vk.ic) != inputs+1 {
		panic("invalid embedded Sapling verification key")
	}
	return &vk
}

func (vk *saplingVerifier) verify(proof []byte, inputs ...fr.Element) bool {
	if len(proof) != 192 || len(inputs)+1 != len(vk.ic) {
		return false
	}
	// Use exact compressed lengths. SetBytes checks canonical coordinates,
	// curve membership and the prime-order subgroups. Bellman also rejects infinity.
	var a, c bls.G1Affine
	var b bls.G2Affine
	if _, err := a.SetBytes(proof[:48]); err != nil || a.IsInfinity() {
		return false
	}
	if _, err := b.SetBytes(proof[48:144]); err != nil || b.IsInfinity() {
		return false
	}
	if _, err := c.SetBytes(proof[144:]); err != nil || c.IsInfinity() {
		return false
	}
	var acc bls.G1Jac
	acc.FromAffine(&vk.ic[0])
	var term bls.G1Affine
	var scalar big.Int
	for i := range inputs {
		term.ScalarMultiplication(&vk.ic[i+1], inputs[i].BigInt(&scalar))
		acc.AddMixed(&term)
	}
	term.FromJacobian(&acc)
	a.Neg(&a)
	ok, err := bls.PairingCheck([]bls.G1Affine{a, vk.alpha, term, c}, []bls.G2Affine{b, vk.beta, vk.gamma, vk.delta})
	return err == nil && ok
}

// Sapling public inputs are field elements in little-endian order. The
// contract supplies a full 256-bit nullifier, packed into 254 + 2 bits.
func checkSaplingSpend(spend, auth, hash []byte) (jubjub.PointAffine, bool) {
	anchor, err := fr.LittleEndian.Element((*[32]byte)(spend[32:64]))
	cv, cvOK := decodeJubjub(spend[64:96])
	rk, rkOK := decodeJubjub(spend[96:128])
	if err != nil || !cvOK || !rkOK || smallOrder(&cv) || smallOrder(&rk) ||
		!verifyRedJubjub(&spendAuthBase, &rk, auth, hash) {
		return cv, false
	}
	nf := [32]byte(spend[:32])
	high := fr.NewElement(uint64(nf[31] >> 6))
	nf[31] &= 0x3f
	low, _ := fr.LittleEndian.Element(&nf)
	return cv, spendVerifier().verify(spend[128:], rk.X, rk.Y, cv.X, cv.Y, anchor, low, high)
}

func checkSaplingOutput(output []byte) (jubjub.PointAffine, bool) {
	cm, err := fr.LittleEndian.Element((*[32]byte)(output[:32]))
	cv, cvOK := decodeJubjub(output[32:64])
	epk, epkOK := decodeJubjub(output[64:96])
	if err != nil || !cvOK || !epkOK || smallOrder(&cv) || smallOrder(&epk) {
		return cv, false
	}
	return cv, outputVerifier().verify(output[96:], cv.X, cv.Y, epk.X, epk.Y, cm)
}
