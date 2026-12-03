package consensus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

var (
	// ErrUnsignedProduction protects public nodes from accidentally publishing a block
	// without a witness signature. Private bring-up may opt into this explicitly.
	ErrUnsignedProduction = errors.New("consensus: unsigned witness production is disabled")
	ErrProducerRunning    = errors.New("consensus: witness producer is already running")
	ErrNotScheduled       = errors.New("consensus: witness is not scheduled for this slot")
)

// Chain is the minimal canonical-chain surface required by Producer. Keeping this
// interface small lets the scheduler run against Manager in production and a deterministic
// fake in tests without coupling consensus to node orchestration.
type Chain interface {
	HeadBlock() *core.Block
	PushBlock(*core.Block) error
}

// PendingChain is optional. When implemented, the producer includes the deterministic
// pending-transaction snapshot in the next block; a plain Chain still receives empty
// private bring-up blocks.
type PendingChain interface {
	PendingTransactions() []*core.Transaction
}

// Signer signs SHA-256(header.raw), before the height prefix is applied. The returned bytes are copied into
// BlockHeader.witness_signature; the signer owns key custody and may use HSM/KMS or a
// local wallet. A nil Signer is never substituted with a placeholder signature.
type Signer func(digest []byte) ([]byte, error)

// ProducerConfig controls the guarded witness scheduler.
type ProducerConfig struct {
	Address       []byte
	Interval      time.Duration
	AllowUnsigned bool
	Rules         Rules
	Signer        Signer
	Now           func() time.Time
	OnError       func(error)
}

// Producer builds empty blocks at the configured slot interval. Transaction-pool
// selection and full DPoS active-set election are deliberately outside this slice; the
// scheduler refuses unsigned production unless AllowUnsigned is explicitly enabled.
type Producer struct {
	chain Chain
	cfg   ProducerConfig

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// NewProducer constructs a stopped scheduler. Start validates its safety gates before
// launching a goroutine.
func NewProducer(chain Chain, cfg ProducerConfig) *Producer {
	address := append([]byte(nil), cfg.Address...)
	cfg.Address = address
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Producer{chain: chain, cfg: cfg}
}

func (p *Producer) validateConfig() error {
	if p.chain == nil {
		return errors.New("consensus: witness producer has no chain")
	}
	if len(p.cfg.Address) == 0 {
		return errors.New("consensus: witness address is required")
	}
	if !p.cfg.AllowUnsigned && p.cfg.Signer == nil {
		return ErrUnsignedProduction
	}
	return nil
}

// BuildEmptyBlock builds a child with no transactions. The timestamp is monotonic and
// respects the configured minimum interval; callers still need ValidateChild before
// accepting custom transaction selection.
func BuildEmptyBlock(parent *core.Block, witness []byte, now time.Time, interval time.Duration) (*core.Block, error) {
	return BuildBlock(parent, witness, now, interval, nil)
}

// BuildBlock builds a child carrying the supplied transaction snapshot. The caller is
// responsible for validating transaction signatures/semantics before adding it to a
// canonical chain; Manager performs that validation while applying the block.
func BuildBlock(parent *core.Block, witness []byte, now time.Time, interval time.Duration, txs []*core.Transaction) (*core.Block, error) {
	if parent == nil || parent.GetBlockHeader() == nil || parent.GetBlockHeader().GetRawData() == nil {
		return nil, errors.New("consensus: parent block/header is nil")
	}
	parentRaw := parent.GetBlockHeader().GetRawData()
	parentID, err := block.ID(parent)
	if err != nil {
		return nil, fmt.Errorf("consensus: parent id: %w", err)
	}
	transactions := cloneTransactions(txs)
	root, err := block.CalcTxTrieRoot(transactions)
	if err != nil {
		return nil, fmt.Errorf("consensus: empty transaction root: %w", err)
	}
	timestamp := now.UnixMilli()
	if timestamp <= parentRaw.GetTimestamp() {
		timestamp = parentRaw.GetTimestamp() + 1
	}
	if interval > 0 {
		minimum := parentRaw.GetTimestamp() + interval.Milliseconds()
		if timestamp < minimum {
			timestamp = minimum
		}
	}
	return &core.Block{
		BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
			Timestamp:      timestamp,
			TxTrieRoot:     root,
			ParentHash:     append([]byte(nil), parentID...),
			Number:         parentRaw.GetNumber() + 1,
			WitnessId:      parentRaw.GetWitnessId(),
			WitnessAddress: append([]byte(nil), witness...),
			Version:        parentRaw.GetVersion(),
		}},
		Transactions: transactions,
	}, nil
}

func cloneTransactions(txs []*core.Transaction) []*core.Transaction {
	if len(txs) == 0 {
		return nil
	}
	out := make([]*core.Transaction, len(txs))
	for i, tx := range txs {
		if tx != nil {
			out[i] = proto.Clone(tx).(*core.Transaction)
		}
	}
	return out
}

// ProduceOnce creates and applies one child. It is safe to call from a manual slot
// trigger or from Start's ticker; concurrent calls are serialized so a slot cannot race
// itself into duplicate blocks.
func (p *Producer) ProduceOnce(now time.Time) (*core.Block, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.validateConfig(); err != nil {
		return nil, err
	}
	parent := p.chain.HeadBlock()
	if parent == nil {
		return nil, errors.New("consensus: cannot produce without a canonical head")
	}
	var txs []*core.Transaction
	if pending, ok := p.chain.(PendingChain); ok {
		txs = pending.PendingTransactions()
	}
	candidate, err := BuildBlock(parent, p.cfg.Address, now, p.cfg.Interval, txs)
	if err != nil {
		return nil, err
	}
	if p.cfg.Signer != nil {
		digest, err := block.HeaderRawHash(candidate.GetBlockHeader().GetRawData())
		if err != nil {
			return nil, fmt.Errorf("consensus: header digest: %w", err)
		}
		signature, err := p.cfg.Signer(digest)
		if err != nil {
			return nil, fmt.Errorf("consensus: sign block %d: %w", block.Number(candidate), err)
		}
		if len(signature) == 0 {
			return nil, ErrSignatureMissing
		}
		candidate.GetBlockHeader().WitnessSignature = append([]byte(nil), signature...)
	}
	rules := p.cfg.Rules
	if !rules.RequireWitness {
		rules.RequireWitness = true
	}
	if rules.BlockInterval <= 0 {
		rules.BlockInterval = p.cfg.Interval
	}
	if expected := rules.ExpectedWitness(candidate.GetBlockHeader().GetRawData().GetNumber()); len(expected) > 0 && !bytes.Equal(expected, p.cfg.Address) {
		return nil, fmt.Errorf("%w: block %d got %x want %x", ErrNotScheduled,
			block.Number(candidate), p.cfg.Address, expected)
	}
	if rules.RequireSignature && p.cfg.Signer == nil {
		return nil, ErrUnsignedProduction
	}
	if err := rules.ValidateChild(parent, candidate, now); err != nil {
		return nil, err
	}
	if err := p.chain.PushBlock(candidate); err != nil {
		return nil, fmt.Errorf("consensus: push block %d: %w", block.Number(candidate), err)
	}
	return candidate, nil
}

// Start begins slot production. It emits one immediate block and then continues at the
// configured interval. A failed slot is reported through OnError and does not terminate
// the scheduler; Stop remains the only lifecycle transition.
func (p *Producer) Start(parent context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		return ErrProducerRunning
	}
	if err := p.validateConfig(); err != nil {
		return err
	}
	interval := p.cfg.Interval
	if interval <= 0 {
		interval = 3 * time.Second
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	p.cancel = cancel
	p.done = make(chan struct{})
	done := p.done
	go func() {
		defer close(done)
		if _, err := p.ProduceOnce(p.cfg.Now()); err != nil {
			p.report(err)
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if _, err := p.ProduceOnce(now); err != nil {
					p.report(err)
				}
			}
		}
	}()
	return nil
}

// Stop waits for an in-flight scheduler goroutine. It is idempotent.
func (p *Producer) Stop() error {
	p.mu.Lock()
	cancel, done := p.cancel, p.done
	p.cancel, p.done = nil, nil
	p.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	<-done
	return nil
}

func (p *Producer) report(err error) {
	if err == nil || p.cfg.OnError == nil {
		return
	}
	p.cfg.OnError(err)
}

// Running reports whether the scheduler goroutine is active.
func (p *Producer) Running() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cancel != nil
}

// Address returns a detached producer address.
func (p *Producer) Address() []byte { return append([]byte(nil), p.cfg.Address...) }
