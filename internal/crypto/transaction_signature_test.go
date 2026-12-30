package crypto

import (
	"bytes"
	"math/big"
	"strings"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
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

func TestConsensusSignatureRules(t *testing.T) {
	signer, err := NewBlockSignerHex(strings.Repeat("4d", 32))
	if err != nil {
		t.Fatal(err)
	}
	hash := Sha256([]byte("GreatVoyage-v4.8.3"))
	sig, err := signer.Sign(hash)
	if err != nil {
		t.Fatal(err)
	}
	for _, strict := range []bool{false, true} {
		for _, n := range []int{0, 64, 65, 66, 67, 68, 69, 97} {
			for _, offset := range []byte{0, 4, 27, 31} {
				wire := append(bytes.Clone(sig), make([]byte, 32)...)
				wire[64] += offset
				original := bytes.Clone(wire)
				got, err := RecoverConsensusAddress(hash, wire[:n], strict)
				valid := n >= 65 && (!strict || n <= 68)
				if (err == nil) != valid || valid && !bytes.Equal(got, signer.Address()) || !bytes.Equal(original, wire) {
					t.Errorf("strict=%v length=%d header offset=%d got %x, %v", strict, n, offset, got, err)
				}
			}
		}
		for _, v := range []byte{8, 26, 35, 127, 255} {
			bad := bytes.Clone(sig)
			bad[64] = v
			if _, err := RecoverConsensusAddress(hash, bad, strict); err == nil {
				t.Errorf("accepted v=%d, strict=%v", v, strict)
			}
		}
		if _, err := RecoverConsensusAddress(hash[:31], sig, strict); err == nil {
			t.Fatal("accepted short digest")
		}
	}
	if got := RecoverTVMAddress(hash, append(bytes.Clone(sig), make([]byte, 35)...), true); !bytes.Equal(got, signer.Address()) {
		t.Fatalf("strict TVM prefix recovery: %x", got)
	}
}

func TestStrictECDSAComponents(t *testing.T) {
	signer, err := NewBlockSignerHex(strings.Repeat("2b", 32))
	if err != nil {
		t.Fatal(err)
	}
	hash := Sha256([]byte("strict ECDSA"))
	sig, err := signer.Sign(hash)
	if err != nil {
		t.Fatal(err)
	}
	n := secp256k1.Params().N
	for _, off := range []int{0, 32} {
		for _, value := range []*big.Int{big.NewInt(0), n, new(big.Int).Add(n, big.NewInt(1))} {
			raw := bytes.Clone(sig)
			value.FillBytes(raw[off : off+32])
			if _, err := RecoverConsensusAddress(hash, raw, true); err == nil {
				t.Errorf("accepted scalar at %d = %x", off, value)
			}
			for _, strict := range []bool{false, true} {
				if RecoverTVMAddress(hash, raw, strict) != nil {
					t.Errorf("TVM accepted scalar at %d = %x, strict=%v", off, value, strict)
				}
			}
		}
	}
	// ECKeyTest.testStrictRecoveryBoundsAndHighS explicitly allows high s.
	s := new(big.Int).SetBytes(sig[32:64])
	s.Sub(n, s).FillBytes(sig[32:64])
	sig[64] ^= 1
	if got, err := RecoverConsensusAddress(hash, sig, true); err != nil || !bytes.Equal(got, signer.Address()) {
		t.Fatalf("high s: %x %v", got, err)
	}
}

func TestConsensusRecoveryInfinity(t *testing.T) {
	// ECKeyTest.testStrictRecoveryRejectsPointAtInfinity.
	hash, sig := make([]byte, 32), make([]byte, 65)
	hash[31], sig[63], sig[64] = 1, 1, 27
	secp256k1.Params().Gx.FillBytes(sig[:32])
	want := append([]byte{0x41}, Keccak256(nil)[12:]...)
	if addr, err := RecoverConsensusAddress(hash, sig, false); err != nil || !bytes.Equal(addr, want) {
		t.Fatalf("legacy %x, %v", addr, err)
	}
	if _, err := RecoverConsensusAddress(hash, sig, true); err == nil {
		t.Fatal("accepted infinity after TIP-935")
	}
	// Invalid recovery point, even before TIP-935.
	clear(sig[:32])
	sig[31] = 5
	if _, err := RecoverConsensusAddress(hash, sig, false); err == nil {
		t.Fatal("accepted invalid R")
	}
}
