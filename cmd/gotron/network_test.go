package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/p2p"
)

func TestCheckNetworkFile(t *testing.T) {
	// Hand-encoded application payload: field 2 = Nile version; fields
	// 4, 5 and 6 each contain the genesis hash and a default height of 0.
	id := config.NileGenesisID
	hello, err := hex.DecodeString("201094d0a36022220a20" + id + "2a220a20" + id + "32220a20" + id)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		input []byte
		valid bool
	}{
		{"identity only", nil, true},
		{"hello", hello, true},
		{"truncated", hello[:len(hello)-1], false},
		{"legacy", []byte("GTS1"), false},
		{"empty", []byte{}, false},
		{"oversize", append(hello, make([]byte, p2p.NileHelloLimit)...), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var file string
			if tc.input != nil {
				file = filepath.Join(t.TempDir(), "hello")
				if err := os.WriteFile(file, tc.input, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			err := checkNetworkFile("../../configs/nile.example.json", file, &out)
			if !tc.valid {
				if err == nil || out.Len() != 0 {
					t.Fatalf("invalid peer produced %q, err %v", out.String(), err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				Ready      *bool
				Identity   config.Identity
				PeerClaims *p2p.PeerChain
			}
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Ready == nil || *result.Ready || result.Identity.GenesisID != id ||
				(result.PeerClaims != nil) != (file != "") {
				t.Fatalf("unexpected identity report: %s", out.String())
			}
		})
	}
	var out bytes.Buffer
	if err := checkNetworkFile("../../configs/example.json", "", &out); err == nil || out.Len() != 0 {
		t.Fatal("legacy defaults are not a verified chain")
	}
}
