package tvm

import (
	"encoding/hex"
	"testing"
)

// Real top-level deployment at mainnet block 8418292. The expectation comes
// from the confirmed creation receipt, not from this implementation.
func TestMainnetUSDTDeploymentAddress(t *testing.T) {
	owner, err := hex.DecodeString("41517591d35d313bf6a5e33098284502b045e2bc08")
	if err != nil {
		t.Fatal(err)
	}
	txID, err := hex.DecodeString("3b27180746e68744e5e2e981ae6fa54d502f2aa6e18b8a98824fd1a69069d55a")
	if err != nil {
		t.Fatal(err)
	}
	const want = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	if got := hex.EncodeToString(CreateContractAddress(owner, txID)); got != want {
		t.Fatalf("deployment address: got %s, want %s", got, want)
	}
}
