package crypto

import (
	"bytes"
	"errors"
	"math/big"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// ValidSignatureLength is SignUtils.isValidLength. Wallet admission always
// applies this bound. Historical block consensus applies it only after #100.
func ValidSignatureLength(n int) bool { return n >= 65 && n <= 68 }

// RecoverTransactionAddress is the historical transaction fixture helper.
func RecoverTransactionAddress(digest, signature []byte) ([]byte, error) {
	return RecoverConsensusAddress(digest, signature, false)
}

// RecoverConsensusAddress mirrors TransactionCapsule.checkWeight and
// BlockCapsule.validateSignature. Recover only the RSV prefix, preserving
// trailing bytes for the Merkle leaf and bandwidth (e.g. block 86495208).
func RecoverConsensusAddress(digest, signature []byte, strict bool) ([]byte, error) {
	if len(digest) != 32 {
		return nil, ErrSignatureHash
	}
	if len(signature) < 65 || strict && !ValidSignatureLength(len(signature)) {
		return nil, errors.New("crypto: invalid consensus signature length")
	}
	id, ok := transactionRecoveryID(signature[64])
	if !ok {
		return nil, errors.New("crypto: invalid transaction recovery id")
	}
	return recoverSigner(digest, signature, id, strict)
}

// RecoverTVMAddress applies ECDSASignature.validateComponents in both modes.
// The caller handles the v word for ECRecover. Signature arrays use Rsv.
// TIP-935 leaves the calldata suffix outside the length check.
func RecoverTVMAddress(digest, signature []byte, strict bool) []byte {
	if len(digest) != 32 || len(signature) < 65 {
		return nil
	}
	v := signature[64]
	if v < 27 {
		v += 27
	}
	if v != 27 && v != 28 {
		return nil
	}
	addr, _ := recoverSigner(digest, signature, v-27, strict)
	return addr
}

func recoverSigner(digest, signature []byte, id byte, strict bool) ([]byte, error) {
	// RecoverCompact enforces 1 <= r,s < n (including high s), validates
	// the recovery point and rejects a recovered point at infinity.
	var compact [65]byte
	compact[0] = 27 + id
	copy(compact[1:], signature[:64])
	pub, _, err := ecdsa.RecoverCompact(compact[:], digest)
	if err != nil {
		// Decred reports both an invalid R and infinity as ErrPointNotOnCurve.
		// Only the latter had an address before TIP-935. Bouncy Castle encoded
		// infinity as {0}, then Hash.computeAddress skipped the prefix.
		if !strict && errors.Is(err, ecdsa.ErrPointNotOnCurve) && validRecoveryPoint(signature[:32], id) {
			return append([]byte{0x41}, Keccak256(nil)[12:]...), nil
		}
		return nil, err
	}
	return publicKeyAddress(pub.SerializeUncompressed()), nil
}

func validRecoveryPoint(r []byte, id byte) bool {
	var enc [33]byte
	enc[0] = 2 + id%2
	copy(enc[1:], r)
	if id >= 2 {
		x := new(big.Int).SetBytes(r)
		x.Add(x, secp256k1.Params().N)
		if x.BitLen() > 256 {
			return false
		}
		x.FillBytes(enc[1:])
	}
	_, err := secp256k1.ParsePubKey(enc[:])
	return err == nil
}

// VerifyTransactionSignature checks a single key, not its permission or weight.
func VerifyTransactionSignature(digest, signature, signer []byte) bool {
	if len(signer) != 21 {
		return false
	}
	address, err := RecoverTransactionAddress(digest, signature)
	return err == nil && bytes.Equal(address, signer)
}

// WitnessVerifier binds the consensus check to the parent's TIP-935 state.
func WitnessVerifier(strict bool) func(digest, signature, key []byte) bool {
	return func(digest, signature, key []byte) bool {
		addr, err := RecoverConsensusAddress(digest, signature, strict)
		return err == nil && bytes.Equal(addr, key)
	}
}

// VerifyWitnessKey retains the exact-length policy of detached fixture checks.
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
