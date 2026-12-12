package crypto

import (
	"bytes"
	"strings"
	"testing"
)

func TestTransactionRecoveryHeader(t *testing.T) {
	for v := 0; v < 256; v++ {
		id, ok := transactionRecoveryID(byte(v))
		var want byte
		switch {
		case v <= 7:
			want = byte(v % 4)
		case v >= 27 && v <= 34:
			want = byte((v - 27) % 4)
		default:
			if ok {
				t.Errorf("accepted %d", v)
			}
			continue
		}
		if !ok || id != want {
			t.Errorf("%d: got %d,%v want %d", v, id, ok, want)
		}
	}
}

// TransactionCapsule.checkWeight bounds the minimum, not the exact length.
// A transaction retains its entire signed wire even when Rsv uses only 65 bytes.
func TestTransactionSignatureWireShape(t *testing.T) {
	signer, err := NewBlockSignerHex(strings.Repeat("12", 32))
	if err != nil {
		t.Fatal(err)
	}
	hash := bytes.Repeat([]byte{0x24}, 32)
	sig, err := signer.Sign(hash)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, 63, 64, 65, 66, 68} {
		for _, offset := range []byte{0, 27, 31} {
			raw := append(bytes.Clone(sig), 0x11, 0x22, 0)
			raw[64] += offset
			original := bytes.Clone(raw)
			if VerifyTransactionSignature(hash, raw[:n], signer.Address()) != (n >= 65) || !bytes.Equal(raw, original) {
				t.Errorf("transaction length %d offset %d: wrong recovery or input modified", n, offset)
			}
			if VerifyWitnessKey(hash, raw[:n], signer.Address()) != (n == 65) {
				t.Errorf("witness callback length %d offset %d", n, offset)
			}
			if VerifyBlockSignature(hash, raw[:n], signer.Address()) != (n == 65 && offset == 0) {
				t.Errorf("witness length %d offset %d: changed witness policy", n, offset)
			}
		}
	}
	if VerifyTransactionSignature(hash[:31], sig, signer.Address()) || VerifyTransactionSignature(hash, sig, make([]byte, 21)) {
		t.Fatal("accepted a truncated digest or a different account")
	}
	sig[64] = 35
	if VerifyTransactionSignature(hash, sig, signer.Address()) {
		t.Fatal("accepted invalid recovery id")
	}
}
