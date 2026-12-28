// Package config holds node configuration: defaults that mirror java-tron, plus
// optional overrides loaded from a file. M0 uses a minimal JSON loader (stdlib only,
// zero external deps); a HOCON/YAML loader matching java-tron's config.conf comes later.
package config

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/Redchar1992/go-tron/internal/genesis"
)

// Net is the P2P networking config.
type Net struct {
	P2PPort        int      `json:"p2pPort"`
	P2PVersion     int      `json:"p2pVersion"`
	MaxConnections int      `json:"maxConnections"`
	Peers          []string `json:"peers,omitempty"`
	DNSTrees       []string `json:"dnsTrees,omitempty"`
}

// Endpoint is a generic enable+host+port API endpoint. Empty Host binds all interfaces.
type Endpoint struct {
	Enable bool   `json:"enable"`
	Host   string `json:"host,omitempty"`
	Port   int    `json:"port"`
}

// Storage configures the KV engine and data directory.
type Storage struct {
	Dir          string `json:"dir"`
	Engine       string `json:"engine"` // "leveldb" | "rocksdb" | "pebble"
	CacheMB      int    `json:"cacheMB,omitempty"`
	MaxOpenFiles int    `json:"maxOpenFiles,omitempty"`
	RetainBlocks int64  `json:"retainBlocks,omitempty"`
}

// MinRetainBlocks is the smallest safe rolling block-body retention window for
// imported live-sync ledgers, covering EVM BLOCKHASH (256) plus finality margin.
const MinRetainBlocks int64 = 512

// Witness configures the guarded block producer. Address is a Base58Check TRON
// address. Unsigned production is intentionally opt-in for private-network bring-up;
// production signing is supplied by a future HSM/KMS signer integration.
type Witness struct {
	Address          string `json:"address,omitempty"`
	PrivateKeyEnv    string `json:"privateKeyEnv,omitempty"`
	IntervalMs       int64  `json:"intervalMs,omitempty"`
	MaxFutureDriftMs int64  `json:"maxFutureDriftMs,omitempty"`
	AllowUnsigned    bool   `json:"allowUnsigned,omitempty"`
	EnforceSchedule  bool   `json:"enforceSchedule,omitempty"`
}

// Shadow configures the bounded oracle/local comparison monitor. It records diagnostics
// only; it never selects or mutates the canonical chain.
type Shadow struct {
	Enable   bool `json:"enable,omitempty"`
	Capacity int  `json:"capacity,omitempty"`
}

// Config is the root node configuration.
type Config struct {
	Network string   `json:"network,omitempty"`
	ChainID string   `json:"chainId,omitempty"`
	Net     Net      `json:"net"`
	HTTP    Endpoint `json:"http"`
	GRPC    Endpoint `json:"grpc"`
	JSONRPC Endpoint `json:"jsonrpc"`
	Storage Storage  `json:"storage"`
	Witness Witness  `json:"witness,omitempty"`
	Shadow  Shadow   `json:"shadow,omitempty"`
	// Genesis is optional for now: a node with no configured genesis opens its
	// database and waits for a future sync/bootstrap path. When present, Node.Start
	// initializes a fresh database from it and persists the canonical root block.
	Genesis *genesis.Config `json:"genesis,omitempty"`
}

// Default returns configuration matching java-tron mainnet defaults.
func Default() *Config {
	return &Config{
		Net:     Net{P2PPort: 18888, P2PVersion: 11111, MaxConnections: 30},
		HTTP:    Endpoint{Enable: true, Port: 8090},
		GRPC:    Endpoint{Enable: true, Port: 50051},
		JSONRPC: Endpoint{Enable: false, Port: 8545}, // off by default, matching java-tron
		Storage: Storage{Dir: "output-directory", Engine: "pebble"},
	}
}

// Load returns Default() merged with overrides from a JSON file at path.
// An empty path returns the defaults unchanged.
func Load(path string) (*Config, error) {
	cfg := Default()
	if path == "" {
		return cfg, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	if err := json.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("parse config %q: %w", path, err)
	}
	if _, err := cfg.NetworkIdentity(); err != nil {
		return nil, fmt.Errorf("config %q: %w", path, err)
	}
	if cfg.Storage.CacheMB < 0 {
		return nil, fmt.Errorf("config %q: storage.cacheMB must be >= 0", path)
	}
	if cfg.Storage.MaxOpenFiles < 0 {
		return nil, fmt.Errorf("config %q: storage.maxOpenFiles must be >= 0", path)
	}
	if cfg.Storage.RetainBlocks < 0 {
		return nil, fmt.Errorf("config %q: storage.retainBlocks must be >= 0", path)
	}
	if cfg.Storage.RetainBlocks > 0 && cfg.Storage.RetainBlocks < MinRetainBlocks {
		return nil, fmt.Errorf("config %q: storage.retainBlocks = %d, want 0 or >= %d", path, cfg.Storage.RetainBlocks, MinRetainBlocks)
	}
	return cfg, nil
}
