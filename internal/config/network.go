package config

import (
	"encoding/hex"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/genesis"
)

// Pin these independently of the operator's JSON. The network version comes
// from config-nile.conf, the RPC chain ID from eth_chainId and the full block
// ID and transaction root from Nile block 0. See configs/nile.md for sources.
const (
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
	case "nile":
	default:
		return nil, fmt.Errorf("network: unsupported network %q", c.Network)
	}
	if c.Net.P2PVersion != NileP2PVersion {
		return nil, fmt.Errorf("nile: net.p2pVersion = %d, want %d", c.Net.P2PVersion, NileP2PVersion)
	}
	if c.ChainID != NileChainID {
		return nil, fmt.Errorf("nile: chainId = %q, want %q", c.ChainID, NileChainID)
	}
	if c.Genesis == nil || c.Genesis.Number != 0 {
		return nil, fmt.Errorf("nile: genesis block 0 required")
	}
	raw, err := c.Genesis.HeaderRaw()
	if err != nil {
		return nil, fmt.Errorf("nile: %w", err)
	}
	root := hex.EncodeToString(raw.GetTxTrieRoot())
	if root != nileTxTrieRoot {
		return nil, fmt.Errorf("nile: genesis txTrieRoot = %s, want %s", root, nileTxTrieRoot)
	}
	id, err := genesis.BlockID(raw)
	if err != nil {
		return nil, err
	}
	if hex.EncodeToString(id) != NileGenesisID {
		return nil, fmt.Errorf("nile: genesis block ID = %x, want %s", id, NileGenesisID)
	}
	return &Identity{Network: c.Network, P2PVersion: c.Net.P2PVersion,
		ChainID: c.ChainID, GenesisID: hex.EncodeToString(id), TxTrieRoot: root}, nil
}
