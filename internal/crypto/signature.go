package crypto

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

var (
	ErrSignatureLength = errors.New("crypto: witness signature must be 65 bytes")
	ErrSignatureHash   = errors.New("crypto: signature digest must be 32 bytes")
)

// BlockSigner is a local secp256k1 signer for witness blocks. Key custody remains the
// caller's responsibility; Node can source the key from a process environment, while
// deployments that use an HSM/KMS can implement consensus.Signer directly.
type BlockSigner struct {
	key     *secp256k1.PrivateKey
	address []byte
}

// NewBlockSignerHex constructs a signer from a 32-byte private key encoded as hex.
func NewBlockSignerHex(encoded string) (*BlockSigner, error) {
	b, err := hex.DecodeString(trimHexPrefix(encoded))
	if err != nil {
		return nil, fmt.Errorf("crypto: decode witness private key: %w", err)
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("crypto: witness private key must be 32 bytes, got %d", len(b))
	}
	key := secp256k1.PrivKeyFromBytes(b)
	return &BlockSigner{key: key, address: publicKeyAddress(key.PubKey().SerializeUncompressed())}, nil
}

// Address returns the 21-byte TRON address derived from the private key.
func (s *BlockSigner) Address() []byte {
	if s == nil {
		return nil
	}
	return append([]byte(nil), s.address...)
}

// Sign returns TRON's [r || s || recovery-id] 65-byte witness signature format. The
// underlying secp256k1 library emits [27+recovery-id || r || s], so only the wire order is
// rearranged; the digest is signed directly (the caller supplies SHA-256(header.raw), not the height-prefixed block ID).
func (s *BlockSigner) Sign(digest []byte) ([]byte, error) {
	if s == nil || s.key == nil {
		return nil, errors.New("crypto: nil block signer")
	}
	if len(digest) != 32 {
		return nil, ErrSignatureHash
	}
	compact := ecdsa.SignCompact(s.key, digest, false)
	if len(compact) != 65 || compact[0] < 27 || compact[0] > 34 {
		return nil, errors.New("crypto: invalid compact signature")
	}
	out := make([]byte, 65)
	copy(out, compact[1:])
	out[64] = compact[0] - 27
	return out, nil
}

// VerifyBlockSignature recovers the secp256k1 public key and checks that its TRON
// address is the witness address carried by the block header.
func VerifyBlockSignature(digest, signature, witness []byte) bool {
	if len(digest) != 32 || len(signature) != 65 || len(witness) != 21 {
		return false
	}
	recovery := signature[64]
	if recovery > 3 {
		return false
	}
	compact := make([]byte, 65)
	compact[0] = 27 + recovery
	copy(compact[1:], signature[:64])
	pub, _, err := ecdsa.RecoverCompact(compact, digest)
	if err != nil {
		return false
	}
	return bytes.Equal(publicKeyAddress(pub.SerializeUncompressed()), witness)
}

func publicKeyAddress(uncompressed []byte) []byte {
	if len(uncompressed) != 65 || uncompressed[0] != 4 {
		return nil
	}
	hash := Keccak256(uncompressed[1:])
	return append([]byte{0x41}, hash[len(hash)-20:]...)
}

func trimHexPrefix(s string) string {
	if len(s) >= 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		return s[2:]
	}
	return s
}
