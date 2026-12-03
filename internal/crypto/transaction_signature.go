package crypto

// VerifyTransactionSignature checks a 65-byte secp256k1 TRON transaction
// signature against an individual key's address. This does not resolve an
// account's permission set or threshold. Rsv.fromSignature and
// ECKey.signatureToKeyBytes accept both recovery ids and compact headers.
// BlockCapsule also uses this decoder for the witness signature; signer can be the
// authorized witness-permission key rather than the account declared in the header.
// Normalize only the verification copy: the block Merkle leaf uses the wire bytes.
func VerifyTransactionSignature(digest, signature, signer []byte) bool {
	if len(signature) != 65 {
		return false
	}
	id, ok := transactionRecoveryID(signature[64])
	if !ok {
		return false
	}
	var copySig [65]byte
	copy(copySig[:], signature)
	copySig[64] = id
	return VerifyBlockSignature(digest, copySig[:], signer)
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
