package tvm

import (
	"encoding/binary"
	"math"

	jubjub "github.com/consensys/gnark-crypto/ecc/bls12-381/twistededwards"
)

// TIP-135. The proof contracts return a zero word on invalid input or
// verification failure. MerkleHash alone signals a failed CALL.
const (
	energyVerifyMintProof     = 150_000
	energyVerifyTransferProof = 200_000
	energyVerifyBurnProof     = 150_000
	energyMerkleHash          = 500
	saplingTreeWidth          = 1 << 32
)

type shieldedProof struct {
	energy uint64
	verify func([]byte) []byte
}

func (p shieldedProof) RequiredEnergy([]byte) uint64 { return p.energy }
func (p shieldedProof) Run(data []byte) ([]byte, error) {
	if out := p.verify(data); out != nil {
		return out, nil
	}
	return make([]byte, 32), nil
}

type merkleHash struct{}

func (merkleHash) RequiredEnergy([]byte) uint64 { return energyMerkleHash }
func (merkleHash) Run(data []byte) ([]byte, error) {
	if len(data) < 96 || saplingLong(data) >= 63 {
		return nil, errPrecompileFailure
	}
	hash := saplingMerkleHash(int(data[31]), [32]byte(data[32:64]), [32]byte(data[64:96]))
	return hash[:], nil
}

// DataWord.longValueSafe saturates at Long.MAX_VALUE on overflow.
func saplingLong(word []byte) int64 {
	if [24]byte(word[:24]) != ([24]byte{}) || word[24]&0x80 != 0 {
		return math.MaxInt64
	}
	return int64(binary.BigEndian.Uint64(word[24:32]))
}

func verifyMintProof(data []byte) []byte {
	if len(data) != 1504 {
		return nil
	}
	count := saplingLong(data[1472:])
	if count >= saplingTreeWidth {
		return nil
	}
	cv, ok := checkSaplingOutput(data[:288])
	if !ok {
		return nil
	}
	cv.Neg(&cv)
	if !verifyBinding(cv, -saplingLong(data[352:384]), data[288:352], data[384:416]) {
		return nil
	}
	return insertSaplingLeaves(data[416:1472], uint64(count), [][32]byte{[32]byte(data[:32])})
}

func verifyBurnProof(data []byte) []byte {
	if len(data) != 512 {
		return nil
	}
	hash := data[480:]
	cv, ok := checkSaplingSpend(data[:320], data[320:384], hash)
	if !ok || !verifyBinding(cv, saplingLong(data[384:416]), data[416:480], hash) {
		return nil
	}
	out := make([]byte, 32)
	out[31] = 1
	return out
}

// Read a length-prefixed transfer array without trusting the offset or
// allocating from a caller-supplied length. Each array has 1 or 2 entries.
func saplingArray(data, offset []byte, width int) [][]byte {
	start := saplingLong(offset)
	if start > int64(len(data)-32) {
		return nil
	}
	count := saplingLong(data[start:])
	if count < 1 || count > 2 {
		return nil
	}
	body := data[start+32:]
	if int(count)*width > len(body) {
		return nil
	}
	items := make([][]byte, count)
	for i := range items {
		items[i] = body[i*width : (i+1)*width]
	}
	return items
}

func verifyTransferProof(data []byte) []byte {
	switch len(data) {
	case 2080, 2368, 2464, 2752:
	default:
		return nil
	}
	count := saplingLong(data[1280:])
	if count >= saplingTreeWidth-1 {
		return nil
	}
	spends := saplingArray(data, data[:32], 320)
	auth := saplingArray(data, data[32:64], 64)
	outputs := saplingArray(data, data[64:96], 288)
	if len(spends) == 0 || len(spends) != len(auth) || len(outputs) == 0 {
		return nil
	}
	// Nullifiers and output note commitments must each be distinct.
	for _, items := range [][][]byte{spends, outputs} {
		if len(items) == 2 && [32]byte(items[0]) == [32]byte(items[1]) {
			return nil
		}
	}
	hash := data[160:192]
	var sum jubjub.PointAffine
	sum.Y.SetOne()
	for i, spend := range spends {
		cv, ok := checkSaplingSpend(spend, auth[i], hash)
		if !ok {
			return nil
		}
		sum.Add(&sum, &cv)
	}
	leaves := make([][32]byte, len(outputs))
	for i, output := range outputs {
		cv, ok := checkSaplingOutput(output)
		if !ok {
			return nil
		}
		cv.Neg(&cv)
		sum.Add(&sum, &cv)
		leaves[i] = [32]byte(output)
	}
	if !verifyBinding(sum, saplingLong(data[192:224]), data[96:160], hash) {
		return nil
	}
	return insertSaplingLeaves(data[224:1280], uint64(count), leaves)
}
