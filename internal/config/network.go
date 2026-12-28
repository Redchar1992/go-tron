package config

import (
	"encoding/hex"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/genesis"
)

// Pin these independently of the operator's JSON. The network versions come
// from java-tron config.conf / config-nile.conf, the RPC chain IDs from
// eth_chainId and the full block IDs and transaction roots from block 0.
const (
	MainnetP2PVersion = 11111
	MainnetChainID    = "0x2b6653dc"
	MainnetGenesisID  = "00000000000000001ebf88508a03865c71d452e25f4d51194196a1d22b6653dc"
	mainnetTxTrieRoot = "8ef446bf3f395af929c218014f6101ec86576c5f61b2ae3236bf3a2ab5e2fecd"

	NileP2PVersion = 201910292
	NileChainID    = "0xcd8690dc"
	NileGenesisID  = "0000000000000000d698d4192c56cb6be724a558448e2684802de4d6cd8690dc"
	nileTxTrieRoot = "6556a96828248d6b89cfd0487d4cef82b134b5544dc428c8a218beb2db85ab24"
)

// Identity describes the chain, not a trusted snapshot or a synchronization tip.
type Identity struct {
	Network    string `json:"network"`
	P2PVersion int    `json:"p2pVersion"`
	ChainID    string `json:"chainId"`
	GenesisID  string `json:"genesisBlockID"`
	TxTrieRoot string `json:"txTrieRoot"`
}

// NetworkIdentity returns nil, nil only for legacy, unbound configurations.
// Never infer a named network from a port, an address or the chain ID suffix.
func (c *Config) NetworkIdentity() (*Identity, error) {
	var (
		wantP2PVersion int
		wantChainID    string
		wantGenesisID  string
		wantTxTrieRoot string
	)
	switch c.Network {
	case "":
		if c.ChainID != "" || c.Net.P2PVersion == NileP2PVersion {
			return nil, fmt.Errorf("network: explicit network required for chainId or Nile p2pVersion")
		}
		// A copied Nile genesis must not enter the legacy GTS1 startup path
		// just because the operator omitted the network fields.
		if c.Genesis != nil {
			id, err := c.Genesis.BlockID()
			if err != nil {
				return nil, err
			}
			if hex.EncodeToString(id) == NileGenesisID {
				return nil, fmt.Errorf("network: Nile genesis requires an explicit Nile profile")
			}
		}
		return nil, nil
	case "mainnet":
		wantP2PVersion = MainnetP2PVersion
		wantChainID = MainnetChainID
		wantGenesisID = MainnetGenesisID
		wantTxTrieRoot = mainnetTxTrieRoot
	case "nile":
		wantP2PVersion = NileP2PVersion
		wantChainID = NileChainID
		wantGenesisID = NileGenesisID
		wantTxTrieRoot = nileTxTrieRoot
	default:
		return nil, fmt.Errorf("network: unsupported network %q", c.Network)
	}
	if c.Net.P2PVersion != wantP2PVersion {
		return nil, fmt.Errorf("%s: net.p2pVersion = %d, want %d", c.Network, c.Net.P2PVersion, wantP2PVersion)
	}
	if c.ChainID != wantChainID {
		return nil, fmt.Errorf("%s: chainId = %q, want %q", c.Network, c.ChainID, wantChainID)
	}
	if c.Genesis == nil || c.Genesis.Number != 0 {
		return nil, fmt.Errorf("%s: genesis block 0 required", c.Network)
	}
	raw, err := c.Genesis.HeaderRaw()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.Network, err)
	}
	root := hex.EncodeToString(raw.GetTxTrieRoot())
	if root != wantTxTrieRoot {
		return nil, fmt.Errorf("%s: genesis txTrieRoot = %s, want %s", c.Network, root, wantTxTrieRoot)
	}
	id, err := genesis.BlockID(raw)
	if err != nil {
		return nil, err
	}
	if hex.EncodeToString(id) != wantGenesisID {
		return nil, fmt.Errorf("%s: genesis block ID = %x, want %s", c.Network, id, wantGenesisID)
	}
	return &Identity{Network: c.Network, P2PVersion: c.Net.P2PVersion,
		ChainID: c.ChainID, GenesisID: hex.EncodeToString(id), TxTrieRoot: root}, nil
}
