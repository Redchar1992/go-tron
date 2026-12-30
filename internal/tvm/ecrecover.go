package tvm

import "github.com/Redchar1992/go-tron/internal/crypto"

// ecrecoverRun implements java-tron's ECRecover (0x01). It returns the signer's
// 21-byte TRON address left-padded to a 32-byte word, with 0x41 at byte 11.
// Input is hash(32) || v(32) || r(32) || s(32), right-padded with zeros.
// Invalid signatures produce an empty result and the call still succeeds.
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
	copy(out[11:], addr)
	return out, nil
}
