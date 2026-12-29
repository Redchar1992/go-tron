package tvm

import (
	"encoding/binary"
	"encoding/hex"
	"math/big"
	"slices"

	"github.com/consensys/gnark-crypto/ecc/bls12-381/fr"
	jubjub "github.com/consensys/gnark-crypto/ecc/bls12-381/twistededwards"
)

// Compressed Jubjub generators from zcash/sapling-crypto, src/constants.rs.
var (
	jubjubCurve   = jubjub.GetEdwardsCurve()
	valueBase     = saplingGenerator("d7c86706f5817aa718cd1cfad03233bcd64a7789fd9422d3b17af6823a7e6ac6")
	bindingBase   = saplingGenerator("8b6a0b38b9faae3c3b803b47b0f146ad50ab221e6e2afbe6dbde45cba9d381ed")
	spendAuthBase = saplingGenerator("30b5f2aaad325630bcdddbce4d67656d05fd1cc2d037bb5375b6e96d9e01a1d7")
)

func saplingGenerator(encoded string) jubjub.PointAffine {
	b, err := hex.DecodeString(encoded)
	p, ok := decodeJubjub(b)
	if err != nil || !ok || smallOrder(&p) {
		panic("invalid embedded Sapling generator")
	}
	return p
}

// Sapling encodes v in little endian, with the parity of u in bit 255.
// gnark's Edwards point encoding uses a different sign convention.
func decodeJubjub(data []byte) (jubjub.PointAffine, bool) {
	var p jubjub.PointAffine
	if len(data) != 32 {
		return p, false
	}
	raw := [32]byte(data)
	sign := raw[31] >> 7
	raw[31] &= 0x7f
	v, err := fr.LittleEndian.Element(&raw)
	if err != nil {
		return p, false
	}
	// -u² + v² = 1 + d u² v²
	one := fr.One()
	var vv, num, den fr.Element
	vv.Square(&v)
	num.Sub(&vv, &one)
	den.Mul(&vv, &jubjubCurve.D).Add(&den, &one)
	num.Div(&num, &den)
	if p.X.Sqrt(&num) == nil || (p.X.IsZero() && sign != 0) {
		return p, false
	}
	if p.X.Bytes()[31]&1 != sign {
		p.X.Neg(&p.X)
	}
	p.Y = v
	return p, true
}

func encodeJubjub(p *jubjub.PointAffine) (raw [32]byte) {
	fr.LittleEndian.PutElement(&raw, p.Y)
	raw[31] |= (p.X.Bytes()[31] & 1) << 7
	return raw
}

func smallOrder(p *jubjub.PointAffine) bool {
	var q jubjub.PointExtended
	q.FromAffine(p)
	q.Double(&q).Double(&q).Double(&q)
	return q.IsZero()
}

// RedJubjub uses BLAKE2b-512 with a 16-byte personalization. Both
// SpendAuth and Binding sign the same fixed-length form R || vk || sighash.
func redJubjubChallenge(r, vk, hash [32]byte) *big.Int {
	h := blake2bIV
	h[0] ^= 0x01010040
	personal := []byte("Zcash_RedJubjubH")
	h[6] ^= binary.LittleEndian.Uint64(personal)
	h[7] ^= binary.LittleEndian.Uint64(personal[8:])
	var m [16]uint64
	for i, part := range [3][32]byte{r, vk, hash} {
		for j := 0; j < 4; j++ {
			m[4*i+j] = binary.LittleEndian.Uint64(part[8*j:])
		}
	}
	blake2bF(&h, m, 96, 0, true, 12)
	var digest [64]byte
	for i, word := range h {
		binary.BigEndian.PutUint64(digest[56-8*i:], word)
	}
	c := new(big.Int).SetBytes(digest[:])
	return c.Mod(c, &jubjubCurve.Order)
}

func verifyRedJubjub(base, vk *jubjub.PointAffine, sig, hash []byte) bool {
	if len(sig) != 64 || len(hash) != 32 {
		return false
	}
	r, ok := decodeJubjub(sig[:32])
	sBytes := [32]byte(sig[32:])
	slices.Reverse(sBytes[:])
	s := new(big.Int).SetBytes(sBytes[:])
	if !ok || s.Cmp(&jubjubCurve.Order) >= 0 {
		return false
	}
	c := redJubjubChallenge([32]byte(sig[:32]), encodeJubjub(vk), [32]byte(hash))
	var lhs, rhs jubjub.PointAffine
	lhs.ScalarMultiplication(base, s)
	rhs.ScalarMultiplication(vk, c)
	rhs.Add(&rhs, &r)
	lhs.Neg(&lhs).Add(&lhs, &rhs)
	return smallOrder(&lhs)
}

// The binding verification key commits to the difference between shielded
// inputs and outputs, less the transparent value balance.
func verifyBinding(sum jubjub.PointAffine, value int64, sig, hash []byte) bool {
	var v jubjub.PointAffine
	v.ScalarMultiplication(&valueBase, big.NewInt(value))
	v.Neg(&v)
	sum.Add(&sum, &v)
	return verifyRedJubjub(&bindingBase, &sum, sig, hash)
}
