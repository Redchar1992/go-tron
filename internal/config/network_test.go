package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNileProfile(t *testing.T) {
	c, err := Load("../../configs/nile.example.json")
	if err != nil {
		t.Fatal(err)
	}
	id, err := c.NetworkIdentity()
	if err != nil || id == nil || id.Network != "nile" || id.P2PVersion != 201910292 ||
		id.ChainID != "0xcd8690dc" || id.GenesisID != NileGenesisID {
		t.Fatalf("identity = %+v, err = %v", id, err)
	}
	if c.HTTP.Enable || c.GRPC.Enable || c.JSONRPC.Enable || len(c.Net.Peers) != 0 ||
		c.Storage.Dir == Default().Storage.Dir || c.Witness != (Witness{}) {
		t.Fatal("preflight must not configure live services or reuse the default database")
	}
	for _, path := range []string{"", "../../configs/example.json"} {
		other, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if id, err := other.NetworkIdentity(); err != nil || id != nil {
			t.Fatalf("legacy config %q acquired an identity: %+v, %v", path, id, err)
		}
	}
}

func TestMainnetProfile(t *testing.T) {
	c, err := Load("../../configs/mainnet-sync.example.json")
	if err != nil {
		t.Fatal(err)
	}
	id, err := c.NetworkIdentity()
	if err != nil || id == nil || id.Network != "mainnet" || id.P2PVersion != MainnetP2PVersion ||
		id.ChainID != MainnetChainID || id.GenesisID != MainnetGenesisID || id.TxTrieRoot != mainnetTxTrieRoot {
		t.Fatalf("mainnet identity = %+v, err = %v", id, err)
	}
	if len(c.Net.Peers) == 0 {
		t.Fatal("mainnet-sync.example.json should include seed peers")
	}
	if len(c.Net.DNSTrees) == 0 {
		t.Fatal("mainnet-sync.example.json should include official TRON DNS discovery tree")
	}
	for _, tc := range []struct {
		name, want string
		mutate     func(*Config)
	}{
		{"nile p2pVersion", "p2pVersion", func(c *Config) { c.Net.P2PVersion = NileP2PVersion }},
		{"nile chainId", "chainId", func(c *Config) { c.ChainID = NileChainID }},
		{"altered genesis balance", "txTrieRoot", func(c *Config) { c.Genesis.Assets[0].Balance++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad, err := Load("../../configs/mainnet-sync.example.json")
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(bad)
			if _, err := bad.NetworkIdentity(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q error, got %v", tc.want, err)
			}
		})
	}
}

func TestNileRejectsMixedIdentities(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		change      func(*Config)
	}{
		{"unknown", "unsupported network", func(c *Config) { c.Network = "ni1e" }},
		{"missing name", "explicit network", func(c *Config) { c.Network = "" }},
		{"unlabelled genesis", "Nile genesis", func(c *Config) {
			c.Network, c.ChainID, c.Net.P2PVersion = "", "", 11111
		}},
		{"mainnet version", "p2pVersion", func(c *Config) { c.Net.P2PVersion = 11111 }},
		{"version as chain ID", "chainId", func(c *Config) { c.ChainID = "201910292" }},
		{"mainnet chain", "chainId", func(c *Config) { c.ChainID = "0x2b6653dc" }},
		{"no chain", "chainId", func(c *Config) { c.ChainID = "" }},
		{"no genesis", "genesis block 0", func(c *Config) { c.Genesis = nil }},
		{"nonzero height", "genesis block 0", func(c *Config) { c.Genesis.Number = 1 }},
		{"changed time", "genesis block ID", func(c *Config) { c.Genesis.Timestamp++ }},
		{"different parent", "genesis block ID", func(c *Config) { c.Genesis.ParentHash = strings.Repeat("00", 32) }},
		{"one SUN", "txTrieRoot", func(c *Config) { c.Genesis.Assets[0].Balance++ }},
		{"reordered", "txTrieRoot", func(c *Config) {
			a := c.Genesis.Assets
			a[0], a[1] = a[1], a[0]
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Load("../../configs/nile.example.json")
			if err != nil {
				t.Fatal(err)
			}
			tc.change(c)
			raw, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "bad.json")
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("want %q error, got %v", tc.field, err)
			}
		})
	}
}
