package merkle

import (
	"bytes"
	"testing"

	"github.com/Redchar1992/go-tron/internal/crypto"
)

func TestPromotedEdgeProof(t *testing.T) {
	a, b, c := crypto.Sha256([]byte("a")), crypto.Sha256([]byte("b")), crypto.Sha256([]byte("c"))
	ab := crypto.Sha256(a, b)
	root := crypto.Sha256(ab, c)
	p, e := Proof([][]byte{a, b, c}, 2)
	if e != nil || len(p) != 1 || !bytes.Equal(p[0], ab) || !VerifyProof(root, c, 2, 3, p) {
		t.Fatal("invalid odd-edge proof", e)
	}
	if VerifyProof(root, c, 2, 3, [][]byte{c, ab}) || VerifyProof(root, c, 1, 3, p) || VerifyProof(root, b, 2, 3, p) || VerifyProof(root, c, 2, 3, nil) {
		t.Fatal("accepted duplicate, misplaced or missing sibling")
	}
	if !VerifyProof(a, a, 0, 1, nil) || VerifyProof(a, a, 0, 0, nil) {
		t.Fatal("single/empty tree")
	}
}
