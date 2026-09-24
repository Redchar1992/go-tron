package crypto

import (
	"bytes"
	"testing"
)

func TestBlockSignerRoundTrip(t *testing.T) {
	signer, err := NewBlockSignerHex("0x0000000000000000000000000000000000000000000000000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	digest := Sha256([]byte("block-id"))
	sig, err := signer.Sign(digest)
	if err != nil {
		t.Fatal(err)
	}
	if len(sig) != 65 || !VerifyBlockSignature(digest, sig, signer.Address()) {
		t.Fatalf("signature did not recover signer: addr=%x sig=%x", signer.Address(), sig)
	}
	wrongDigest := Sha256([]byte("different-block"))
	if VerifyBlockSignature(wrongDigest, sig, signer.Address()) {
		t.Fatal("signature verified against a different digest")
	}
	witness := append([]byte(nil), signer.Address()...)
	witness[20] ^= 1
	if VerifyBlockSignature(digest, sig, witness) {
		t.Fatal("signature verified for a different witness address")
	}
	if bytes.Equal(sig, make([]byte, 65)) {
		t.Fatal("signer returned an all-zero signature")
	}
}

func TestBlockSignerRejectsMalformedInputs(t *testing.T) {
	signer, err := NewBlockSignerHex("01")
	if err == nil || signer != nil {
		t.Fatal("accepted a short private key")
	}
	signer, err = NewBlockSignerHex("zz")
	if err == nil || signer != nil {
		t.Fatal("accepted malformed private key")
	}
	if VerifyBlockSignature(make([]byte, 31), make([]byte, 65), make([]byte, 21)) {
		t.Fatal("accepted malformed digest")
	}
}
