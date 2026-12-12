// Manager is the block/transaction pipeline — the go-tron analog of java-tron's
// Manager. It wires the revoking database, the chain stores, and the KhaosDB fork tree
// into the canonical flow:
//
//   - PushBlock: dedup -> validate roots -> KhaosDB insert -> extend head OR switchFork.
//   - processBlock: open a revoking session, apply every transaction via the actuators,
//     leave the session open (an unconfirmed block) for later commit/revoke.
//   - switchFork: revoke the old branch's sessions and re-apply the new (longer) branch;
//     restore the old branch if the new one fails to apply (rollback-safe).
//
// Invariant: len(m.applied) == m.db.Depth() == number of blocks applied above the
// committed base, and m.applied is exactly the current head's branch above that base.
//
// M2 scope: live solidification/flush-to-base (driven by the DPoS solid block) is deferred,
// so applied blocks stay in revoking sessions during normal operation rather than flushing to
// the base KV. A clean Node shutdown can explicitly commit that branch for restart persistence.
// Manager now charges transaction-wide bandwidth/account-creation fees for live processing;
// VM energy remains in the VM actuator receipt path. The consensus property M2 verifies is
// ROOT equivalence: our recomputed txTrieRoot and block id equal the real mainnet block's,
// for every replayed block.
//
// CONSENSUS-CRITICAL: ordering mirrors java-tron.
package node

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/consensus"
	gotroncrypto "github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/genesis"
	"github.com/Redchar1992/go-tron/internal/khaos"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// ErrTxTrieRootMismatch means a block's recomputed transaction Merkle root disagrees
// with the root embedded in its header — a consensus-fatal divergence.
var ErrTxTrieRootMismatch = errors.New("manager: txTrieRoot mismatch")

// appliedRef identifies an applied block whose revoking session is still open.
type appliedRef struct {
	id  []byte
	num int64
}

// Manager drives the block/transaction pipeline over state + db + khaos.
type Manager struct {
	db             *db.Database
	state          *state.State
	khaos          *khaos.KhaosDB
	applied        []appliedRef // head branch above the committed base; aligned with db sessions
	lenient        bool         // replay-provisioning: auto-fund missing TransferContract owners
	receiptSink    func(blockNum int64, receipts []*actuator.Receipt)
	feeSink        func(blockNum int64, receipts []bandwidth.Receipt)
	settlementSink func(*CheckpointSettlement)
	stateProvider  actuator.StateProvider
	// replayFilter narrows execution for a mid-chain differential fixture to the transactions
	// whose historical pre-state was captured. Block roots are still checked over the complete
	// transaction list; skipped transactions are an explicit scope choice, not a silent no-op.
	replayFilter  func(*core.Transaction) bool
	feeAccounting bool
	// consensusRules is nil for diagnostic replay and legacy callers. A live node may
	// install it before accepting network blocks to enforce parent/slot/witness invariants.
	checkpointAdmission bool // require native parent witness permission and TAPOS ring; not diagnostic provisioning
	consensusRules      *consensus.Rules
	shadow              *consensus.Shadow
	chainMu             sync.RWMutex
	txMu                sync.Mutex
	pending             map[string]*core.Transaction
	transactionSink     func(*core.Transaction)
	journalSink         func(*core.Block) error
	historicalBlock     func([]byte) (*core.Block, error)
}

// NewManager constructs a Manager over the given revoking database. maxFork bounds how
// far below the head KhaosDB retains blocks (0 = unbounded, for tests / short replays).
func NewManager(d *db.Database, maxFork int64) *Manager {
	return &Manager{
		db:            d,
		state:         state.New(d),
		khaos:         khaos.New(maxFork),
		feeAccounting: true,
		pending:       make(map[string]*core.Transaction),
	}
}

// State exposes the chain stores (read-only use by callers / tests).
func (m *Manager) State() *state.State { return m.state }

// SetReceiptSink registers a callback invoked with each applied block's VM receipts
// (energy bills + execution results from CreateSmartContract/TriggerSmartContract). The
// differential harness uses it to diff our receipts against on-chain values; nil (default)
// disables it. Receipts are emitted only for blocks that reach processBlock's tail (i.e.
// applied, not revoked).
func (m *Manager) SetReceiptSink(fn func(blockNum int64, receipts []*actuator.Receipt)) {
	m.receiptSink = fn
}

// SetFeeReceiptSink registers a callback for native bandwidth/account-creation receipts.
// The callback runs only after the transaction's actuator and fee debit both succeed.
func (m *Manager) SetFeeReceiptSink(fn func(blockNum int64, receipts []bandwidth.Receipt)) {
	m.feeSink = fn
}

// SetStateProvider registers the historical-state oracle the VM falls through to for
// accounts/contracts absent from the node stores — the M3.5c dependency for replaying
// mid-chain contract transactions whose callee state predates the replay window. nil
// (default) means genesis-contiguous replay, where all state is built by the replay.
func (m *Manager) SetStateProvider(p actuator.StateProvider) { m.stateProvider = p }

// SetReplayExecutionFilter limits transaction execution during a diagnostic replay. It is
// intended for a contract-block sign-off where the fixture has state for one or a few target
// transactions but not for every unrelated transaction in the same mainnet block.
func (m *Manager) SetReplayExecutionFilter(fn func(*core.Transaction) bool) { m.replayFilter = fn }

// DisableFeeAccounting turns off live bandwidth/account-creation charging for a diagnostic
// Manager. It is useful for tests that isolate state mutation and for replay fixtures whose
// historical resource windows are intentionally not committed. Node instances leave this
// enabled by default.
func (m *Manager) DisableFeeAccounting() { m.feeAccounting = false }

// EnableFeeAccounting re-enables the transaction fee processor after a diagnostic override.
func (m *Manager) EnableFeeAccounting() { m.feeAccounting = true }

// SetConsensusRules installs the validation boundary used by PushBlock. Passing nil
// disables the optional boundary, which is useful for historical fixtures whose parent
// timestamp/schedule is intentionally synthetic. The rules are copied so callers cannot
// mutate consensus policy underneath a running manager.
func (m *Manager) SetConsensusRules(r *consensus.Rules) {
	if r == nil {
		m.consensusRules = nil
		return
	}
	copyRules := *r
	copyRules.Witnesses = make([][]byte, len(r.Witnesses))
	for i := range r.Witnesses {
		copyRules.Witnesses[i] = append([]byte(nil), r.Witnesses[i]...)
	}
	m.consensusRules = &copyRules
}

// SetShadowMonitor attaches a bounded oracle/local comparison monitor. It is deliberately
// opt-in: a node cannot claim shadow coverage until an external oracle supplies expected
// blocks through ObserveShadow.
func (m *Manager) SetShadowMonitor(s *consensus.Shadow) { m.shadow = s }

// SetBlockJournalSink installs the durable pre-apply journal used by Node crash recovery.
// The sink is called after root validation but before a block enters KhaosDB; returning an
// error rejects the block without mutating chain state.
func (m *Manager) SetBlockJournalSink(fn func(*core.Block) error) { m.journalSink = fn }

// SetHistoricalBlockReader attaches the durable canonical block lookup used after Khaos
// prunes older ancestry. The reader must return db.ErrNotFound for an unknown id; it is kept
// behind a callback so Manager remains usable with in-memory databases and deterministic tests.
func (m *Manager) SetHistoricalBlockReader(fn func([]byte) (*core.Block, error)) {
	m.historicalBlock = fn
}

// SetTransactionSink registers the best-effort network relay hook. It is called after a
// signed transaction passes local admission and is intentionally asynchronous so a slow peer
// cannot hold the canonical state lock or make API submission time out.
func (m *Manager) SetTransactionSink(fn func(*core.Transaction)) { m.transactionSink = fn }

// ObserveShadow compares an externally supplied expected block with the current canonical
// head and records the detached report. It never mutates chain state.
func (m *Manager) ObserveShadow(expected *core.Block) (consensus.Difference, error) {
	if m.shadow == nil {
		return consensus.Difference{}, errors.New("manager: shadow monitor is disabled")
	}
	return m.shadow.Observe(expected, m.HeadBlock()), nil
}

// ShadowReports returns recent shadow diagnostics and cumulative mismatches.
func (m *Manager) ShadowReports() ([]consensus.Difference, uint64) {
	if m.shadow == nil {
		return nil, 0
	}
	return m.shadow.Reports()
}

// ShadowEnabled reports whether an oracle monitor is attached.
func (m *Manager) ShadowEnabled() bool { return m.shadow != nil }

// ActiveWitnesses returns the deterministic top-27 schedule from the current witness
// store. It is an explicit snapshot for guarded private production; full mainnet
// maintenance still needs to persist and rotate the java-tron shuffled schedule.
func (m *Manager) ActiveWitnesses() ([][]byte, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	return m.activeWitnessesUnsafe()
}

func (m *Manager) activeWitnessesUnsafe() ([][]byte, error) {
	var all []*core.Witness
	if err := m.state.Witnesses.Each(func(w *core.Witness) error {
		all = append(all, w)
		return nil
	}); err != nil {
		return nil, err
	}
	return consensus.ElectActiveWitnesses(all), nil
}

// ScheduledWitness resolves the active witness for a block number from the current state.
// The schedule is recomputed at call time so maintenance-time vote changes become visible
// to the validator and producer without restarting the node.
func (m *Manager) ScheduledWitness(number int64) []byte {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	return m.scheduledWitnessUnsafe(number)
}

func (m *Manager) scheduledWitnessUnsafe(number int64) []byte {
	active, err := m.activeWitnessesUnsafe()
	if err != nil {
		return nil
	}
	return consensus.ScheduledWitness(active, number)
}

func (m *Manager) refreshConsensusScheduleUnsafe() {
	if m.consensusRules == nil || !m.consensusRules.RequireSchedule {
		return
	}
	active, err := m.activeWitnessesUnsafe()
	if err != nil || len(active) == 0 {
		return
	}
	m.consensusRules.Witnesses = active
}

// EnableReplayProvisioning makes processBlock auto-fund Transfer/Freeze/Vote prerequisites
// missing or underfunded. It is for differential replay starting from a non-genesis
// block, where full prior state is unavailable: it lets the pipeline exercise real dense
// blocks at the cost of balance-equivalence (which is not offline-verifiable anyway —
// fee/bandwidth correctness is checked separately via the receipt oracle). Root
// verification (block id + txTrieRoot) is unaffected. Replay provisioning also disables
// live fee charging because a fixture without historical resource windows cannot prove a
// balance/fee result; the dedicated bandwidth oracle remains independent and state-free.
func (m *Manager) EnableReplayProvisioning() {
	m.lenient = true
	m.DisableFeeAccounting()
}

// Head returns the current chain tip node, or nil before InitGenesis.
func (m *Manager) headUnsafe() *khaos.KBlock { return m.khaos.Head() }

// Head returns a detached head snapshot. Parent is intentionally omitted so callers cannot
// traverse mutable Khaos nodes after the read lock is released; use BlockByNumber or
// ChainFrom for ancestry queries.
func (m *Manager) Head() *khaos.KBlock {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	return snapshotKBlock(m.headUnsafe())
}

func snapshotKBlock(head *khaos.KBlock) *khaos.KBlock {
	if head == nil {
		return nil
	}
	out := &khaos.KBlock{
		ID:       append([]byte(nil), head.ID...),
		ParentID: append([]byte(nil), head.ParentID...),
		Num:      head.Num,
	}
	if head.Block != nil {
		out.Block = proto.Clone(head.Block).(*core.Block)
	}
	return out
}

// HeadBlock returns a detached snapshot for read-only API consumers. Khaos retains the
// canonical pointer and the manager may replace it during a fork switch, so returning a
// protobuf clone keeps JSON encoding independent of the chain-processing goroutine.
func (m *Manager) HeadBlock() *core.Block {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	head := m.headUnsafe()
	if head == nil || head.Block == nil {
		return nil
	}
	return proto.Clone(head.Block).(*core.Block)
}

// BlockByNumber returns a detached retained block from the canonical head's ancestor
// chain. Node restart rebuilds this recent canonical ancestry from the durable block store;
// live retention is still bounded by the Khaos configuration until solidification grows a
// full archive index.
func (m *Manager) BlockByNumber(number int64) (*core.Block, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	current := m.headUnsafe()
	for current != nil {
		if current.Block == nil {
			return nil, errors.New("manager: retained block is nil")
		}
		if current.Num == number {
			return proto.Clone(current.Block).(*core.Block), nil
		}
		if current.Num < number {
			break
		}
		if current.Parent != nil {
			current = current.Parent
			continue
		}
		currentBlock, err := m.historicalParentUnsafe(current.Block)
		if err != nil {
			break
		}
		if currentBlock == nil {
			break
		}
		if block.Number(currentBlock) >= current.Num {
			break
		}
		if block.Number(currentBlock) == number {
			return proto.Clone(currentBlock).(*core.Block), nil
		}
		// Continue from the durable parent using a synthetic Khaos node. This keeps the
		// traversal detached from the in-memory fork tree while preserving the same checks.
		current = &khaos.KBlock{Block: currentBlock, Num: block.Number(currentBlock)}
	}
	return nil, fmt.Errorf("manager: block number %d not retained", number)
}

func (m *Manager) historicalParentUnsafe(current *core.Block) (*core.Block, error) {
	if m.historicalBlock == nil || current == nil {
		return nil, errors.New("manager: durable block reader is not configured")
	}
	parentID := block.ParentHash(current)
	if len(parentID) != block.HashLen {
		return nil, errors.New("manager: historical block has invalid parent id")
	}
	return m.historicalBlock(parentID)
}

// BlockByID returns a detached retained block by canonical id.
func (m *Manager) BlockByID(id []byte) (*core.Block, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	n := m.khaos.Get(id)
	if n != nil && n.Block != nil {
		return proto.Clone(n.Block).(*core.Block), nil
	}
	if m.historicalBlock != nil {
		if persisted, err := m.historicalBlock(id); err == nil && persisted != nil {
			return proto.Clone(persisted).(*core.Block), nil
		}
	}
	return nil, fmt.Errorf("manager: block %x not retained", id)
}

const maxPendingTransactions = 4096
const maxTransactionLifetimeMs = int64(24 * time.Hour / time.Millisecond)

// PushTransaction validates a signed transaction against the current state and queues it
// for the next witness-produced block. Validation runs in a revoking session, including
// native/VM execution and live fee charging, then rolls the session back; the canonical
// state changes only when the transaction is included in a block.
func (m *Manager) PushTransaction(tx *core.Transaction) ([]byte, error) {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	if tx == nil || tx.GetRawData() == nil || len(tx.GetRawData().GetContract()) == 0 {
		return nil, errors.New("manager: transaction has no raw data or contract")
	}
	head := m.headUnsafe()
	if head == nil || head.Block == nil {
		return nil, errors.New("manager: transaction submission before chain bootstrap")
	}
	owner, err := actuator.TransactionOwner(tx)
	if err != nil {
		return nil, err
	}
	if len(owner) == 0 || len(tx.GetSignature()) == 0 {
		return nil, errors.New("manager: transaction requires an owner and signature")
	}
	if err := validateTransactionWindow(tx.GetRawData(), head.Block.GetBlockHeader().GetRawData().GetTimestamp()); err != nil {
		return nil, err
	}
	txID := actuator.TxID(tx)
	if !gotroncrypto.VerifyBlockSignature(txID, tx.GetSignature()[0], owner) {
		return nil, errors.New("manager: invalid transaction signature")
	}
	m.txMu.Lock()
	if _, exists := m.pending[string(txID)]; exists {
		m.txMu.Unlock()
		return append([]byte(nil), txID...), nil
	}
	if len(m.pending) >= maxPendingTransactions {
		m.txMu.Unlock()
		return nil, errors.New("manager: transaction pool is full")
	}
	m.txMu.Unlock()

	m.db.BuildSession()
	defer m.db.Revoke()
	if m.feeAccounting {
		plan, err := m.planTransactionFee(tx)
		if err != nil {
			return nil, fmt.Errorf("manager: transaction fee plan: %w", err)
		}
		if plan != nil {
			if _, err := m.chargeTransactionFee(plan); err != nil {
				return nil, fmt.Errorf("manager: transaction fee charge: %w", err)
			}
		}
	}
	hdr := head.Block.GetBlockHeader().GetRawData()
	res, err := actuator.Apply(m.state, tx, actuator.BlockContext{
		Number:    head.Num + 1,
		Timestamp: hdr.GetTimestamp(),
		Witness:   hdr.GetWitnessAddress(),
		Version:   hdr.GetVersion(),
		Provider:  m.stateProvider,
	})
	if err != nil {
		return nil, fmt.Errorf("manager: transaction validation: %w", err)
	}
	if res.Unhandled > 0 && !m.lenient {
		return nil, fmt.Errorf("manager: transaction contains %d unsupported contract(s)", res.Unhandled)
	}
	// The defer above revokes the dry-run state. Re-lock only after all expensive validation
	// so duplicate submissions do not hold the pool mutex while executing TVM.
	m.txMu.Lock()
	m.pending[string(txID)] = proto.Clone(tx).(*core.Transaction)
	m.txMu.Unlock()
	if m.transactionSink != nil {
		queued := proto.Clone(tx).(*core.Transaction)
		go m.transactionSink(queued)
	}
	return append([]byte(nil), txID...), nil
}

// PendingTransactions returns a deterministic tx-id-sorted snapshot for block production.
func (m *Manager) PendingTransactions() []*core.Transaction {
	var now int64
	if head := m.HeadBlock(); head != nil {
		now = head.GetBlockHeader().GetRawData().GetTimestamp()
	}
	m.txMu.Lock()
	defer m.txMu.Unlock()
	type item struct {
		id string
		tx *core.Transaction
	}
	items := make([]item, 0, len(m.pending))
	for id, tx := range m.pending {
		if now > 0 && tx.GetRawData().GetExpiration() > 0 && tx.GetRawData().GetExpiration() <= now {
			delete(m.pending, id)
			continue
		}
		items = append(items, item{id: id, tx: tx})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })
	out := make([]*core.Transaction, len(items))
	for i, item := range items {
		out[i] = proto.Clone(item.tx).(*core.Transaction)
	}
	return out
}

func validateTransactionWindow(raw *core.TransactionRaw, headTimestamp int64) error {
	if raw == nil {
		return errors.New("manager: transaction has no raw data")
	}
	if raw.GetExpiration() > 0 {
		if raw.GetExpiration() <= headTimestamp {
			return errors.New("manager: transaction has expired")
		}
		if headTimestamp > 0 && raw.GetExpiration()-headTimestamp > maxTransactionLifetimeMs {
			return errors.New("manager: transaction expiration exceeds 24-hour lifetime")
		}
	}
	if raw.GetTimestamp() > 0 && headTimestamp > 0 && raw.GetTimestamp() > headTimestamp+maxTransactionLifetimeMs {
		return errors.New("manager: transaction timestamp is too far in the future")
	}
	return nil
}

func (m *Manager) removePending(txs []*core.Transaction) {
	if len(txs) == 0 {
		return
	}
	m.txMu.Lock()
	defer m.txMu.Unlock()
	for _, tx := range txs {
		if tx != nil {
			delete(m.pending, string(actuator.TxID(tx)))
		}
	}
}

// Account returns a detached account snapshot for API consumers.
func (m *Manager) Account(addr []byte) (*core.Account, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	a, err := m.state.Accounts.Get(addr)
	if err != nil {
		return nil, err
	}
	return proto.Clone(a).(*core.Account), nil
}

// TransactionByID searches the retained canonical ancestry for a transaction id and
// returns detached transaction and containing-block snapshots. The lookup is intentionally
// bounded by the Khaos retention window; a future solidification index will extend it below
// that window without changing the API contract.
func (m *Manager) TransactionByID(id []byte) (*core.Transaction, *core.Block, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	if len(id) != block.HashLen {
		return nil, nil, fmt.Errorf("manager: transaction id must be %d bytes", block.HashLen)
	}
	current := m.headUnsafe()
	for current != nil {
		if current.Block == nil {
			break
		}
		for _, tx := range current.Block.GetTransactions() {
			if tx == nil || !bytes.Equal(actuator.TxID(tx), id) {
				continue
			}
			return proto.Clone(tx).(*core.Transaction), proto.Clone(current.Block).(*core.Block), nil
		}
		if current.Parent != nil {
			current = current.Parent
			continue
		}
		parent, err := m.historicalParentUnsafe(current.Block)
		if err != nil || parent == nil {
			break
		}
		current = &khaos.KBlock{Block: parent, Num: block.Number(parent)}
	}
	return nil, nil, fmt.Errorf("manager: transaction %x not retained", id)
}

// TransactionInfoByID returns the retained block location and canonical transaction result
// fields. Execution receipts are populated as the durable receipt index grows; this bounded
// implementation still reports the on-chain transaction result embedded in the transaction.
func (m *Manager) TransactionInfoByID(id []byte) (*core.TransactionInfo, error) {
	tx, containing, err := m.TransactionByID(id)
	if err != nil {
		return nil, err
	}
	head := containing.GetBlockHeader().GetRawData()
	info := &core.TransactionInfo{
		Id:             append([]byte(nil), id...),
		BlockNumber:    head.GetNumber(),
		BlockTimeStamp: head.GetTimestamp(),
		Result:         core.TransactionInfo_SUCESS,
	}
	for _, result := range tx.GetRet() {
		if result == nil {
			continue
		}
		if result.GetFee() > info.Fee {
			info.Fee = result.GetFee()
		}
		if result.GetContractRet() != core.Transaction_Result_DEFAULT {
			if info.Receipt == nil {
				info.Receipt = &core.ResourceReceipt{}
			}
			info.Receipt.Result = result.GetContractRet()
			if result.GetContractRet() != core.Transaction_Result_SUCCESS {
				info.Result = core.TransactionInfo_FAILED
			}
		}
	}
	return info, nil
}

// ChainFrom returns a bounded ancestor-first batch ending at id for the block-sync
// transport. Khaos retains the recent fork tree; a production solidification store will
// eventually extend this lookup below the in-memory window.
func (m *Manager) ChainFrom(id []byte, limit int) ([]*core.Block, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	if limit <= 0 {
		return nil, errors.New("manager: chain batch limit must be positive")
	}
	n := m.khaos.Get(id)
	var durable *core.Block
	if n == nil && m.historicalBlock != nil {
		var err error
		durable, err = m.historicalBlock(id)
		if err != nil {
			durable = nil
		}
	}
	if n == nil && durable == nil {
		return nil, fmt.Errorf("manager: block %x not retained", id)
	}
	var reverse []*core.Block
	for n != nil && len(reverse) < limit {
		if n.Block == nil {
			return nil, errors.New("manager: retained block is nil")
		}
		reverse = append(reverse, proto.Clone(n.Block).(*core.Block))
		n = n.Parent
	}
	if n == nil && durable == nil && len(reverse) > 0 && m.historicalBlock != nil && len(reverse) < limit {
		durable, _ = m.historicalParentUnsafe(reverse[len(reverse)-1])
	}
	for durable != nil && len(reverse) < limit {
		reverse = append(reverse, proto.Clone(durable).(*core.Block))
		parent, err := m.historicalParentUnsafe(durable)
		if err != nil {
			break
		}
		durable = parent
	}
	batch := make([]*core.Block, len(reverse))
	for i := range reverse {
		batch[len(reverse)-1-i] = reverse[i]
	}
	return batch, nil
}

// CommitApplied flushes the canonical branch's open revoking sessions into the committed
// database. A live Manager keeps these sessions open so fork switching can revoke them; a
// clean Node shutdown calls this after services stop, making the current head's state durable
// before its block header is persisted. It is deliberately not called by PushBlock.
func (m *Manager) CommitApplied() error {
	if err := m.db.CommitAllAtomic(nil); err != nil {
		return fmt.Errorf("manager: commit applied state: %w", err)
	}
	m.applied = nil
	return nil
}

// CommitAppliedWithHead atomically flushes the canonical branch and records its head
// marker. It is the clean-shutdown durability boundary: a restart observes either the
// prior committed state/head or this complete pair, never a partially written marker.
func (m *Manager) CommitAppliedWithHead(head *core.Block) error {
	return m.CommitAppliedWithHeadAndMutations(head, nil)
}

// CommitAppliedWithHeadAndMutations extends the clean checkpoint with caller-supplied
// cleanup mutations (the block journal compaction in Node.Stop).
func (m *Manager) CommitAppliedWithHeadAndMutations(head *core.Block, extra []db.Mutation) error {
	if head == nil {
		if err := m.db.CommitAllAtomic(extra); err != nil {
			return fmt.Errorf("manager: commit applied state: %w", err)
		}
		m.applied = nil
		return nil
	}
	encoded, err := deterministicProto.Marshal(head)
	if err != nil {
		return fmt.Errorf("manager: marshal chain head: %w", err)
	}
	mutations := append([]db.Mutation{{Key: chainHeadKey, Value: encoded}}, extra...)
	if err := m.db.CommitAllAtomic(mutations); err != nil {
		return fmt.Errorf("manager: commit state and chain head: %w", err)
	}
	m.applied = nil
	return nil
}

// Start seeds KhaosDB with a root block (genesis or a snapshot block) as the head,
// without touching account state, and records the root's header timestamp as
// LATEST_BLOCK_HEADER_TIMESTAMP so the first processed block's transactions read the
// root's timestamp as "now" — exactly what a java-tron node that had applied the root
// would report. Replay begins from the root's children.
func (m *Manager) Start(root *core.Block) error {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	if err := m.khaos.Start(root); err != nil {
		return fmt.Errorf("manager: seed khaos: %w", err)
	}
	return m.finishStart(root)
}

// RestoreCanonical rebuilds KhaosDB's canonical ancestry from durable block bytes after
// the state/head checkpoint has been restored.  It deliberately does not execute
// transactions: the committed state already represents the persisted head, so replaying
// these blocks would double-apply balances and resource windows.  Unclean blocks remain
// outside this path because the durable head marker still points at the last clean state;
// recoverJournal applies those blocks through the normal Manager pipeline afterward.
func (m *Manager) RestoreCanonical(blocks []*core.Block) error {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	return m.restoreCanonicalUnsafe(blocks)
}

func (m *Manager) restoreCanonicalUnsafe(blocks []*core.Block) error {
	for i, b := range blocks {
		if b == nil {
			return fmt.Errorf("manager: canonical block %d is nil", i)
		}
		if err := validateBlock(b); err != nil {
			return fmt.Errorf("manager: canonical block %d: %w", i, err)
		}
		if _, err := m.khaos.Push(b); err != nil {
			return fmt.Errorf("manager: restore canonical block %d: %w", block.Number(b), err)
		}
	}
	return nil
}

// StartAt seeds a mid-chain replay from a trusted snapshot identity. The snapshot block
// header may be synthetic (fixtures often omit the full parent header), but parentID is the
// real on-chain hash and is used to link the first block pushed after the snapshot. This is
// deliberately separate from Start so normal node bootstrap always recomputes its genesis
// id from bytes.
func (m *Manager) StartAt(root *core.Block, id []byte) error {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	if err := m.khaos.StartWithID(root, id); err != nil {
		return fmt.Errorf("manager: seed khaos snapshot: %w", err)
	}
	return m.finishStart(root)
}

func (m *Manager) finishStart(root *core.Block) error {
	ts := root.GetBlockHeader().GetRawData().GetTimestamp()
	if err := m.state.Properties.SaveLatestBlockHeaderTimestamp(ts); err != nil {
		return fmt.Errorf("manager: seed header timestamp: %w", err)
	}
	// Seed NEXT_MAINTENANCE_TIME to the root's timestamp so the first processed block runs a
	// (typically empty) maintenance and aligns the 6h schedule — java-tron initializes it at
	// genesis likewise.
	if err := m.state.Properties.SaveNextMaintenanceTime(ts); err != nil {
		return fmt.Errorf("manager: seed maintenance time: %w", err)
	}
	return nil
}

// RunMaintenance runs the DPoS maintenance window (java-tron MaintenanceManager.doMaintenance),
// in three ordered phases:
//
//  1. Vi accumulation — while the new reward algorithm is active, fold each witness's
//     just-closed-cycle reward pool into its cumulative per-vote index, using the vote counts
//     as they stood DURING the cycle (i.e. before this window's tally).
//  2. Vote tally — sum each voter's (new - old) delta per candidate and add it to the witness's
//     vote count, then clear the VotesStore for the next epoch.
//  3. Cycle advance — while allowChangeDelegation, bump CURRENT_CYCLE_NUMBER and snapshot each
//     witness's brokerage + (post-tally) vote count into the new cycle's per-cycle slots.
//
// Phases 1 and 3 are dormant from genesis (their gate flags default off), so a from-genesis
// chain sees only the tally — unchanged behavior. The guarded active-27 ranking is refreshed
// for witness validation when maintenance runs; standby incentives, isJobs persistence, and
// GR-power removal remain deferred.
func (m *Manager) RunMaintenance() error {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	return m.runMaintenanceUnsafe()
}

func (m *Manager) runMaintenanceUnsafe() error {
	props := m.state.Properties
	curCycle, err := props.CurrentCycleNumber()
	if err != nil {
		return err
	}

	// Phase 1: Vi accumulation (before the tally, using this cycle's vote counts).
	useNew, err := props.UseNewRewardAlgorithm()
	if err != nil {
		return err
	}
	if useNew {
		if err := m.state.Witnesses.Each(func(w *core.Witness) error {
			return m.state.Delegation.AccumulateWitnessVi(curCycle, w.GetAddress(), w.GetVoteCount())
		}); err != nil {
			return err
		}
	}

	// Phase 2: vote tally.
	deltas := map[string]int64{}
	var voters [][]byte
	if err := m.state.Votes.Each(func(v *core.Votes) error {
		for _, ov := range v.GetOldVotes() {
			deltas[string(ov.GetVoteAddress())] -= ov.GetVoteCount()
		}
		for _, nv := range v.GetNewVotes() {
			deltas[string(nv.GetVoteAddress())] += nv.GetVoteCount()
		}
		voters = append(voters, v.GetAddress())
		return nil
	}); err != nil {
		return err
	}
	for _, addr := range voters {
		if err := m.state.Votes.Delete(addr); err != nil {
			return err
		}
	}
	// Apply deltas per witness. Order-independent (each witness updated once), so the map
	// iteration does not affect the result.
	for addrStr, delta := range deltas {
		if delta == 0 {
			continue
		}
		w, err := m.state.Witnesses.Get([]byte(addrStr))
		if err != nil {
			continue // candidate is not (or no longer) a witness — skip, as java-tron does
		}
		w.VoteCount += delta
		if err := m.state.Witnesses.Put(w); err != nil {
			return err
		}
	}

	// Phase 3: cycle advance (after the tally, snapshotting post-tally vote counts).
	change, err := props.AllowChangeDelegation()
	if err != nil {
		return err
	}
	if change {
		nextCycle := curCycle + 1
		if err := props.SaveCurrentCycleNumber(nextCycle); err != nil {
			return err
		}
		if err := m.state.Witnesses.Each(func(w *core.Witness) error {
			b, err := m.state.Delegation.GetBrokerage(w.GetAddress())
			if err != nil {
				return err
			}
			if err := m.state.Delegation.SetBrokerageAt(nextCycle, w.GetAddress(), b); err != nil {
				return err
			}
			return m.state.Delegation.SetWitnessVote(nextCycle, w.GetAddress(), w.GetVoteCount())
		}); err != nil {
			return err
		}
	}
	// The next slot must use the post-maintenance vote ranking. This snapshot is updated
	// while PushBlock holds the manager write lock, so network validation and production see
	// one coherent schedule until the next maintenance window.
	m.refreshConsensusScheduleUnsafe()
	return nil
}

// InitGenesis loads the genesis accounts/witnesses into the committed base state and
// seeds KhaosDB with the genesis block as the head. Genesis state is committed directly
// (no revoking session) — it is the base every replayed block builds on.
func (m *Manager) InitGenesis(cfg *genesis.Config) error {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	if m.db.Depth() != 0 {
		return errors.New("manager: InitGenesis must run on a fresh database")
	}
	if err := cfg.Load(m.state); err != nil {
		return fmt.Errorf("manager: load genesis state: %w", err)
	}
	gb, err := cfg.Block()
	if err != nil {
		return fmt.Errorf("manager: build genesis block: %w", err)
	}
	if err := m.khaos.Start(gb); err != nil {
		return fmt.Errorf("manager: seed khaos: %w", err)
	}
	return m.finishStart(gb)
}

// validateBlock recomputes the transaction Merkle root and checks it against the root
// carried in the header. This is the M2 consensus assertion: our merkle == java-tron's.
func validateBlock(b *core.Block) error {
	got, err := block.CalcTxTrieRoot(b.GetTransactions())
	if err != nil {
		return err
	}
	want := b.GetBlockHeader().GetRawData().GetTxTrieRoot()
	if !bytes.Equal(got, want) {
		return fmt.Errorf("%w: got %x want %x", ErrTxTrieRootMismatch, got, want)
	}
	return nil
}

// PushBlock validates a block, inserts it into the fork tree, and either extends the
// head linearly or switches to it as a longer branch. A duplicate or shorter side
// branch is a no-op (stored only). Mirrors java-tron Manager.pushBlock ordering.
func (m *Manager) PushBlock(b *core.Block) error {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	return m.pushBlockUnsafe(b)
}

func (m *Manager) pushBlockUnsafe(b *core.Block) error {
	id, err := block.ID(b)
	if err != nil {
		return err
	}
	if m.khaos.Contains(id) { // de-dup
		return nil
	}
	if err := validateBlock(b); err != nil {
		return err
	}
	oldHead := m.headUnsafe()
	if oldHead == nil {
		return errors.New("manager: PushBlock before InitGenesis")
	}
	if m.journalSink != nil {
		if err := m.journalSink(b); err != nil {
			return fmt.Errorf("manager: journal block: %w", err)
		}
	}

	if m.consensusRules != nil {
		parent := m.khaos.Get(block.ParentHash(b))
		if parent == nil || parent.Block == nil {
			// Let KhaosDB return its canonical ErrUnlinked below; this keeps the
			// network sync path's error classification stable.
		} else if err := m.consensusRules.ValidateChild(parent.Block, b, time.Now()); err != nil {
			return err
		}
	}

	node, err := m.khaos.Push(b)
	if err != nil {
		return err // ErrUnlinked: parent unknown
	}

	// Not the new head: a shorter side branch. Stored in khaos, state untouched.
	if !bytes.Equal(m.headUnsafe().ID, node.ID) {
		return nil
	}

	// New head. Either it extends the currently-applied tip (linear) or it overtook a
	// different branch (fork switch).
	if bytes.Equal(node.ParentID, oldHead.ID) {
		return m.applyOnTop(node, oldHead)
	}
	return m.switchFork(node, oldHead)
}

// applyOnTop opens a session and applies the block on top of the current state. On
// failure the session is revoked so committed state is untouched.
func (m *Manager) applyOnTop(node, oldHead *khaos.KBlock) error {
	m.db.BuildSession()
	if err := m.processBlock(node.Block); err != nil {
		m.db.Revoke()
		m.khaos.RejectTip(node.ID, oldHead)
		return err
	}
	m.applied = append(m.applied, appliedRef{id: node.ID, num: node.Num})
	m.removePending(node.Block.GetTransactions())
	return nil
}

// processBlock applies every transaction in a block to state via the actuator registry.
// It runs inside an already-open revoking session opened by the caller.
func (m *Manager) processBlock(b *core.Block) error {
	if m.checkpointAdmission {
		if err := m.checkCheckpointAdmission(b); err != nil {
			return err
		}
	}
	hdr := b.GetBlockHeader().GetRawData()
	blk := actuator.BlockContext{
		Number:    hdr.GetNumber(),
		Timestamp: hdr.GetTimestamp(),
		Witness:   hdr.GetWitnessAddress(),
		Version:   hdr.GetVersion(),
		Provider:  m.stateProvider,
	}
	var receipts []*actuator.Receipt
	var feeReceipts []bandwidth.Receipt
	var ledger *feeLedger
	if m.feeAccounting {
		var err error
		ledger, err = openFeeLedger(m.state.Properties, m.checkpointAdmission)
		if err != nil {
			return fmt.Errorf("manager: block %d fee ledger: %w", blk.Number, err)
		}
	}
	// This path has an authoritative native duplicate index, unlike a partially
	// provisioned diagnostic or a live database not backfilled with native IDs.
	var indexedIDs [][]byte
	var inclusion block.InclusionPolicy
	// Native validBlock bypasses the schedule only for the first child of genesis.
	checkSchedule := hdr.Number > 1
	if m.checkpointAdmission && (checkSchedule || len(b.GetTransactions()) != 0) {
		var err error
		inclusion, err = m.checkpointInclusionPolicy(checkSchedule)
		if err != nil {
			return fmt.Errorf("block %d inclusion policy: %w", blk.Number, err)
		}
		if checkSchedule {
			if err := m.checkNativeSchedule(hdr, inclusion); err != nil {
				return fmt.Errorf("block %d: %w", blk.Number, err)
			}
		}
	}
	var history *CheckpointHistoryWrite
	var permissions *actuator.BlockPermissions
	if m.checkpointAdmission {
		var err error
		// A received block is prevalidated against the parent, before
		// the history overwrite, transaction index checks or any fee debit.
		permissions, err = actuator.CheckBlockPermissions(m.state, b.Transactions)
		if err != nil {
			return fmt.Errorf("block %d: %w", blk.Number, err)
		}
		history, err = m.writeCheckpointHistory(hdr)
		if err != nil {
			return fmt.Errorf("block %d TIP-2935: %w", hdr.Number, err)
		}
	}
	for i, tx := range b.GetTransactions() {
		if m.replayFilter != nil && !m.replayFilter(tx) {
			continue
		}
		if m.lenient {
			if err := m.provisionReplay(tx); err != nil {
				return fmt.Errorf("manager: block %d tx %d provision: %w", block.Number(b), i, err)
			}
		}
		var indexedID []byte
		if m.checkpointAdmission {
			if err := inclusion.CheckCounts(tx); err != nil {
				return fmt.Errorf("block %d tx %d: %w", blk.Number, i, err)
			}
			if err := block.CheckTAPOS(tx.GetRawData(), m.state.RecentBlock); err != nil {
				return fmt.Errorf("block %d tx %d: %w", blk.Number, i, err)
			}
			if err := inclusion.CheckCommon(tx); err != nil {
				return fmt.Errorf("block %d tx %d: %w", blk.Number, i, err)
			}
			indexedID = actuator.TxID(tx)
			if err := m.state.RequireUnseenTransaction(indexedID); err != nil {
				return fmt.Errorf("block %d tx %d: %w", blk.Number, i, err)
			}
		}
		if m.feeAccounting {
			plan, err := m.planTransactionFee(tx)
			if err != nil {
				return fmt.Errorf("manager: block %d tx %d fee plan: %w", block.Number(b), i, err)
			}
			// Bandwidth and native surcharges precede VM admission. The enclosing
			// block session rolls back the debit if subsequent validation fails.
			if plan != nil {
				charge, err := m.chargeTransactionFee(plan)
				if err != nil {
					return fmt.Errorf("manager: block %d tx %d fee charge: %w", block.Number(b), i, err)
				}
				if err := ledger.wire(charge, plan.creates); err != nil {
					return fmt.Errorf("manager: block %d tx %d wire fee ledger: %w", blk.Number, i, err)
				}
				feeReceipts = append(feeReceipts, charge)
			}
		}
		res, err := actuator.Apply(m.state, tx, blk)
		if err != nil {
			return fmt.Errorf("manager: block %d tx %d: %w", block.Number(b), i, err)
		}
		if res.Unhandled > 0 && !m.lenient {
			return fmt.Errorf("manager: block %d tx %d contains %d unsupported contract(s)",
				block.Number(b), i, res.Unhandled)
		}
		for _, vm := range res.Receipts {
			if err := ledger.energy(vm.Energy.EnergyFee); err != nil {
				return fmt.Errorf("manager: block %d tx %d energy fee ledger: %w", blk.Number, i, err)
			}
		}
		if m.checkpointAdmission {
			// Native processTransaction posts even an included OUT_OF_ENERGY
			// receipt. An actual rejection above, or a later block failure, does not commit it.
			if err := m.state.IndexTransaction(blk.Number, indexedID); err != nil {
				return err
			}
			indexedIDs = append(indexedIDs, indexedID)
		}
		receipts = append(receipts, res.Receipts...)
	}
	// Native post-genesis blocks settle against the actual candidate set,
	// inside the same revocable session as all transaction and index writes.
	var settlement *CheckpointSettlement
	if m.checkpointAdmission && checkSchedule {
		if ledger == nil {
			return fmt.Errorf("manager: native checkpoint requires strict fee ledger")
		}
		var err error
		settlement, err = m.settleCheckpoint(hdr, inclusion)
		if err != nil {
			return fmt.Errorf("manager: block %d settlement: %w", hdr.Number, err)
		}
	} else {
		// Diagnostic and genesis paths do not have native standby state.
		pay, err := m.state.Properties.WitnessPayPerBlock()
		if err != nil {
			return fmt.Errorf("manager: block %d witness-pay: %w", hdr.Number, err)
		}
		if err = actuator.PayBlockReward(m.state, hdr.WitnessAddress, pay); err != nil {
			return fmt.Errorf("manager: block %d block-reward: %w", hdr.Number, err)
		}
	}
	// DPoS maintenance / vote tally: when this block crosses NEXT_MAINTENANCE_TIME, apply the
	// accumulated votes to witness counts and advance the schedule — after the block's txs,
	// before the header-timestamp save (java-tron consensus.applyBlock ordering).
	next, err := m.state.Properties.NextMaintenanceTime()
	if err != nil {
		return fmt.Errorf("manager: block %d next-maintenance: %w", block.Number(b), err)
	}
	maintenanceDue := hdr.GetTimestamp() >= next
	if maintenanceDue {
		if err := m.runMaintenanceUnsafe(); err != nil {
			return fmt.Errorf("manager: block %d maintenance: %w", block.Number(b), err)
		}
		if err := m.state.Properties.UpdateNextMaintenanceTime(hdr.GetTimestamp()); err != nil {
			return fmt.Errorf("manager: block %d update-maintenance: %w", block.Number(b), err)
		}
	}

	if m.checkpointAdmission {
		// Native MaintenanceManager.applyBlock publishes the flag for the NEXT
		// block even on a normal slot; the consumed parent flag must not leak.
		var flag int64
		if maintenanceDue {
			flag = 1
		}
		if err := m.state.Properties.PutInt64([]byte("state_flag"), flag); err != nil {
			return err
		}
		if settlement != nil {
			raw, e := m.db.Get([]byte(activeScheduleKey))
			if e != nil {
				return e
			}
			settlement.Stats.SolidHeight, e = consensus.AdvanceCheckpointSolid(m.state, raw, hdr.Number)
			if e != nil {
				return fmt.Errorf("manager: block %d solid height: %w", hdr.Number, e)
			}
		}
		id, err := block.ID(b)
		if err != nil {
			return err
		}
		if err = m.state.SaveRecentBlock(id); err != nil {
			return err
		}
		if err = m.state.SaveRecentTransactions(blk.Number, indexedIDs); err != nil {
			return err
		}
	}

	// Advance LATEST_BLOCK_HEADER_TIMESTAMP only AFTER the block's transactions, mirroring
	// java-tron Manager.processBlock -> updateDynamicProperties ordering: actuators inside
	// block N read block N-1's timestamp as "now". Runs inside the block's revoking session,
	// so a revoked block rolls the property back too.
	if err := m.state.Properties.SaveLatestBlockHeaderTimestamp(hdr.GetTimestamp()); err != nil {
		return fmt.Errorf("manager: block %d header timestamp: %w", block.Number(b), err)
	}
	if settlement != nil && m.settlementSink != nil {
		settlement.HashHistory = history
		settlement.Permissions = permissions
		m.settlementSink(settlement)
	}
	if m.receiptSink != nil && len(receipts) > 0 {
		m.receiptSink(blk.Number, receipts)
	}
	if m.feeSink != nil && len(feeReceipts) > 0 {
		m.feeSink(blk.Number, feeReceipts)
	}
	return nil
}

type transactionFeePlan struct {
	txID       []byte
	owner      []byte
	charge     bandwidth.Charge
	accountFee int64
	now        int64
	params     bandwidth.Params

	assetCharge *bandwidth.AssetCharge
	creates     bool // classification is independent of the system creation surcharge
}

func (m *Manager) planTransactionFee(tx *core.Transaction) (*transactionFeePlan, error) {
	owner, err := actuator.TransactionOwner(tx)
	if err != nil {
		return nil, err
	}
	if len(owner) == 0 {
		// Unregistered contracts are intentionally fee-invisible in lenient replay mode;
		// strict Apply will reject them before a block can become canonical.
		return nil, nil
	}
	acct, err := m.state.Accounts.Get(owner)
	if err != nil {
		// A historical VM provider may supply the caller's balance to the TVM while
		// deliberately omitting resource-window/account metadata. Do not invent a fee
		// debit in that diagnostic mode; the provider-backed replay only signs VM output.
		if m.stateProvider != nil {
			return nil, nil
		}
		return nil, fmt.Errorf("fee payer %x: %w", owner, err)
	}
	enabled, _, err := m.state.Properties.GetInt64([]byte("ALLOW_CREATION_OF_CONTRACTS"))
	if err != nil {
		return nil, err
	}
	size, err := bandwidth.BillableSize(tx, enabled == 1)
	if err != nil {
		return nil, fmt.Errorf("serialize transaction: %w", err)
	}
	freeLimit, err := m.state.Properties.FreeNetLimit()
	if err != nil {
		return nil, err
	}
	totalLimit, err := m.state.Properties.TotalNetLimit()
	if err != nil {
		return nil, err
	}
	totalWeight, err := m.state.Properties.TotalNetWeight()
	if err != nil {
		return nil, err
	}
	transactionFee, err := m.state.Properties.TransactionFee()
	if err != nil {
		return nil, err
	}
	now, err := m.state.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return nil, err
	}
	epoch, err := m.state.Properties.ResourceGenesisTimestamp()
	if err != nil {
		return nil, err
	}
	window, err := m.state.Properties.ResourceWindowPolicy()
	if err != nil {
		return nil, err
	}
	params := bandwidth.Params{
		FreeNetLimit:   freeLimit,
		TotalNetLimit:  totalLimit,
		TotalNetWeight: totalWeight,
		Window:         window, GenesisTimestamp: epoch,
		TransactionFee: transactionFee,
	}
	plan := &transactionFeePlan{
		txID:   actuator.TxID(tx),
		owner:  owner,
		now:    now,
		params: params,
	}
	creates := accountCreateTarget(tx) != nil
	if target := transferTarget(tx); len(target) > 0 {
		has, err := m.state.Accounts.Has(target)
		if err != nil {
			return nil, err
		}
		creates = !has
	}
	plan.creates = creates
	if !creates {
		plan.charge, plan.assetCharge, err = m.planExistingBandwidth(tx, size, acct, now, params)
		if err != nil {
			return nil, err
		}
	} else {
		rate, err := m.state.Properties.CreateAccountBandwidthRate()
		if err != nil {
			return nil, err
		}
		fixed, err := m.state.Properties.CreateAccountFee()
		if err != nil {
			return nil, err
		}
		plan.charge, err = bandwidth.ActivationCharge(size, rate, fixed, acct, now, params)
		if err != nil {
			return nil, err
		}
		plan.accountFee, err = m.state.Properties.CreateAccountSystemFee()
		if err != nil {
			return nil, err
		}
	}
	return plan, nil
}

func (m *Manager) chargeTransactionFee(plan *transactionFeePlan) (bandwidth.Receipt, error) {
	acct, err := m.feeAccount(plan)
	if err != nil {
		return bandwidth.Receipt{}, fmt.Errorf("fee payer %x: %w", plan.owner, err)
	}
	fee := plan.charge.NetFee + plan.accountFee
	if acct.GetBalance() < fee {
		return bandwidth.Receipt{}, fmt.Errorf("fee payer %x balance %d < fee %d", plan.owner, acct.GetBalance(), fee)
	}
	acct.Balance -= fee
	if err := m.applyBandwidthPlan(plan, acct); err != nil {
		return bandwidth.Receipt{}, err
	}
	if err := m.state.Accounts.Put(acct); err != nil {
		return bandwidth.Receipt{}, err
	}
	return bandwidth.Receipt{
		TxID:               append([]byte(nil), plan.txID...),
		Owner:              append([]byte(nil), plan.owner...),
		Size:               plan.charge.Size,
		FreeNetUsage:       plan.charge.FreeNetUsed,
		NetUsage:           plan.charge.NetUsed,
		NetFee:             plan.charge.NetFee,
		AccountCreationFee: plan.accountFee,
		Fee:                fee,
	}, nil
}

// transferTarget returns the recipient for native TRX/TRC10 transfers. Account creation
// fees apply only when these high-frequency transfer paths materialize a new account.
func transferTarget(tx *core.Transaction) []byte {
	if tx == nil || tx.GetRawData() == nil || len(tx.GetRawData().GetContract()) == 0 {
		return nil
	}
	c := tx.GetRawData().GetContract()[0]
	if c == nil || c.GetParameter() == nil {
		return nil
	}
	switch c.GetType() {
	case core.Transaction_Contract_TransferContract:
		v := new(core.TransferContract)
		if c.GetParameter().UnmarshalTo(v) == nil {
			return v.GetToAddress()
		}
	case core.Transaction_Contract_TransferAssetContract:
		v := new(core.TransferAssetContract)
		if c.GetParameter().UnmarshalTo(v) == nil {
			return v.GetToAddress()
		}
	}
	return nil
}

// accountCreateTarget returns the address materialized by AccountCreateContract. Its fee is
// charged for every valid account-create transaction, unlike a transfer where the fee applies
// only when the recipient is absent.
func accountCreateTarget(tx *core.Transaction) []byte {
	if tx == nil || tx.GetRawData() == nil || len(tx.GetRawData().GetContract()) == 0 {
		return nil
	}
	c := tx.GetRawData().GetContract()[0]
	if c == nil || c.GetType() != core.Transaction_Contract_AccountCreateContract || c.GetParameter() == nil {
		return nil
	}
	v := new(core.AccountCreateContract)
	if c.GetParameter().UnmarshalTo(v) != nil || len(v.GetAccountAddress()) == 0 {
		return nil
	}
	return v.GetAccountAddress()
}

// provisionReplay tops up Transfer/FreezeBalance owners to cover their transfer/freeze
// amount when the Manager runs in replay-provisioning mode (see EnableReplayProvisioning).
// Writes land in the current open session, so they revoke cleanly with the block.
// (UnfreezeBalance cannot be provisioned: it carries no amount and needs a pre-existing
// expired frozen entry — historical mid-span unfreezes would need real prior state.)
func (m *Manager) provisionReplay(tx *core.Transaction) error {
	for _, c := range tx.GetRawData().GetContract() {
		var owner []byte
		var amount int64
		switch c.GetType() {
		case core.Transaction_Contract_TransferContract:
			tc := new(core.TransferContract)
			if err := c.GetParameter().UnmarshalTo(tc); err != nil {
				return err
			}
			owner, amount = tc.GetOwnerAddress(), tc.GetAmount()
		case core.Transaction_Contract_TransferAssetContract:
			tc := new(core.TransferAssetContract)
			if err := c.GetParameter().UnmarshalTo(tc); err != nil {
				return err
			}
			owner, amount = tc.GetOwnerAddress(), 0
			acc, err := m.state.Accounts.Get(owner)
			if err != nil {
				acc = &core.Account{Address: owner}
			}
			key := string(tc.GetAssetName())
			if acc.AssetV2 == nil {
				acc.AssetV2 = make(map[string]int64)
			}
			if acc.AssetV2[key] < tc.GetAmount() {
				acc.AssetV2[key] = tc.GetAmount()
				if err := m.state.Accounts.Put(acc); err != nil {
					return err
				}
			}
			continue
		case core.Transaction_Contract_FreezeBalanceContract:
			fc := new(core.FreezeBalanceContract)
			if err := c.GetParameter().UnmarshalTo(fc); err != nil {
				return err
			}
			owner, amount = fc.GetOwnerAddress(), fc.GetFrozenBalance()
		case core.Transaction_Contract_VoteWitnessContract:
			if err := m.provisionVote(c); err != nil {
				return err
			}
			continue
		default:
			continue
		}
		acc, err := m.state.Accounts.Get(owner)
		if err != nil {
			acc = &core.Account{Address: owner}
		}
		if acc.GetBalance() < amount {
			acc.Balance = amount
			if err := m.state.Accounts.Put(acc); err != nil {
				return err
			}
		}
	}
	return nil
}

// provisionVote provisions a VoteWitnessContract's prerequisites for mid-chain replay: the
// candidate witnesses (so the vote passes the witness-exists check) and the voter's TRON
// power (set V1 frozen to exactly cover the vote sum). Root verification is unaffected — this
// only lets the real vote tx apply; the on-chain vote/stake state is not the property tested.
func (m *Manager) provisionVote(c *core.Transaction_Contract) error {
	vc := new(core.VoteWitnessContract)
	if err := c.GetParameter().UnmarshalTo(vc); err != nil {
		return err
	}
	var sum int64
	for _, v := range vc.GetVotes() {
		sum += v.GetVoteCount()
		if has, _ := m.state.Witnesses.Has(v.GetVoteAddress()); !has {
			if err := m.state.Witnesses.Put(&core.Witness{Address: v.GetVoteAddress()}); err != nil {
				return err
			}
		}
	}
	acc, err := m.state.Accounts.Get(vc.GetOwnerAddress())
	if err != nil {
		acc = &core.Account{Address: vc.GetOwnerAddress()}
	}
	// TRX_PRECISION sun per vote; a single V1 frozen entry covers the required TRON power.
	acc.Frozen = []*core.Account_Frozen{{FrozenBalance: sum * 1_000_000}}
	return m.state.Accounts.Put(acc)
}

// switchFork revokes the old branch's open sessions and re-applies the new (longer)
// branch in ancestor-first order. If the new branch fails to apply, the old branch is
// restored so the node never lands in a half-applied state.
func (m *Manager) switchFork(newHead, oldHead *khaos.KBlock) error {
	newBr, oldBr, err := m.khaos.GetBranch(newHead.ID, oldHead.ID)
	if err != nil {
		return fmt.Errorf("manager: switchFork branch: %w", err)
	}

	// Revoke the old branch (it sits at the top of the session stack, tip-first).
	for range oldBr {
		m.db.Revoke()
		m.applied = m.applied[:len(m.applied)-1]
	}

	// Apply the new branch ancestor-first (GetBranch returns tip-first).
	for i := len(newBr) - 1; i >= 0; i-- {
		node := newBr[i]
		m.db.BuildSession()
		if err := m.processBlock(node.Block); err != nil {
			m.db.Revoke()
			m.restoreBranch(oldBr) // best-effort rollback to the prior head
			m.khaos.RejectTip(newHead.ID, oldHead)
			return fmt.Errorf("manager: switchFork apply %x: %w", node.ID, err)
		}
		m.applied = append(m.applied, appliedRef{id: node.ID, num: node.Num})
	}
	for i := len(newBr) - 1; i >= 0; i-- {
		m.removePending(newBr[i].Block.GetTransactions())
	}
	return nil
}

// restoreBranch re-applies a previously-revoked branch (ancestor-first) after a failed
// fork switch, returning the node to its prior head. Best-effort.
func (m *Manager) restoreBranch(branch []*khaos.KBlock) {
	for i := len(branch) - 1; i >= 0; i-- {
		node := branch[i]
		m.db.BuildSession()
		if err := m.processBlock(node.Block); err != nil {
			m.db.Revoke()
			return
		}
		m.applied = append(m.applied, appliedRef{id: node.ID, num: node.Num})
	}
}
