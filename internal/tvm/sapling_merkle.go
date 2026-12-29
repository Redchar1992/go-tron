package tvm

import (
	"math/bits"
	"sync"

	"github.com/consensys/gnark-crypto/ecc/bls12-381/fr"
	jubjub "github.com/consensys/gnark-crypto/ecc/bls12-381/twistededwards"
)

// MerkleCRH hashes a six-bit level and two 255-bit children, all low
// bit first. Each three-bit digit selects ±(1..4) times 16^i times a
// Pedersen generator. Start a new generator after every 63 digits.
const merkleDigits = (6 + 255 + 255) / 3

var merkleWindow = sync.OnceValue(func() *[merkleDigits][4]jubjub.PointExtended {
	generators := [...]string{
		"ca3c2432d4abbf7732464ec08b2e47f95edc7e836b16c979571b52d3a2879ea8",
		"9118bf4e3cc50d7be8d3fa98ebbe3a1f25d901c0421189f733fe435b7f8c5d01",
		"57d493972c50ed8098b484177f2ab28b53e88c8e6ca400e09eee4ed200152eb6",
	}
	var base jubjub.PointExtended
	var window [merkleDigits][4]jubjub.PointExtended
	for i := range window {
		if i%63 == 0 {
			g := saplingGenerator(generators[i/63])
			base.FromAffine(&g)
		}
		window[i][0] = base
		for j := 1; j < 4; j++ {
			window[i][j].Add(&window[i][j-1], &base)
		}
		base.Double(&base).Double(&base).Double(&base).Double(&base)
	}
	return &window
})

func saplingMerkleHash(level int, left, right [32]byte) (hash [32]byte) {
	window := merkleWindow()
	var sum jubjub.PointExtended
	sum.Y.SetOne()
	sum.Z.SetOne()
	add := func(i, digit int) {
		p := &window[i][digit&3]
		if digit&4 != 0 {
			var neg jubjub.PointExtended
			p = neg.Neg(p)
		}
		sum.Add(&sum, p)
	}
	add(0, level)
	add(1, level>>3)
	for i, word := range [2][32]byte{left, right} {
		for j := 0; j < 85; j++ {
			offset := 3 * j
			b := offset / 8
			digit := int(word[b])
			if b+1 < len(word) {
				digit |= int(word[b+1]) << 8
			}
			add(2+i*85+j, digit>>(offset%8))
		}
	}
	var affine jubjub.PointAffine
	affine.FromExtended(&sum)
	fr.LittleEndian.PutElement(&hash, affine.X)
	return hash
}

var emptySaplingNodes = sync.OnceValue(func() *[32][32]byte {
	var empty [32][32]byte
	empty[0][0] = 1
	for i := 1; i < len(empty); i++ {
		empty[i] = saplingMerkleHash(i-1, empty[i-1], empty[i-1])
	}
	return &empty
})

// insertSaplingLeaves returns the java-tron VerifyProof wire result:
// success, then (slot, intermediate hashes...) per leaf, then the root.
// Only the local frontier changes. The caller persists it via SSTORE.
func insertSaplingLeaves(raw []byte, count uint64, leaves [][32]byte) []byte {
	var frontier [33][32]byte
	for i := range frontier {
		copy(frontier[i][:], raw[i*32:])
	}
	out := make([]byte, 32)
	out[31] = 1
	var node [32]byte
	var slot int
	for i, leaf := range leaves {
		n := count + uint64(i)
		slot = bits.TrailingZeros64(n + 1)
		var word [32]byte
		word[31] = byte(slot)
		out = append(out, word[:]...)
		node = leaf
		for level := 0; level < slot; level++ {
			node = saplingMerkleHash(level, frontier[level], node)
			out = append(out, node[:]...)
		}
		frontier[slot] = node
	}
	last := count + uint64(len(leaves)) - 1
	empty := emptySaplingNodes()
	for level := slot; level < 32; level++ {
		if last>>level&1 != 0 {
			node = saplingMerkleHash(level, frontier[level], node)
		} else {
			node = saplingMerkleHash(level, node, empty[level])
		}
	}
	return append(out, node[:]...)
}
