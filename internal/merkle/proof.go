package merkle

import (
	"bytes"
	"errors"

	"github.com/Redchar1992/go-tron/internal/crypto"
)

// Proof returns siblings bottom-up. An unpaired right edge has no sibling:
// TRON promotes that node unchanged. The leaf includes signatures and ret.
func Proof(leaves [][]byte, index int) ([][]byte, error) {
	if index < 0 || index >= len(leaves) {
		return nil, errors.New("merkle: invalid index")
	}
	for _, h := range leaves {
		if len(h) != 32 {
			return nil, errors.New("merkle: invalid leaf hash")
		}
	}
	var out [][]byte
	for len(leaves) > 1 {
		if sibling := index ^ 1; sibling < len(leaves) {
			out = append(out, bytes.Clone(leaves[sibling]))
		}
		leaves = nextLevel(leaves)
		index /= 2
	}
	return out, nil
}

func VerifyProof(root, leaf []byte, index, count int, siblings [][]byte) bool {
	if len(leaf) != 32 || len(root) != 32 || index < 0 || index >= count {
		return false
	}
	current := leaf
	for count > 1 {
		if index^1 < count {
			if len(siblings) == 0 || len(siblings[0]) != 32 {
				return false
			}
			if index%2 == 0 {
				current = crypto.Sha256(current, siblings[0])
			} else {
				current = crypto.Sha256(siblings[0], current)
			}
			siblings = siblings[1:]
		}
		index /= 2
		count = count/2 + count%2
	}
	return len(siblings) == 0 && bytes.Equal(current, root)
}
