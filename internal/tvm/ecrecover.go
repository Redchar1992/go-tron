package tvm

import "github.com/Redchar1992/go-tron/internal/crypto"

// ecrecoverRun implements the 0x01 ecrecover precompile: recover the signer's public key
// from (hash, v, r, s) and return its 20-byte Ethereum-style address, left-padded into a
// 32-byte word. Faithful to java-tron PrecompiledContracts.ECRecover:
//
//   - input is hash(32) || v(32) || r(32) || s(32), right-padded with zeros;
//   - v must be 27 or 28 and bytes [32:63] must be zero;
//   - on any validation/recovery failure it returns an EMPTY result (the call still
//     "succeeds" — the EVM ecrecover contract reports failure as empty output, not a
//     revert);
//   - TRON deviation from its own address format: the OUTPUT is the Ethereum 20-byte
//     address (keccak(pubXY)[12:32]), NOT a 0x41-prefixed TRON address.
func ecrecoverRun(input []byte) ([]byte, error) {
	return ecrecover{}.recover(input)
}

func (e ecrecover) recover(input []byte) ([]byte, error) {
	in := rightPad(input, 0, 128)
	hash := in[0:32]
	// bytes [32:63] of v must be zero; v itself is in[63] and must be 27 or 28.
	for _, b := range in[32:63] {
		if b != 0 {
			return nil, nil
		}
	}
	v := in[63]
	if v != 27 && v != 28 {
		return nil, nil
	}

	var sig [65]byte
	copy(sig[:], in[64:])
	sig[64] = v
	addr := crypto.RecoverTVMAddress(hash, sig[:], e.strict)
	if addr == nil {
		return nil, nil
	}
	out := make([]byte, 32)
	copy(out[12:], addr[1:])
	return out, nil
}
