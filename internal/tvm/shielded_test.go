package tvm

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"os"
	"strings"
	"testing"
)

func TestShieldedGating(t *testing.T) {
	addrs := []uint64{0x1000001, 0x1000002, 0x1000003, 0x1000004}

	// Gate off: these addresses are NOT precompiles, so a
	// CALL to them is an ordinary account call — bit-for-bit faithful to getContractForAddr
	// returning null.
	off := VMConfig{AllowSolidity059: true} // shielded gate implicitly false
	for _, a := range addrs {
		if pc := lookupPrecompile(precompileAddr(a), off, nil); pc != nil {
			t.Fatalf("addr %#x should not be a precompile with the gate off", a)
		}
	}

	// Gate on: malformed proofs return false, malformed Merkle calls fail.
	on := VMConfig{AllowShieldedTRC20Transaction: true}
	wantEnergy := map[uint64]uint64{
		0x1000001: 150_000,
		0x1000002: 200_000,
		0x1000003: 150_000,
		0x1000004: 500,
	}
	for _, a := range addrs {
		pc := lookupPrecompile(precompileAddr(a), on, nil)
		if pc == nil {
			t.Fatalf("addr %#x should resolve with the gate on", a)
		}
		if got := pc.RequiredEnergy(nil); got != wantEnergy[a] {
			t.Fatalf("addr %#x energy = %d, want %d", a, got, wantEnergy[a])
		}
		got, err := pc.Run(nil)
		if a == 0x1000004 {
			if err != errPrecompileFailure || len(got) != 0 {
				t.Fatalf("invalid Merkle input: %x, %v", got, err)
			}
		} else if err != nil || !bytes.Equal(got, make([]byte, 32)) {
			t.Fatalf("addr %#x invalid proof: %x, %v", a, got, err)
		}
	}
}

func readShieldedInput(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/sapling/" + name + ".hex")
	if err != nil {
		t.Fatal(err)
	}
	in, err := hex.DecodeString(strings.Join(strings.Fields(string(b)), ""))
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestShieldedNileProofs(t *testing.T) {
	cfg := VMConfig{AllowShieldedTRC20Transaction: true}
	one := strings.Repeat("0", 63) + "1"
	zero := strings.Repeat("0", 64)
	for _, tc := range []struct {
		name    string
		addr    uint64
		want    string
		corrupt []int
	}{
		// Each offset changes a different public input, proof, signature,
		// amount, offset or count. A false proof must never return a root.
		{"mint", 0x1000001, one + one +
			"4a21cadfb5c3b19b6bad12ddf506e14d432b4bf24f2a12b4130c3cc30944903a" +
			"a9269b716c7fdd89603c832c4e9a051d17fef549b46eb128264a6d41a4f5035b",
			[]int{0, 32, 64, 96, 144, 240, 288, 320, 383, 384, 1472}},
		{"transfer", 0x1000002, one + zero +
			"bc5f40c96b6825539b558ca6014372c8733c5c409873ef0dc9d3802516fb3067",
			[]int{0, 32, 64, 96, 160, 223, 1280, 1343, 1344, 1376, 1408, 1440, 1472, 1695, 1696, 1791, 1792, 1888}},
		{"burn", 0x1000003, one, []int{0, 31, 32, 64, 96, 128, 320, 352, 415, 416, 480}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pc := lookupPrecompile(precompileAddr(tc.addr), cfg, nil)
			in := readShieldedInput(t, tc.name)
			original := bytes.Clone(in)
			energy := pc.RequiredEnergy(in)
			got, used, err := runPrecompile(pc, in, energy, cfg)
			if err != nil || used != energy || hex.EncodeToString(got) != tc.want || !bytes.Equal(original, in) {
				t.Fatalf("result %x, energy %d, err %v", got, used, err)
			}
			if got, used, err := runPrecompile(pc, in, energy-1, cfg); err != ErrOutOfEnergy || used != energy-1 || len(got) != 0 {
				t.Fatal("insufficient energy did not fail the call")
			}
			for _, i := range tc.corrupt {
				bad := bytes.Clone(in)
				bad[i] ^= 1
				got, used, err := runPrecompile(pc, bad, energy+1, cfg)
				if err != nil || used != energy || !bytes.Equal(got, make([]byte, 32)) {
					t.Fatalf("changed byte %d: %x energy=%d err=%v", i, got, used, err)
				}
			}
		})
	}
}

func TestShieldedMalformedInputs(t *testing.T) {
	mint := readShieldedInput(t, "mint")
	transfer := readShieldedInput(t, "transfer")
	reject := func(name string, p []byte, verify func([]byte) []byte) {
		t.Helper()
		if got := verify(p); got != nil {
			t.Fatalf("accepted %s: %x", name, got)
		}
	}
	for _, size := range []int{0, 31, 2079, 2080, 2368, 2464, 2752, 2753} {
		reject("empty arrays", make([]byte, size), verifyTransferProof)
	}
	bad := bytes.Clone(transfer)
	binary.BigEndian.PutUint64(bad[24:32], uint64(len(bad)-32))
	bad[len(bad)-1] = 1
	reject("truncated spend", bad, verifyTransferProof)
	bad = bytes.Clone(transfer)
	binary.BigEndian.PutUint64(bad[1304:], 1<<32-1)
	reject("full transfer tree", bad, verifyTransferProof)
	bad = bytes.Clone(mint)
	binary.BigEndian.PutUint64(bad[1496:], 1<<32)
	reject("full mint tree", bad, verifyMintProof)
	bad = bytes.Clone(mint)
	clear(bad[96:144])
	bad[96] = 0xc0
	reject("proof point at infinity", bad, verifyMintProof)
	bad = bytes.Clone(mint)
	clear(bad[32:64])
	bad[32] = 1
	reject("identity commitment", bad, verifyMintProof)
	bad = bytes.Clone(mint)
	copy(bad[320:], bytes.Repeat([]byte{0xff}, 32))
	reject("non-canonical signature scalar", bad, verifyMintProof)
}

func TestSaplingMerkleHash(t *testing.T) {
	var in [96]byte
	in[32], in[64] = 1, 1
	pc := merkleHash{}
	out, err := pc.Run(in[:])
	if err != nil || hex.EncodeToString(out) != "817de36ab2d57feb077634bca77819c8e0bd298c04f6fed0e6a83cc1356ca155" {
		t.Fatalf("first Sapling empty subtree: %x err=%v", out, err)
	}
	in[63] |= 0x80
	in[95] |= 0x80
	if also, err := pc.Run(in[:]); err != nil || !bytes.Equal(out, also) {
		t.Fatal("MerkleCRH takes 255 bits from each child")
	}
	in[31] = 62
	if _, err := pc.Run(in[:]); err != nil {
		t.Fatal(err)
	}
	in[31] = 63
	if got, used, err := runPrecompile(pc, in[:], 800, VMConfig{}); err != errPrecompileFailure || used != 800 || len(got) != 0 {
		t.Fatalf("invalid depth: %x used=%d err=%v", got, used, err)
	}
}

func TestSaplingTwoLeafFrontier(t *testing.T) {
	// Final two leaves: the second must consume the first at level zero,
	// propagate through all 32 levels and return the last hash as the root.
	left, right := [32]byte{11}, [32]byte{19}
	front := make([]byte, 33*32)
	out := insertSaplingLeaves(front, 1<<32-2, [][32]byte{left, right})
	if len(out) != 36*32 || out[31] != 1 || out[63] != 0 || out[95] != 32 {
		t.Fatalf("invalid frontier output (%d bytes)", len(out))
	}
	value := saplingMerkleHash(0, left, right)
	for i := 0; i < 32; i++ {
		if i > 0 {
			value = saplingMerkleHash(i, [32]byte{}, value)
		}
		if [32]byte(out[96+32*i:]) != value {
			t.Fatalf("wrong carry at level %d", i)
		}
	}
	if [32]byte(out[len(out)-32:]) != value {
		t.Fatal("wrong final root")
	}
}
