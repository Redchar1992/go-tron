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
	"os"
	"time"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/api"
	"github.com/Redchar1992/go-tron/internal/block"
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
	Mode        Mode
	P2PDisabled bool
}

// Node wires configuration and subsystems together.
type Node struct {
	cfg  *config.Config
	opts Options
	log  *slog.Logger

	p2p *p2p.Service
	api *api.Server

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
	committed, err := db.Open(n.cfg.Storage.Dir, n.cfg.Storage.Engine)
	if err != nil {
		return fmt.Errorf("node: open storage: %w", err)
	}
	n.committed = committed
	n.database = db.NewDatabase(committed)
	n.manager = NewManager(n.database, 0)
	n.manager.SetHistoricalBlockReader(func(id []byte) (*core.Block, error) {
		return loadStoredBlock(n.committed, id)
	})
	n.log.Info("node: storage and manager ready", "engine", n.cfg.Storage.Engine,
		"dir", n.cfg.Storage.Dir)
	if err := n.bootstrapChain(); err != nil {
		_ = n.committed.Close()
		n.committed = nil
		n.database = nil
		n.manager = nil
		n.api.SetBackend(nil)
		n.p2p.SetBackend(nil)
		return err
	}
	n.manager.SetBlockJournalSink(func(b *core.Block) error {
		return persistJournalBlock(n.committed, b)
	})
	n.manager.SetTransactionSink(n.p2p.BroadcastTransaction)
	if err := n.recoverJournal(); err != nil {
		_ = n.committed.Close()
		n.committed = nil
		n.database = nil
		n.manager = nil
		n.api.SetBackend(nil)
		n.p2p.SetBackend(nil)
		return err
	}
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
	} else {
		n.log.Info("node: p2p disabled for this mode")
	}

	if err := n.api.Start(ctx); err != nil {
		if n.producer != nil {
			_ = n.producer.Stop()
			n.producer = nil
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
	if err := n.p2p.Stop(); err != nil {
		n.log.Error("p2p stop", "err", err)
		if stopErr == nil {
			stopErr = err
		}
	}
	if n.committed != nil {
		if n.manager != nil {
			var err error
			extra, journalErr := journalDeleteMutations(n.committed)
			if journalErr != nil {
				n.log.Error("scan block journal for compaction", "err", journalErr)
				extra = nil
				if stopErr == nil {
					stopErr = journalErr
				}
			}
			if head := n.manager.Head(); head != nil {
				err = n.manager.CommitAppliedWithHeadAndMutations(head.Block, extra)
			} else {
				err = n.manager.CommitAppliedWithHeadAndMutations(nil, extra)
			}
			if err != nil {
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
		rules.VerifySignature = gotroncrypto.VerifyTransactionSignature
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

// recoverJournal replays blocks that were durably journaled before a process crash but
// whose state/head checkpoint did not complete. Blocks at or below the clean head are
// stale journal entries from an interrupted compaction and are skipped safely.
func (n *Node) recoverJournal() error {
	blocks, err := loadJournalBlocks(n.committed)
	if err != nil {
		return err
	}
	head := n.manager.Head()
	if head == nil {
		if len(blocks) > 0 {
			return errors.New("node: block journal exists before chain bootstrap")
		}
		return nil
	}
	baseNumber := head.Num
	for _, candidate := range blocks {
		if block.Number(candidate) <= baseNumber {
			continue
		}
		if err := n.manager.PushBlock(candidate); err != nil {
			return fmt.Errorf("node: recover journal block %d: %w", block.Number(candidate), err)
		}
	}
	if recovered := n.manager.Head(); recovered != nil && recovered.Num > baseNumber {
		n.log.Warn("node: recovered journal blocks after unclean stop", "from", baseNumber, "to", recovered.Num)
	}
	return nil
}
