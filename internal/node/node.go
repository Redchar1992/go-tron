// Package node is the top-level orchestration object — the go-tron analog of
// java-tron's ApplicationImpl + Manager wiring. It owns subsystem lifecycle
// (start in dependency order, stop in reverse).
//
// The node opens a committed KV engine and constructs the Manager before external services
// start. P2P/API/consensus remain separate milestones; bootstrap and sync will own block flow.
package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/api"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/consensus"
	gotroncrypto "github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Mode is the role this node runs as.
type Mode string

const (
	ModeFullNode Mode = "fullnode"
	ModeWitness  Mode = "witness"  // full node + block production (SR)
	ModeSolidity Mode = "solidity" // serves confirmed state via a trusted full node
)

// Options are run-time toggles resolved from CLI flags.
type Options struct {
	Mode               Mode
	P2PDisabled        bool
	AllowLiveSync      bool
	AllowNileSync      bool
	NileWarnVMMismatch bool
	NileDial           func(ctx context.Context, addr string) (net.Conn, error)
	NileBatchSize      int
	NileMaxRounds      int
}

// Node wires configuration and subsystems together.
type Node struct {
	cfg  *config.Config
	opts Options
	log  *slog.Logger

	p2p      *p2p.Service
	nileSync *p2p.NileSyncClient
	api      *api.Server

	committed db.KV
	database  *db.Database
	manager   *Manager
	producer  *consensus.Producer
}

// New constructs a Node from config and options.
func New(cfg *config.Config, opts Options, log *slog.Logger) *Node {
	return &Node{
		cfg:  cfg,
		opts: opts,
		log:  log,
		p2p:  p2p.New(&cfg.Net, log.With("sys", "p2p")),
		api:  api.New(cfg, log.With("sys", "api")),
	}
}

// Start brings subsystems up in dependency order.
func (n *Node) Start(ctx context.Context) error {
	n.log.Info("node: starting", "mode", n.opts.Mode, "p2pDisabled", n.opts.P2PDisabled,
		"storage", n.cfg.Storage.Engine)

	if n.committed != nil {
		return fmt.Errorf("node: already started")
	}
	// Recheck programmatic configurations before opening a database, reading
	// witness settings or listening. GTS1 cannot speak to a Nile peer; Nile
	// requires explicit opt-in (--nile-sync) and is restricted to non-producing mode.
	identity, err := n.cfg.NetworkIdentity()
	if err != nil {
		return fmt.Errorf("node: %w", err)
	}
	useLiveSync := false
	var syncNet p2p.SyncNetwork
	if identity != nil {
		allowLive := n.opts.AllowLiveSync || n.opts.AllowNileSync
		if (identity.Network != "nile" && identity.Network != "mainnet") || !allowLive {
			return fmt.Errorf("node: %s is preflight-only; use --check-network or --live-sync, not GTS1", identity.Network)
		}
		if n.opts.Mode == ModeWitness {
			return fmt.Errorf("node: %s witness production is disabled; run in read-only fullnode mode", identity.Network)
		}
		syncNet, err = p2p.SyncNetworkForIdentity(identity)
		if err != nil {
			return fmt.Errorf("node: %w", err)
		}
		useLiveSync = true
	}
	committed, err := db.OpenWithOptions(n.cfg.Storage.Dir, n.cfg.Storage.Engine, db.PebbleOptions{
		CacheMB:      n.cfg.Storage.CacheMB,
		MaxOpenFiles: n.cfg.Storage.MaxOpenFiles,
	})
	if err != nil {
		return fmt.Errorf("node: open storage: %w", err)
	}
	if err := n.openCommittedLedger(committed); err != nil {
		_ = committed.Close()
		n.api.SetBackend(nil)
		n.p2p.SetBackend(nil)
		return err
	}
	n.log.Info("node: storage and manager ready", "engine", n.cfg.Storage.Engine,
		"dir", n.cfg.Storage.Dir)
	n.manager.SetTransactionSink(n.p2p.BroadcastTransaction)
	n.api.SetBackend(n.manager)
	n.p2p.SetBackend(n.manager)
	if n.cfg.Shadow.Enable {
		n.manager.SetShadowMonitor(consensus.NewShadow(n.cfg.Shadow.Capacity))
	}
	if n.opts.Mode == ModeWitness {
		if err := n.configureWitness(); err != nil {
			_ = n.committed.Close()
			n.committed = nil
			n.database = nil
			n.manager = nil
			n.api.SetBackend(nil)
			n.p2p.SetBackend(nil)
			return err
		}
	}

	if !n.opts.P2PDisabled && n.opts.Mode != ModeSolidity {
		if useLiveSync {
			// Retain at least 64 sessions. Only DPoS can authorize a deeper flush.
			n.manager.SetSolidifyRetention(64)
			if pkv, ok := n.committed.(*db.PebbleKV); ok {
				n.manager.SetPrefetchKV(pkv)
			}
			if n.cfg.Storage.RetainBlocks > 0 {
				n.manager.SetBlockRetention(n.cfg.Storage.RetainBlocks)
			}
			if n.opts.NileWarnVMMismatch {
				n.manager.SetNileWarnVMMismatch(true)
			}
			client := p2p.NewNileSyncClient(n.manager.NileSyncView(), p2p.NileClientConfig{
				Network:       syncNet,
				Peers:         n.cfg.Net.Peers,
				DNSTrees:      n.cfg.Net.DNSTrees,
				LocalPort:     uint16(n.cfg.Net.P2PPort),
				BatchSize:     n.opts.NileBatchSize,
				MaxSyncRounds: n.opts.NileMaxRounds,
				Dial:          n.opts.NileDial,
			}, n.log.With("sys", syncNet.Name+"-p2p"))
			if err := client.Start(ctx); err != nil {
				_ = n.committed.Close()
				n.committed = nil
				n.database = nil
				n.manager = nil
				n.api.SetBackend(nil)
				n.p2p.SetBackend(nil)
				return err
			}
			n.nileSync = client
		} else {
			if err := n.p2p.Start(ctx); err != nil {
				n.producer = nil
				_ = n.committed.Close()
				n.committed = nil
				n.database = nil
				n.manager = nil
				n.api.SetBackend(nil)
				n.p2p.SetBackend(nil)
				return err
			}
			for _, peer := range n.cfg.Net.Peers {
				if err := n.p2p.Connect(ctx, peer); err != nil {
					n.log.Warn("p2p peer connect failed", "peer", peer, "err", err)
				}
			}
		}
	} else {
		n.log.Info("node: p2p disabled for this mode")
	}

	if err := n.api.Start(ctx); err != nil {
		if n.producer != nil {
			_ = n.producer.Stop()
			n.producer = nil
		}
		if n.nileSync != nil {
			_ = n.nileSync.Stop()
			n.nileSync = nil
		}
		_ = n.p2p.Stop()
		_ = n.committed.Close()
		n.committed = nil
		n.database = nil
		n.manager = nil
		n.api.SetBackend(nil)
		n.p2p.SetBackend(nil)
		return err
	}
	if n.producer != nil {
		if err := n.producer.Start(ctx); err != nil {
			_ = n.api.Stop()
			_ = n.p2p.Stop()
			_ = n.committed.Close()
			n.committed = nil
			n.database = nil
			n.manager = nil
			n.producer = nil
			n.api.SetBackend(nil)
			n.p2p.SetBackend(nil)
			return fmt.Errorf("node: start witness producer: %w", err)
		}
	}

	n.log.Info("node: started", "witnessProducer", n.producer != nil)
	return nil
}

// Stop tears subsystems down in reverse order. Best-effort; logs and continues.
func (n *Node) Stop() error {
	n.log.Info("node: stopping")
	var stopErr error
	if n.producer != nil {
		if err := n.producer.Stop(); err != nil {
			n.log.Error("witness producer stop", "err", err)
			stopErr = err
		}
		n.producer = nil
	}
	if err := n.api.Stop(); err != nil {
		n.log.Error("api stop", "err", err)
		stopErr = err
	}
	if n.nileSync != nil {
		if err := n.nileSync.Stop(); err != nil {
			n.log.Error("nile p2p stop", "err", err)
			if stopErr == nil {
				stopErr = err
			}
		}
		n.nileSync = nil
	}
	if err := n.p2p.Stop(); err != nil {
		n.log.Error("p2p stop", "err", err)
		if stopErr == nil {
			stopErr = err
		}
	}
	if n.committed != nil {
		if n.manager != nil {
			if err := n.checkpointJournal(); err != nil {
				n.log.Error("persist applied state", "err", err)
				if stopErr == nil {
					stopErr = err
				}
			}
		}
		if err := n.committed.Close(); err != nil {
			n.log.Error("storage close", "err", err)
			if stopErr == nil {
				stopErr = err
			}
		}
		n.committed = nil
		n.database = nil
		n.manager = nil
		n.api.SetBackend(nil)
		n.p2p.SetBackend(nil)
	}
	n.log.Info("node: stopped")
	return stopErr
}

// Manager returns the chain manager constructed during Start, or nil before Start.
func (n *Node) Manager() *Manager { return n.manager }

// Producer returns the guarded witness scheduler, or nil for non-witness nodes.
func (n *Node) Producer() *consensus.Producer { return n.producer }

// NileSync returns the active Nile java-tron P2P sync client, or nil when not running in Nile sync mode.
func (n *Node) NileSync() *p2p.NileSyncClient { return n.nileSync }

// ObserveShadow submits one oracle block to the opt-in shadow monitor. The expected block
// is never inserted into the canonical chain; callers can safely feed an archive or
// java-tron comparison stream while the node continues serving its local head.
func (n *Node) ObserveShadow(expected *core.Block) (consensus.Difference, error) {
	if n.manager == nil {
		return consensus.Difference{}, errors.New("node: manager is not started")
	}
	return n.manager.ObserveShadow(expected)
}

func (n *Node) configureWitness() error {
	if n.cfg.Witness.Address == "" {
		return errors.New("node: witness mode requires witness.address")
	}
	addr, err := address.FromBase58(n.cfg.Witness.Address)
	if err != nil {
		return fmt.Errorf("node: witness address: %w", err)
	}
	interval := time.Duration(n.cfg.Witness.IntervalMs) * time.Millisecond
	if interval <= 0 {
		interval = 3 * time.Second
	}
	drift := time.Duration(n.cfg.Witness.MaxFutureDriftMs) * time.Millisecond
	if drift <= 0 {
		drift = 30 * time.Second
	}
	var signer *gotroncrypto.BlockSigner
	if n.cfg.Witness.PrivateKeyEnv != "" {
		encoded := os.Getenv(n.cfg.Witness.PrivateKeyEnv)
		if encoded == "" {
			return fmt.Errorf("node: witness private key environment variable %q is empty", n.cfg.Witness.PrivateKeyEnv)
		}
		signer, err = gotroncrypto.NewBlockSignerHex(encoded)
		if err != nil {
			return err
		}
		if !bytes.Equal(signer.Address(), addr.Bytes()) {
			return fmt.Errorf("node: witness private key derives %x, configured address is %x", signer.Address(), addr.Bytes())
		}
	}
	if !n.cfg.Witness.AllowUnsigned && signer == nil {
		return consensus.ErrUnsignedProduction
	}
	rules := consensus.Rules{
		RequireWitness:   true,
		BlockInterval:    interval,
		MaxFutureDrift:   drift,
		RequireSignature: signer != nil,
	}
	if n.cfg.Witness.EnforceSchedule {
		rules.Witnesses, err = n.manager.ActiveWitnesses()
		if err != nil {
			return fmt.Errorf("node: load active witness schedule: %w", err)
		}
		if len(rules.Witnesses) == 0 {
			return errors.New("node: witness schedule is empty")
		}
		// Keep the initial snapshot for diagnostics, but resolve every later slot from
		// current state so a maintenance vote tally can rotate the active set without a
		// process restart.
		rules.RequireSchedule = true
		rules.Schedule = n.manager.ScheduledWitness
	}
	if signer != nil {
		rules.VerifySignature = func(digest, signature, key []byte) bool {
			strict, err := n.manager.state.Properties.AllowStrictECDSAValidation()
			return err == nil && gotroncrypto.WitnessVerifier(strict)(digest, signature, key)
		}
	}
	// Manager validation runs under its chain lock and refreshes the concrete active set at
	// maintenance boundaries. Keep the live callback only in the producer, whose detached
	// slot check can safely query the read-locked schedule between blocks.
	managerRules := rules
	managerRules.Schedule = nil
	n.manager.SetConsensusRules(&managerRules)
	producerCfg := consensus.ProducerConfig{
		Address:       addr.Bytes(),
		Interval:      interval,
		AllowUnsigned: n.cfg.Witness.AllowUnsigned,
		Rules:         rules,
		OnError: func(err error) {
			n.log.Warn("witness slot failed", "err", err)
		},
	}
	if signer != nil {
		producerCfg.Signer = signer.Sign
	}
	n.producer = consensus.NewProducer(n.manager, producerCfg)
	return nil
}
