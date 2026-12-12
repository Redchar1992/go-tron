package crypto

import (
	"bytes"
	"errors"

	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// RecoverTransactionAddress mirrors TransactionCapsule.checkWeight and
// Rsv.fromSignature. The wire may include trailing bytes (e.g. #162 in
// block 86495208). Use r, s and byte 64 only for recovery, never truncate
// the serialized transaction: both the Merkle leaf and bandwidth include
// the suffix. Witness validation has a separate, exact-length policy.
func RecoverTransactionAddress(digest, signature []byte) ([]byte, error) {
	if len(digest) != 32 {
		return nil, ErrSignatureHash
	}
	if len(signature) < 65 {
		return nil, errors.New("crypto: transaction signature shorter than 65 bytes")
	}
	id, ok := transactionRecoveryID(signature[64])
	if !ok {
		return nil, errors.New("crypto: invalid transaction recovery id")
	}
	var compact [65]byte
	compact[0] = 27 + id
	copy(compact[1:], signature[:64])
	pub, _, err := ecdsa.RecoverCompact(compact[:], digest)
	if err != nil {
		return nil, err
	}
	return publicKeyAddress(pub.SerializeUncompressed()), nil
}

// VerifyTransactionSignature checks a single key, not its permission or weight.
func VerifyTransactionSignature(digest, signature, signer []byte) bool {
	if len(signer) != 21 {
		return false
	}
	address, err := RecoverTransactionAddress(digest, signature)
	return err == nil && bytes.Equal(address, signer)
}

// VerifyWitnessKey is the consensus callback for declared and delegated
// witness keys. Permit compact recovery headers as before, but never a
// transaction-style trailing suffix on a block signature.
func VerifyWitnessKey(digest, signature, key []byte) bool {
	return len(signature) == 65 && VerifyTransactionSignature(digest, signature, key)
}

func transactionRecoveryID(v byte) (byte, bool) {
	if v < 27 {
		v += 27
	}
	if v < 27 || v > 34 {
		return 0, false
	}
	if v >= 31 {
		v -= 4
	}
	return v - 27, true
}
