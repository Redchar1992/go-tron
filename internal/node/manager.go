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
// A named Nile node checkpoints only its proven solid prefix and keeps
// its later canonical suffix in the journal for replay.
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
	"log/slog"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/consensus"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/genesis"
	"github.com/Redchar1992/go-tron/internal/khaos"
	"github.com/Redchar1992/go-tron/internal/merkle"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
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
	db                 *db.Database
	state              *state.State
	khaos              *khaos.KhaosDB
	vmGenesisID        [block.HashLen]byte // block zero survives Khaos pruning; never the current head
	blackHoleAddress   []byte
	isGenesisWitness   func([]byte) bool   // immutable withdrawal exclusions, independent of active SRs
	vmSnapshotID       [block.HashLen]byte // trusted StartAt identity, not proof of a synthetic header's parent
	lowestRetained     int64               // proven lower bound for continuous canonical block reads
	importHeight       int64               // snapshot state cannot be rolled back below this height
	nileLedger         bool                // named real-chain ledger (mainnet or nile), including journal replay before services start
	expectedGenesisID  string              // pinned hex genesis block ID for real-chain ledger (defaults to NileGenesisID)
	nileWarnVMMismatch bool                // log instead of aborting on unimplemented TVM opcode result diffs during live sync
	nileWriteErr       error               // a failed write can have reached disk; reopen to resolve
	solidifyRetention  int                 // memory policy, never a source of consensus finality
	blockRetention     int64               // optional rolling block-body pruning window (0 = keep all)
	applied            []appliedRef        // head branch above the committed base; aligned with db sessions
	lenient            bool                // replay-provisioning: auto-fund missing TransferContract owners
	receiptSink        func(blockNum int64, receipts []*actuator.Receipt)
	feeSink            func(blockNum int64, receipts []bandwidth.Receipt)
	settlementSink     func(*CheckpointSettlement)
	checkpointTx       *int // optional rejection position, -1 outside the included transaction loop
	stateProvider      actuator.StateProvider
	// replayFilter narrows execution for a mid-chain differential fixture to the transactions
	// whose historical pre-state was captured. Block roots are still checked over the complete
	// transaction list; skipped transactions are an explicit scope choice, not a silent no-op.
	replayFilter  func(*core.Transaction) bool
	feeAccounting bool
	// consensusRules is nil for diagnostic replay and legacy callers. A live node may
	// install it before accepting network blocks to enforce parent/slot/witness invariants.
	checkpointAdmission  bool // require native parent witness permission and TAPOS ring; not diagnostic provisioning
	consensusRules       *consensus.Rules
	shadow               *consensus.Shadow
	chainMu              sync.RWMutex
	chainRevision        uint64
	txMu                 sync.Mutex
	pending              map[string]*core.Transaction
	transactionSink      func(*core.Transaction)
	journalSink          func(previousID []byte, accepted []*core.Block) error
	historicalBlock      func([]byte) (*core.Block, error)
	prefetchKV           db.KV                         // optional thread-safe committed KV for parallel block-cache pre-warming
	verifiedCanonicalIDs map[int64][block.HashLen]byte // O(1) index of cryptographically verified committed heights
	nileStandbyCache     *actuator.StandbyRanking      // per-maintenance-cycle top-127 standby ranking cache
}

// allowNilePQ reports whether Nile-only post-quantum signatures (FN_DSA_512)
// are enabled on this ledger. Always false on TRON Mainnet.
func (m *Manager) allowNilePQ() bool {
	return m.nileLedger && m.expectedGenesisID != config.MainnetGenesisID
}

// NewManager constructs a Manager over the given revoking database. maxFork bounds how
// far below the head KhaosDB retains blocks (0 = unbounded, for tests / short replays).
func NewManager(d *db.Database, maxFork int64) *Manager {
	return &Manager{
		db:            d,
		state:         state.New(d),
		khaos:         khaos.New(maxFork),
		feeAccounting: true,
		chainRevision: 1,
		pending:       make(map[string]*core.Transaction),
	}
}

// State exposes the chain stores (read-only use by callers / tests).
func (m *Manager) State() *state.State { return m.state }

// SetSolidifyRetention configures automatic periodic flushing of old revoking
// sessions into the committed base KV once at least 2*n sessions accumulate,
// keeping n recent sessions revocable for fork safety (0 disables auto-flush).
func (m *Manager) SetSolidifyRetention(n int) {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	m.solidifyRetention = n
}

// SetNileWarnVMMismatch allows live Nile sync to log VM result mismatches
// (e.g. unimplemented Stake2.0/vote opcodes) as warnings instead of halting.
func (m *Manager) SetNileWarnVMMismatch(warn bool) {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	m.nileWarnVMMismatch = warn
}

// SetReceiptSink registers a callback invoked with each applied block's VM receipts
// (energy bills + execution results from CreateSmartContract/TriggerSmartContract). The
// differential harness uses it to diff our receipts against on-chain values; nil (default)
// disables it. Receipts are emitted only for blocks that reach processBlock's tail (i.e.
// applied, not revoked).
func (m *Manager) SetReceiptSink(fn func(blockNum int64, receipts []*actuator.Receipt)) {
	m.receiptSink = fn
}

// SetFeeReceiptSink registers a callback for applied bandwidth and native fee receipts.
// No receipts from a rejected block or a transaction pre-execution are published here.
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

// SetBlockJournalSink installs the durable acceptance boundary for Node crash recovery.
// The ancestor-first suffix has executed in revocable sessions, but changing the
// visible head, removing pending transactions and publishing receipts depend on
// this single write succeeding. A mere candidate or same-block replay never calls it.
func (m *Manager) SetBlockJournalSink(fn func(previousID []byte, accepted []*core.Block) error) {
	m.journalSink = fn
}

// SetHistoricalBlockReader attaches the durable canonical block lookup used after Khaos
// prunes older ancestry. The reader must return db.ErrNotFound for an unknown id; it is kept
// behind a callback so Manager remains usable with in-memory databases and deterministic tests.
func (m *Manager) SetHistoricalBlockReader(fn func([]byte) (*core.Block, error)) {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	m.historicalBlock = fn
	m.chainRevision++
}

// SetBlockRetention enables atomic rolling pruning of finalized block bodies
// older than solid - retainBlocks on imported live-sync ledgers, advancing
// meta/chain/import-anchor in the same CommitBottomAtomic batch. Values below
// config.MinRetainBlocks are clamped up to preserve EVM BLOCKHASH safety.
func (m *Manager) SetBlockRetention(retainBlocks int64) {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	if retainBlocks <= 0 {
		m.blockRetention = 0
		return
	}
	if retainBlocks < config.MinRetainBlocks {
		retainBlocks = config.MinRetainBlocks
	}
	m.blockRetention = retainBlocks
}

// SetPrefetchKV attaches a thread-safe committed KV (e.g. PebbleKV) used solely
// for read-only parallel cache pre-warming before executing multi-tx blocks.
func (m *Manager) SetPrefetchKV(kv db.KV) {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	m.prefetchKV = kv
}

// mainnetUSDTAddr is TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t (41a614...ed13c).
// Used solely for read-only sr/ storage-slot cache pre-warming before serial
// block execution; never alters state or consensus behavior.
var mainnetUSDTAddr = [21]byte{
	0x41, 0xa6, 0x14, 0xf8, 0x03, 0xb6, 0xfd, 0x78, 0x09, 0x86,
	0xa4, 0x2c, 0x78, 0xec, 0x9c, 0x7f, 0x77, 0xe6, 0xde, 0xd1, 0x3c,
}

func evmMappingSlot(addr20 []byte, mappingSlot byte) (slot [32]byte) {
	var buf [64]byte
	copy(buf[12:32], addr20)
	buf[63] = mappingSlot
	copy(slot[:], crypto.Keccak256(buf[:]))
	return slot
}

func evmNestedMappingSlot(outer20, inner20 []byte, mappingSlot byte) (slot [32]byte) {
	outer := evmMappingSlot(outer20, mappingSlot)
	var buf [64]byte
	copy(buf[12:32], inner20)
	copy(buf[32:64], outer[:])
	copy(slot[:], crypto.Keccak256(buf[:]))
	return slot
}

func prefetchStorageSlot(kv db.KV, addrHash [32]byte, version int32, slot [32]byte) {
	newKey, oldKey := state.PhysicalStorageKeysFromHash(addrHash, version, slot)
	var kNew [3 + 48]byte
	copy(kNew[:3], "sr/")
	copy(kNew[3:], newKey[:])
	if found, _ := kv.Has(kNew[:]); !found {
		var kOld [3 + 32]byte
		copy(kOld[:3], "sr/")
		copy(kOld[3:], oldKey[:])
		_, _ = kv.Has(kOld[:])
	}
}

// prefetchBlockState warms Pebble's block cache in parallel across worker
// goroutines for keys a received block will immediately look up serially
// (txi/, owner/recipient accounts, delegation V2 rows, TRC10 issues, and
// smart-contract metadata/code/energy/storage). It never mutates state or
// touches revocable overlays.
func (m *Manager) prefetchBlockState(txs []*core.Transaction) {
	kv := m.prefetchKV
	if kv == nil || len(txs) < 8 {
		return
	}
	workers := runtime.GOMAXPROCS(0) * 2
	if workers > 16 {
		workers = 16
	}
	if workers > len(txs) {
		workers = len(txs)
	}
	if workers < 2 {
		return
	}
	var usdtAddrHash [32]byte
	var usdtVersion int32
	var usdtReady bool
	var usdtMetaKey [2 + 21]byte
	copy(usdtMetaKey[:2], "m/")
	copy(usdtMetaKey[2:], mainnetUSDTAddr[:])
	if rawMeta, err := kv.Get(usdtMetaKey[:]); err == nil {
		var meta core.SmartContract
		if proto.Unmarshal(rawMeta, &meta) == nil {
			if h, v, ok := state.ContractAddrHash(mainnetUSDTAddr[:], &meta); ok {
				usdtAddrHash, usdtVersion, usdtReady = h, v, true
				if orig := meta.GetOriginAddress(); len(orig) == 21 {
					var origKey [2 + 21]byte
					copy(origKey[:2], "a/")
					copy(origKey[2:], orig)
					_, _ = kv.Has(origKey[:])
				}
			}
		}
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			var txiKey [4 + 32]byte
			copy(txiKey[:4], "txi/")
			var accKey [2 + 21]byte
			copy(accKey[:2], "a/")
			var codeKey [2 + 21]byte
			copy(codeKey[:2], "c/")
			var metaKey [2 + 21]byte
			copy(metaKey[:2], "m/")
			var ceKey [3 + 21]byte
			copy(ceKey[:3], "ce/")
			var drKey [3 + 1 + 42]byte
			copy(drKey[:3], "dr/")
			for {
				i := int(next.Add(1) - 1)
				if i >= len(txs) {
					return
				}
				tx := txs[i]
				if tx == nil || tx.GetRawData() == nil || len(tx.RawData.Contract) != 1 {
					continue
				}
				if id := actuator.TxID(tx); len(id) == 32 {
					copy(txiKey[4:], id)
					_, _ = kv.Has(txiKey[:])
				}
				owner, ownerErr := actuator.TransactionOwner(tx)
				if ownerErr == nil && len(owner) == 21 {
					copy(accKey[2:], owner)
					_, _ = kv.Has(accKey[:])
				}
				c := tx.RawData.Contract[0]
				if c == nil || c.Parameter == nil {
					continue
				}
				switch c.Type {
				case core.Transaction_Contract_TransferContract:
					var tc core.TransferContract
					if proto.Unmarshal(c.Parameter.Value, &tc) == nil && len(tc.ToAddress) == 21 {
						copy(accKey[2:], tc.ToAddress)
						_, _ = kv.Has(accKey[:])
					}
				case core.Transaction_Contract_TriggerSmartContract:
					var sc core.TriggerSmartContract
					if proto.Unmarshal(c.Parameter.Value, &sc) == nil && len(sc.ContractAddress) == 21 {
						copy(accKey[2:], sc.ContractAddress)
						_, _ = kv.Has(accKey[:])
						copy(metaKey[2:], sc.ContractAddress)
						_, _ = kv.Has(metaKey[:])
						copy(codeKey[2:], sc.ContractAddress)
						_, _ = kv.Has(codeKey[:])
						copy(ceKey[3:], sc.ContractAddress)
						_, _ = kv.Has(ceKey[:])
						if usdtReady && bytes.Equal(sc.ContractAddress, mainnetUSDTAddr[:]) && len(owner) == 21 && len(sc.Data) >= 68 {
							sel := sc.Data[:4]
							if sel[0] == 0xa9 && sel[1] == 0x05 && sel[2] == 0x9c && sel[3] == 0xbb {
								// transfer(address to, uint256 value)
								from20 := owner[1:21]
								to20 := sc.Data[4+12 : 4+32]
								prefetchStorageSlot(kv, usdtAddrHash, usdtVersion, evmMappingSlot(from20, 0))
								prefetchStorageSlot(kv, usdtAddrHash, usdtVersion, evmMappingSlot(to20, 0))
								prefetchStorageSlot(kv, usdtAddrHash, usdtVersion, evmMappingSlot(from20, 9))
								prefetchStorageSlot(kv, usdtAddrHash, usdtVersion, evmMappingSlot(to20, 9))
							} else if sel[0] == 0x23 && sel[1] == 0xb8 && sel[2] == 0x72 && sel[3] == 0xdd && len(sc.Data) >= 100 {
								// transferFrom(address from, address to, uint256 value)
								caller20 := owner[1:21]
								from20 := sc.Data[4+12 : 4+32]
								to20 := sc.Data[36+12 : 36+32]
								prefetchStorageSlot(kv, usdtAddrHash, usdtVersion, evmMappingSlot(from20, 0))
								prefetchStorageSlot(kv, usdtAddrHash, usdtVersion, evmMappingSlot(to20, 0))
								prefetchStorageSlot(kv, usdtAddrHash, usdtVersion, evmMappingSlot(from20, 9))
								prefetchStorageSlot(kv, usdtAddrHash, usdtVersion, evmMappingSlot(to20, 9))
								prefetchStorageSlot(kv, usdtAddrHash, usdtVersion, evmMappingSlot(caller20, 9))
								prefetchStorageSlot(kv, usdtAddrHash, usdtVersion, evmNestedMappingSlot(from20, caller20, 1))
							}
						}
					}
				case core.Transaction_Contract_TransferAssetContract:
					var ta core.TransferAssetContract
					if proto.Unmarshal(c.Parameter.Value, &ta) == nil {
						if len(ta.ToAddress) == 21 {
							copy(accKey[2:], ta.ToAddress)
							_, _ = kv.Has(accKey[:])
						}
						if len(ta.AssetName) > 0 && len(ta.AssetName) <= 64 {
							ai2Key := make([]byte, 4+len(ta.AssetName))
							copy(ai2Key[:4], "ai2/")
							copy(ai2Key[4:], ta.AssetName)
							_, _ = kv.Has(ai2Key)
						}
					}
				case core.Transaction_Contract_DelegateResourceContract:
					var dc core.DelegateResourceContract
					if proto.Unmarshal(c.Parameter.Value, &dc) == nil && len(dc.OwnerAddress) == 21 && len(dc.ReceiverAddress) == 21 {
						copy(accKey[2:], dc.ReceiverAddress)
						_, _ = kv.Has(accKey[:])
						copy(drKey[4:25], dc.OwnerAddress)
						copy(drKey[25:46], dc.ReceiverAddress)
						drKey[3] = 0x01
						_, _ = kv.Has(drKey[:])
						if dc.Lock {
							drKey[3] = 0x02
							_, _ = kv.Has(drKey[:])
						}
					}
				case core.Transaction_Contract_UnDelegateResourceContract:
					var uc core.UnDelegateResourceContract
					if proto.Unmarshal(c.Parameter.Value, &uc) == nil && len(uc.OwnerAddress) == 21 && len(uc.ReceiverAddress) == 21 {
						copy(accKey[2:], uc.ReceiverAddress)
						_, _ = kv.Has(accKey[:])
						copy(drKey[4:25], uc.OwnerAddress)
						copy(drKey[25:46], uc.ReceiverAddress)
						drKey[3] = 0x01
						_, _ = kv.Has(drKey[:])
						drKey[3] = 0x02
						_, _ = kv.Has(drKey[:])
					}
				}
			}
		}()
	}
	wg.Wait()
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

// ListWitnesses returns a snapshot of all registered witnesses from current state.
func (m *Manager) ListWitnesses() ([]*core.Witness, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	var all []*core.Witness
	if err := m.state.Witnesses.Each(func(w *core.Witness) error {
		all = append(all, proto.Clone(w).(*core.Witness))
		return nil
	}); err != nil {
		return nil, err
	}
	return all, nil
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
// TRC10 is never provisioned: a signed key alone proves neither issuance nor
// the applicable balance. Any selected TRC10 execution needs its actual inputs.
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
	return m.blockByNumberLocked(number)
}

func (m *Manager) blockByNumberLocked(number int64) (*core.Block, error) {
	current := m.headUnsafe()
	if current == nil {
		return nil, fmt.Errorf("manager: block number %d not retained", number)
	}
	if number == 0 && m.lowestRetained > 0 {
		var zero [block.HashLen]byte
		if m.vmGenesisID != zero && m.historicalBlock != nil {
			gb, err := m.historicalBlock(m.vmGenesisID[:])
			if err != nil {
				return nil, err
			}
			if gb != nil {
				return proto.Clone(gb).(*core.Block), nil
			}
		}
	}
	checkedHistory := false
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
		if b, _, err := m.indexedHistoryUnsafe(current.Num, number); err != nil {
			return nil, err
		} else if b != nil {
			return proto.CloneOf(b), nil
		}
		parent, err := m.historicalQueryParentUnsafe(current, checkedHistory)
		if err != nil {
			return nil, err
		}
		current, checkedHistory = parent, true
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
	if err := actuator.ValidateTransactionSignatures(m.state, tx); err != nil {
		return nil, fmt.Errorf("manager: invalid transaction signature: %w", err)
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

	hdr := head.Block.GetBlockHeader().GetRawData()
	if err := m.preExecuteTransaction(tx, actuator.BlockContext{
		Number:    head.Num + 1,
		Timestamp: hdr.GetTimestamp(),
		Witness:   hdr.GetWitnessAddress(),
		Version:   hdr.GetVersion(),
		Provider:  m.stateProvider,
	}); err != nil {
		return nil, err
	}
	// The dry-run session has already been revoked. Re-lock only after all expensive validation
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

// Run only after submission validation and under the chain lock. The same fee
// debit/ledger checks as block execution run here without publishing state or receipts.
func (m *Manager) preExecuteTransaction(tx *core.Transaction, blk actuator.BlockContext) error {
	_, err := m.simulateTransaction(tx, blk)
	return err
}

// Return the VM observations to the caller, never to the accepted-block sinks.
// The session (including any fee debits) is revoked before they can be inspected.
func (m *Manager) simulateTransaction(tx *core.Transaction, blk actuator.BlockContext) ([]*actuator.Receipt, error) {
	// The pending caller proposes the next block on the locked local head.
	// Do not accept a lookup supplied by a caller or reuse another session's view.
	blk.AncestorID = nil
	if parent := m.headUnsafe(); parent != nil {
		blk.AncestorID = m.vmAncestors(blk.Number, parent.ID)
	}
	// A simulation may reject a known inclusion, but never reserves the ID.
	if m.usesLocalTxIndex() {
		if err := m.requireLocalTxIndex(m.headUnsafe()); err != nil {
			return nil, err
		}
		if err := m.state.RequireUnseenTransaction(actuator.TxID(tx)); err != nil {
			return nil, err
		}
	}
	m.db.BuildSession()
	defer m.db.Revoke()
	var ledger *feeLedger
	if m.feeAccounting {
		var err error
		ledger, err = openFeeLedger(m.state.Properties, m.checkpointAdmission)
		if err != nil {
			return nil, fmt.Errorf("manager: transaction fee ledger: %w", err)
		}
		if _, err := m.applyTransactionFeeFor(tx, ledger, bandwidth.ResultPending); err != nil {
			return nil, fmt.Errorf("manager: transaction %w", err)
		}
	}
	res, err := m.applyWithVMContext(tx, blk)
	if err != nil {
		return nil, fmt.Errorf("manager: transaction validation: %w", err)
	}
	if res.Unhandled > 0 && !m.lenient {
		return nil, fmt.Errorf("manager: transaction contains %d unsupported contract(s)", res.Unhandled)
	}
	for _, vm := range res.Receipts {
		if err := ledger.energy(vm.Energy.EnergyFee); err != nil {
			return nil, fmt.Errorf("manager: transaction energy fee ledger: %w", err)
		}
	}
	return res.Receipts, nil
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
	var header *core.BlockHeaderRaw
	if head := m.headUnsafe(); head != nil {
		header = head.Block.GetBlockHeader().GetRawData()
	}
	return walletAccount(m.state, addr, header)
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
	checkedHistory := false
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
		parent, err := m.historicalQueryParentUnsafe(current, checkedHistory)
		if err != nil {
			return nil, nil, err
		}
		current, checkedHistory = parent, true
	}
	return nil, nil, fmt.Errorf("manager: transaction %x not retained", id)
}

var errInvalidRetainedReceipt = errors.New("manager: invalid retained transaction receipt")

// TransactionInfoByID returns the retained block location and canonical transaction result
// fields. Execution receipts are populated as the durable receipt index grows; this bounded
// implementation still reports the on-chain transaction result embedded in the transaction.
func (m *Manager) TransactionInfoByID(id []byte) (*core.TransactionInfo, error) {
	info, _, err := m.TransactionInfoWithHeaderByID(id)
	return info, err
}

// TransactionInfoWithHeaderByID also returns the raw containing header from
// the same detached lookup, for readers that check location and chain identity.
func (m *Manager) TransactionInfoWithHeaderByID(id []byte) (*core.TransactionInfo, *core.BlockHeaderRaw, error) {
	tx, containing, err := m.TransactionByID(id)
	if err != nil {
		return nil, nil, err
	}
	return retainedReceipt(tx, containing, id)
}

func retainedReceipt(tx *core.Transaction, containing *core.Block, id []byte) (*core.TransactionInfo, *core.BlockHeaderRaw, error) {
	if !matchesRetainedReceiptBlock(tx, containing, id) {
		return nil, nil, errInvalidRetainedReceipt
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
		fee := result.GetFee()
		if fee < 0 {
			return nil, nil, errInvalidRetainedReceipt
		}
		if fee > info.Fee {
			info.Fee = fee
		}
		switch result.GetRet() {
		case core.Transaction_Result_SUCESS:
			// This protobuf default is not execution evidence.
		case core.Transaction_Result_FAILED:
			info.Result = core.TransactionInfo_FAILED
		default:
			return nil, nil, errInvalidRetainedReceipt
		}
		outcome := result.GetContractRet()
		if outcome == core.Transaction_Result_DEFAULT {
			continue
		}
		if _, known := core.Transaction_ResultContractResult_name[int32(outcome)]; !known ||
			outcome == core.Transaction_Result_UNKNOWN {
			return nil, nil, errInvalidRetainedReceipt
		}
		if info.Receipt == nil {
			info.Receipt = &core.ResourceReceipt{Result: outcome}
		} else if info.Receipt.Result != outcome {
			// One projected receipt cannot represent conflicting results.
			return nil, nil, errInvalidRetainedReceipt
		}
		if outcome != core.Transaction_Result_SUCCESS {
			info.Result = core.TransactionInfo_FAILED
		}
	}
	if info.Result == core.TransactionInfo_FAILED && info.GetReceipt().GetResult() == core.Transaction_Result_SUCCESS {
		return nil, nil, errInvalidRetainedReceipt
	}
	return info, head, nil
}

// Bind the projected result to a unique transaction in the same detached
// containing block. This checks only its retained content, not inclusion or
// finality on the network.
func matchesRetainedReceiptBlock(tx *core.Transaction, containing *core.Block, id []byte) bool {
	root := containing.GetBlockHeader().GetRawData().GetTxTrieRoot()
	rows := containing.GetTransactions()
	if len(root) != block.HashLen || len(rows) == 0 || tx.GetRawData() == nil {
		return false
	}
	leaves := make([][]byte, len(rows))
	seen := make(map[[block.HashLen]byte]struct{}, len(rows))
	found := false
	var decoded core.Transaction
	for i, member := range rows {
		if member.GetRawData() == nil {
			return false
		}
		for _, result := range member.GetRet() {
			// Like the API's transaction lookup, don't guess the original
			// ordering of map entries in a decoded transaction.
			if len(result.GetCancelUnfreezeV2Amount()) > 1 {
				return false
			}
		}
		wire, err := proto.Marshal(member)
		if err != nil || proto.Unmarshal(wire, &decoded) != nil || !proto.Equal(member, &decoded) {
			return false
		}
		memberID := [block.HashLen]byte(actuator.TxID(member))
		if _, duplicate := seen[memberID]; duplicate {
			return false
		}
		seen[memberID] = struct{}{}
		if bytes.Equal(memberID[:], id) {
			if !proto.Equal(member, tx) {
				return false
			}
			found = true
		}
		// Use the same full-message leaf and order as block.CalcTxTrieRoot.
		// wire is a verified encoding of the snapshot, not archival bytes.
		leaves[i] = crypto.Sha256(wire)
	}
	return found && bytes.Equal(root, merkle.Root(leaves))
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

// CommitApplied is for callers without a Node journal. Nile checkpoints
// must go through checkpointJournal to preserve the revocable suffix.
func (m *Manager) CommitApplied() error {
	if m.nileLedger {
		return errors.New("manager: Nile state requires a journal checkpoint")
	}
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
	if m.nileLedger {
		return errors.New("manager: Nile state requires a journal checkpoint")
	}
	return m.commitAppliedWithHeadUnsafe(head, extra)
}

func (m *Manager) commitAppliedWithHeadUnsafe(head *core.Block, extra []db.Mutation) error {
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
	if err := m.seedVMRoot(root, nil); err != nil {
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

// restoreCommitted initializes only the fork tree, not any dynamic property.
// The durable ledger already contains the checkpoint's clock and maintenance
// state; seeding either from genesis would change the input to journal replay.
func (m *Manager) restoreCommitted(root *core.Block, blocks []*core.Block) error {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	if err := m.seedVMRoot(root, nil); err != nil {
		return err
	}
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
	m.chainRevision++
	return nil
}

// Older committed ancestors of the starting block may be on disk. The
// import anchor bounds rollback. A verified cold suffix may extend reads.
func (m *Manager) restoreImported(genesisID [block.HashLen]byte, lowest int64, start *core.Block, blocks []*core.Block) error {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	if err := m.seedVMRoot(start, nil); err != nil {
		return err
	}
	m.vmGenesisID = genesisID
	m.importHeight, m.lowestRetained = lowest, lowest
	if len(blocks) == 0 {
		return nil
	}
	return m.restoreCanonicalUnsafe(blocks)
}

// StartAt seeds a mid-chain replay from a trusted snapshot identity. The snapshot block
// header may be synthetic (fixtures often omit the full parent header), but parentID is the
// real on-chain hash and is used to link the first block pushed after the snapshot. This is
// deliberately separate from Start so normal node bootstrap always recomputes its genesis
// id from bytes.
func (m *Manager) StartAt(root *core.Block, id []byte) error {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	if len(id) != block.HashLen {
		return fmt.Errorf("manager: expected %d-byte snapshot ID", block.HashLen)
	}
	if err := m.seedVMRoot(root, id); err != nil {
		return fmt.Errorf("manager: seed khaos snapshot: %w", err)
	}
	if block.Number(root) > 0 {
		m.vmSnapshotID = [block.HashLen]byte(id)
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
	var parentHeight int64
	if head := m.headUnsafe(); head != nil {
		parentHeight = head.Num
	}
	return m.runMaintenanceUnsafe(parentHeight)
}

// processProposalsUnsafe mirrors java-tron ProposalController.processProposals:
// runs at the maintenance boundary before vote tally / witness rotation, evaluates
// expired pending proposals against the current active witness set (count >= len*7/10),
// applies approved parameter changes, and records APPROVED / DISAPPROVED state.
func (m *Manager) processProposalsUnsafe(nextMaintenanceTime int64) error {
	latest, err := m.state.Properties.LatestProposalNum()
	if err != nil || latest <= 0 {
		return err
	}
	active, err := m.scheduledWitnessesUnsafe()
	if err != nil {
		return err
	}
	activeSet := make(map[string]struct{}, len(active))
	for _, addr := range active {
		activeSet[string(addr)] = struct{}{}
	}
	threshold := len(active) * 7 / 10

	for id := latest; id > 0; id-- {
		p, err := m.state.Proposals.Get(id)
		if errors.Is(err, db.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if p.GetState() == core.Proposal_APPROVED || p.GetState() == core.Proposal_DISAPPROVED {
			break
		}
		if p.GetState() == core.Proposal_CANCELED {
			continue
		}
		if p.GetExpirationTime() > nextMaintenanceTime {
			continue
		}
		approvals := 0
		for _, a := range p.GetApprovals() {
			if _, ok := activeSet[string(a)]; ok {
				approvals++
			}
		}
		if len(active) > 0 && approvals >= threshold {
			if err := actuator.ApplyProposalParameters(m.state, p); err != nil {
				return fmt.Errorf("apply proposal %d: %w", id, err)
			}
			p.State = core.Proposal_APPROVED
		} else {
			p.State = core.Proposal_DISAPPROVED
		}
		if err := m.state.Proposals.Put(p); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) scheduledWitnessesUnsafe() ([][]byte, error) {
	raw, err := m.db.Get([]byte(activeScheduleKey))
	if err == nil && len(raw) > 0 && len(raw)%21 == 0 {
		out := make([][]byte, 0, len(raw)/21)
		for i := 0; i < len(raw); i += 21 {
			out = append(out, raw[i:i+21])
		}
		return out, nil
	}
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return nil, err
	}
	opt, _, err := m.state.Properties.GetInt64([]byte("CONSENSUS_LOGIC_OPTIMIZATION"))
	if err != nil {
		return nil, err
	}
	var ranked []*core.Witness
	if err := m.state.Witnesses.Each(func(w *core.Witness) error {
		if w != nil && len(w.GetAddress()) > 0 {
			ranked = append(ranked, w)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	consensus.SortNativeWitnesses(ranked, opt == 1)
	if len(ranked) > consensus.MaxActiveWitnesses {
		ranked = ranked[:consensus.MaxActiveWitnesses]
	}
	out := make([][]byte, len(ranked))
	for i, w := range ranked {
		out[i] = append([]byte(nil), w.GetAddress()...)
	}
	return out, nil
}

func (m *Manager) runMaintenanceUnsafe(parentHeight int64) error {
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
			if m.nileLedger && !errors.Is(err, db.ErrNotFound) {
				return fmt.Errorf("node: read Nile vote candidate: %w", err)
			}
			continue // candidate is not (or no longer) a witness — skip, as java-tron does
		}
		w.VoteCount += delta
		if err := m.state.Witnesses.Put(w); err != nil {
			return err
		}
	}

	if m.nileLedger && m.lowestRetained > 0 && len(deltas) != 0 {
		if err := m.updateNileSchedule(); err != nil {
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
	m.nileStandbyCache = nil
	m.refreshConsensusScheduleUnsafe()
	active, err := m.scheduledWitnessesUnsafe()
	if err != nil {
		return err
	}
	return props.ResetForkVotes(parentHeight, len(active))
}

func (m *Manager) updateForkUnsafe(hdr *core.BlockHeaderRaw) error {
	version := int(hdr.Version)
	if version < 5 || version > tvm.LatestForkVersion {
		return nil
	}
	latest, _, err := m.state.Properties.GetInt64([]byte("VERSION_NUMBER"))
	if err != nil || latest >= int64(version) {
		return err
	}
	active, err := m.scheduledWitnessesUnsafe()
	if err != nil {
		return err
	}
	for slot, addr := range active {
		if bytes.Equal(addr, hdr.WitnessAddress) {
			return m.state.Properties.UpdateForkVotes(hdr.Number, version, slot, len(active))
		}
	}
	return nil
}

// InitGenesis loads the genesis accounts/witnesses into the committed base state and
// seeds KhaosDB with the genesis block as the head. Genesis state is committed directly
// (no revoking session) — it is the base every replayed block builds on.
func (m *Manager) InitGenesis(cfg *genesis.Config) error {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	if cfg == nil || cfg.Number != 0 {
		return errors.New("manager: genesis block zero required")
	}
	if m.db.Depth() != 0 || m.headUnsafe() != nil {
		return errors.New("manager: InitGenesis must run on a fresh database")
	}
	// Resolve the local identity before materializing any allocation. A
	// malformed genesis header must leave a fresh ledger empty for retry.
	gb, err := cfg.Block()
	if err != nil {
		return fmt.Errorf("manager: build genesis block: %w", err)
	}
	if err := m.bindGenesisWitnesses(cfg); err != nil {
		return err
	}
	if err := cfg.Load(m.state); err != nil {
		return fmt.Errorf("manager: load genesis state: %w", err)
	}
	if err := m.seedVMRoot(gb, nil); err != nil {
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
	if m.nileLedger {
		view := managerNileView{m: m}
		snap, err := view.snapshotLocked()
		if err != nil {
			return err
		}
		if block.Number(b) <= max(snap.Solid.Number, m.importHeight) {
			known, ok, err := view.canonicalIDLocked(block.Number(b))
			if err != nil {
				return err
			}
			if !ok || !bytes.Equal(id, known[:]) {
				return fmt.Errorf("node: conflicting Nile block #%d (solid #%d, import #%d)", block.Number(b), snap.Solid.Number, m.importHeight)
			}
			return nil
		}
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
	if err := m.validateChild(m.khaos.Get(block.ParentHash(b)), b); err != nil {
		return err
	}

	_, err = m.khaos.PushWithApply(b, func(node, previous *khaos.KBlock) error {
		if bytes.Equal(node.ParentID, previous.ID) {
			return m.applyCanonicalSuffix(previous.ID, []*khaos.KBlock{node}, 0, false)
		}
		return m.switchFork(node, previous)
	})
	if err != nil {
		return err
	}
	return m.maybeSolidifyUnsafe()
}

func (m *Manager) maybeSolidifyUnsafe() error {
	if m.solidifyRetention <= 0 || len(m.applied) < m.solidifyRetention*2 {
		return nil
	}
	if m.db.Depth() != len(m.applied) {
		return nil
	}
	return m.flushAppliedPrefixUnsafe(len(m.applied) - m.solidifyRetention)
}

// State above solid must remain recoverable, even after orderly shutdown.
func (m *Manager) flushAppliedPrefixUnsafe(flushN int) error {
	if m.nileLedger {
		snap, err := (&managerNileView{m: m}).snapshotLocked()
		if err != nil {
			return err
		}
		flushN = min(flushN, len(m.applied)-int(snap.Head.Number-snap.Solid.Number))
	}
	if flushN <= 0 {
		return nil
	}
	baseRef := m.applied[flushN-1]
	tipRef := m.applied[len(m.applied)-1]

	var baseBlock *core.Block
	if kb := m.khaos.Get(baseRef.id); kb != nil && kb.Block != nil {
		baseBlock = kb.Block
	} else if m.historicalBlock != nil {
		b, err := m.historicalBlock(baseRef.id)
		if err != nil {
			return fmt.Errorf("manager: load solidify head %x: %w", baseRef.id, err)
		}
		baseBlock = b
	}
	if baseBlock == nil {
		return errors.New("manager: missing block at flush boundary")
	}
	encodedHead, err := deterministicProto.Marshal(baseBlock)
	if err != nil {
		return fmt.Errorf("manager: marshal solidify head: %w", err)
	}
	extra := []db.Mutation{
		{Key: chainHeadKey, Value: encodedHead},
	}
	if m.journalSink != nil {
		extra = append(extra, db.Mutation{
			Key:   canonicalJournalKey,
			Value: (journalDecision{base: baseRef.id, tip: tipRef.id}).encode(),
		})
	}
	var prunedAnchorNum int64
	if m.blockRetention > 0 && m.nileLedger && m.importHeight > 0 && m.verifiedCanonicalIDs != nil {
		keep := max(m.blockRetention, config.MinRetainBlocks)
		newAnchorNum := baseRef.num - keep
		if newAnchorNum > m.importHeight {
			lookupID := func(h int64) ([block.HashLen]byte, bool) {
				if id, ok := m.verifiedCanonicalIDs[h]; ok {
					return id, true
				}
				for _, ref := range m.applied[:flushN] {
					if ref.num == h && len(ref.id) == block.HashLen {
						return [block.HashLen]byte(ref.id), true
					}
				}
				return [block.HashLen]byte{}, false
			}
			if newAnchorID, ok := lookupID(newAnchorNum); ok && newAnchorNum > 0 {
				extra = append(extra, db.Mutation{
					Key:   chainImportAnchorKey,
					Value: bytes.Clone(newAnchorID[:]),
				})
				for h := m.importHeight; h < newAnchorNum; h++ {
					if oldID, ok := lookupID(h); ok && oldID != m.vmGenesisID {
						extra = append(extra, db.Mutation{
							Key:    storedBlockKey(oldID[:]),
							Delete: true,
						})
					}
				}
				prunedAnchorNum = newAnchorNum
			}
		}
	}
	if err := m.db.CommitBottomAtomic(flushN, extra); err != nil {
		m.stopNileOnWriteError(err)
		return fmt.Errorf("manager: flush solidified sessions: %w", err)
	}
	if m.verifiedCanonicalIDs != nil {
		for _, ref := range m.applied[:flushN] {
			if len(ref.id) == block.HashLen {
				m.verifiedCanonicalIDs[ref.num] = [block.HashLen]byte(ref.id)
			}
		}
	}
	if prunedAnchorNum > m.importHeight {
		oldImportHeight := m.importHeight
		m.importHeight = prunedAnchorNum
		if m.lowestRetained < prunedAnchorNum {
			m.lowestRetained = prunedAnchorNum
		}
		for h := oldImportHeight; h < prunedAnchorNum; h++ {
			delete(m.verifiedCanonicalIDs, h)
		}
	}
	m.applied = append([]appliedRef(nil), m.applied[flushN:]...)
	if m.nileLedger && m.historicalBlock != nil && m.journalSink != nil {
		m.khaos.DiscardBefore(baseRef.num)
		m.chainRevision++
	}
	return nil
}

func (m *Manager) validateChild(parent *khaos.KBlock, b *core.Block) error {
	// Let Khaos report ErrUnlinked when the parent is not retained.
	if m.consensusRules == nil || parent == nil || parent.Block == nil {
		return nil
	}
	return m.consensusRules.ValidateChild(parent.Block, b, time.Now())
}

// processBlock applies every transaction in a block to state via the actuator registry.
// It runs inside an already-open revoking session opened by the caller.
func (m *Manager) processBlock(b *core.Block) error {
	return m.processBlockTo(b, m.publishBlock)
}

type blockDelivery struct {
	number     int64
	settlement *CheckpointSettlement
	receipts   []*actuator.Receipt
	fees       []bandwidth.Receipt
}

func (m *Manager) publishBlock(out blockDelivery) {
	if out.settlement != nil && m.settlementSink != nil {
		m.settlementSink(out.settlement)
	}
	if m.receiptSink != nil && len(out.receipts) > 0 {
		m.receiptSink(out.number, out.receipts)
	}
	if m.feeSink != nil && len(out.fees) > 0 {
		m.feeSink(out.number, out.fees)
	}
}

func (m *Manager) processBlockTo(b *core.Block, deliver func(blockDelivery)) error {
	// A native Nile import has an ordered parent schedule and witness
	// state. An identity-only genesis cannot certify subsequent solids.
	nileSlots := m.nileLedger && m.lowestRetained > 0
	if m.checkpointAdmission || nileSlots {
		if err := m.checkCheckpointAdmission(b); err != nil {
			return err
		}
	}
	hdr := b.GetBlockHeader().GetRawData()
	blk := actuator.BlockContext{
		Number:     hdr.GetNumber(),
		Timestamp:  hdr.GetTimestamp(),
		Witness:    hdr.GetWitnessAddress(),
		Version:    hdr.GetVersion(),
		Provider:   m.stateProvider,
		AncestorID: m.vmAncestors(hdr.GetNumber(), hdr.GetParentHash()),
	}
	var receipts []*actuator.Receipt
	var feeReceipts []bandwidth.Receipt
	var blockLogs []state.StoredLog
	var ledger *feeLedger
	if m.feeAccounting {
		var err error
		ledger, err = openFeeLedger(m.state.Properties, m.checkpointAdmission)
		if err != nil {
			return fmt.Errorf("manager: block %d fee ledger: %w", blk.Number, err)
		}
	}
	// Native checkpoints use their own observed trans rows and recent ring.
	// The local path can use point lookups only with contiguous coverage.
	localIndex := m.usesLocalTxIndex()
	var localExpiry localBlockExpiration
	if localIndex {
		parent := m.khaos.Get(block.ParentHash(b))
		if err := m.requireLocalTxIndex(parent); err != nil {
			return fmt.Errorf("block %d: %w", blk.Number, err)
		}
		if blk.Number != parent.Num+1 {
			return fmt.Errorf("block %d: local transaction index gap after %d", blk.Number, parent.Num)
		}
		if len(b.GetTransactions()) != 0 {
			var err error
			localExpiry, err = m.localBlockExpirationAt(parent)
			if err != nil {
				return fmt.Errorf("block %d tx 0: local inclusion window: %w", blk.Number, err)
			}
		}
	}
	var indexedIDs [][]byte
	var inclusion block.InclusionPolicy
	// Native validBlock bypasses the schedule only for the first child of genesis.
	checkSchedule := hdr.Number > 1
	if (m.checkpointAdmission || nileSlots) && (checkSchedule || len(b.GetTransactions()) != 0) {
		var err error
		inclusion, err = m.checkpointInclusionPolicy(checkSchedule)
		if err != nil {
			return fmt.Errorf("block %d inclusion policy: %w", blk.Number, err)
		}
		if checkSchedule {
			if err := m.checkNativeSchedule(hdr, inclusion); err != nil {
				if nileSlots && m.nileWarnVMMismatch && m.reconcileNilePreFixScheduleSlot(hdr, inclusion) {
					slog.Warn("nile: reconciled pre-fix witness schedule slot (continuing)", "block", hdr.Number, "witness", fmt.Sprintf("%x", hdr.WitnessAddress), "err", err)
				} else {
					return fmt.Errorf("block %d: %w", blk.Number, err)
				}
			}
		}
	}
	var history *CheckpointHistoryWrite
	var permissions *actuator.BlockPermissions
	if nileSlots && len(b.Transactions) >= 8 {
		m.prefetchBlockState(b.Transactions)
	}
	if m.checkpointAdmission || nileSlots {
		var err error
		// A received block is prevalidated against the parent, before
		// the history overwrite, transaction index checks or any fee debit.
		if nileSlots {
			permissions, err = actuator.CheckNileBlockPermissions(m.state, b.Transactions)
		} else {
			permissions, err = actuator.CheckBlockPermissions(m.state, b.Transactions)
		}
		if err != nil {
			return fmt.Errorf("block %d: %w", blk.Number, err)
		}
	}
	if m.checkpointAdmission {
		var err error
		history, err = m.writeCheckpointHistory(hdr)
		if err != nil {
			return fmt.Errorf("block %d TIP-2935: %w", hdr.Number, err)
		}
	}
	for i, tx := range b.GetTransactions() {
		if m.replayFilter != nil && !m.replayFilter(tx) {
			continue
		}
		if m.checkpointTx != nil {
			*m.checkpointTx = i
		}
		if m.lenient {
			if err := m.provisionReplay(tx); err != nil {
				return fmt.Errorf("manager: block %d tx %d provision: %w", block.Number(b), i, err)
			}
		}
		var indexedID []byte
		if m.checkpointAdmission || nileSlots {
			if err := inclusion.CheckCounts(tx); err != nil {
				return fmt.Errorf("block %d tx %d: %w", blk.Number, i, err)
			}
			if err := block.CheckTAPOS(tx.GetRawData(), m.state.RecentBlock); err != nil {
				return fmt.Errorf("block %d tx %d: %w", blk.Number, i, err)
			}
			if err := inclusion.CheckCommon(tx); err != nil {
				return fmt.Errorf("block %d tx %d: %w", blk.Number, i, err)
			}
		} else if localIndex {
			if err := localExpiry.check(tx); err != nil {
				return fmt.Errorf("block %d tx %d: %w", blk.Number, i, err)
			}
		}
		if m.checkpointAdmission || localIndex {
			indexedID = actuator.TxID(tx)
			if err := m.state.RequireUnseenTransaction(indexedID); err != nil {
				return fmt.Errorf("block %d tx %d: %w", blk.Number, i, err)
			}
		}
		if m.feeAccounting {
			// Bandwidth and transaction surcharges precede VM admission. The
			// block session rolls back the debit on any later rejection.
			charge, err := m.applyTransactionFee(tx, ledger)
			if err != nil {
				if nileSlots && m.nileWarnVMMismatch && m.reconcileNilePreFixMissingAccount(tx, err) {
					slog.Warn("nile: reconciled pre-fix missing account (continuing)", "block", blk.Number, "tx", i, "err", err)
					charge, err = m.applyTransactionFee(tx, ledger)
				}
				if err != nil {
					return fmt.Errorf("manager: block %d tx %d %w", blk.Number, i, err)
				}
			}
			if charge != nil {
				feeReceipts = append(feeReceipts, *charge)
			}
		}
		res, err := m.applyWithVMContext(tx, blk)
		if err != nil {
			if nileSlots && m.nileWarnVMMismatch && isNileWithdrawZeroRewardDrift(tx, err) {
				slog.Warn("nile: withdraw balance zero-reward drift (continuing)", "block", blk.Number, "tx", i, "err", err)
				res = actuator.ApplyResult{}
			} else if nileSlots && m.nileWarnVMMismatch && m.reconcileNilePreFixBalanceDrift(tx, err) {
				slog.Warn("nile: reconciled pre-fix balance drift (continuing)", "block", blk.Number, "tx", i, "err", err)
				res, err = m.applyWithVMContext(tx, blk)
				if err != nil {
					return fmt.Errorf("manager: block %d tx %d: %w", block.Number(b), i, err)
				}
			} else {
				return fmt.Errorf("manager: block %d tx %d: %w", block.Number(b), i, err)
			}
		}
		if res.Unhandled > 0 && !m.lenient {
			return fmt.Errorf("manager: block %d tx %d contains %d unsupported contract(s)",
				block.Number(b), i, res.Unhandled)
		}
		if nileSlots {
			if err := checkNileVMResult(tx, res.Receipts); err != nil {
				if m.nileWarnVMMismatch {
					slog.Warn("nile: vm result mismatch (continuing)", "block", blk.Number, "tx", i, "err", err)
				} else {
					return fmt.Errorf("manager: block %d tx %d (%x): %w", blk.Number, i, indexedID, err)
				}
			}
		}
		for _, vm := range res.Receipts {
			if err := ledger.energy(vm.Energy.EnergyFee); err != nil {
				return fmt.Errorf("manager: block %d tx %d energy fee ledger: %w", blk.Number, i, err)
			}
		}
		if indexedID != nil {
			// Native processTransaction posts even an included OUT_OF_ENERGY
			// receipt. An actual rejection above, or a later block failure, does not commit it.
			if err := m.state.IndexTransaction(blk.Number, indexedID); err != nil {
				return fmt.Errorf("block %d tx %d index %x: %w", blk.Number, i, indexedID, err)
			}
			if m.checkpointAdmission || nileSlots {
				indexedIDs = append(indexedIDs, indexedID)
			}
		}
		receipts = append(receipts, res.Receipts...)
		if !m.checkpointAdmission && len(res.Receipts) > 0 {
			txID := indexedID
			if txID == nil {
				txID = actuator.TxID(tx)
			}
			blockLogs = collectStoredBlockLogs(uint32(i), txID, res.Receipts, blockLogs)
		}
	}
	if !m.checkpointAdmission && len(blockLogs) > 0 && m.state.BlockLogs != nil {
		if err := m.state.BlockLogs.Put(blk.Number, blockLogs); err != nil {
			return fmt.Errorf("manager: block %d save logs: %w", blk.Number, err)
		}
	}
	if m.checkpointTx != nil {
		*m.checkpointTx = -1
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
	} else if nileSlots {
		if _, hasStandby, err := m.state.Properties.GetInt64([]byte("WITNESS_127_PAY_PER_BLOCK")); err != nil {
			return fmt.Errorf("manager: block %d standby-pay property: %w", hdr.Number, err)
		} else if hasStandby {
			cycle, err := m.state.Properties.CurrentCycleNumber()
			if err != nil {
				return fmt.Errorf("manager: block %d current-cycle: %w", hdr.Number, err)
			}
			if m.nileStandbyCache == nil || m.nileStandbyCache.Cycle != cycle || m.nileStandbyCache.Optimized != inclusion.Optimized {
				cached, err := actuator.ComputeStandbyRanking(m.state, cycle, inclusion.Optimized)
				if err != nil {
					return fmt.Errorf("manager: block %d standby-ranking: %w", hdr.Number, err)
				}
				m.nileStandbyCache = cached
			}
			if _, err := actuator.SettleCheckpointRewardsWithRanking(m.state, hdr.WitnessAddress, m.nileStandbyCache); err != nil {
				return fmt.Errorf("manager: block %d nile-rewards: %w", hdr.Number, err)
			}
		} else {
			pay, err := m.state.Properties.WitnessPayPerBlock()
			if err != nil {
				return fmt.Errorf("manager: block %d witness-pay: %w", hdr.Number, err)
			}
			if err = actuator.PayBlockReward(m.state, hdr.WitnessAddress, pay); err != nil {
				return fmt.Errorf("manager: block %d block-reward: %w", hdr.Number, err)
			}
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
	if nileSlots {
		raw, err := m.db.Get([]byte(activeScheduleKey))
		if err != nil {
			return err
		}
		if _, err := consensus.RecordCheckpointSlots(m.state, raw, hdr, inclusion.ParentMS, inclusion.Optimized, inclusion.AfterMaintenance); err != nil {
			return fmt.Errorf("manager: Nile block %d slot statistics: %w", hdr.Number, err)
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
		if err := m.processProposalsUnsafe(next); err != nil {
			return fmt.Errorf("manager: block %d proposals: %w", block.Number(b), err)
		}
		if err := m.runMaintenanceUnsafe(hdr.Number - 1); err != nil {
			return fmt.Errorf("manager: block %d maintenance: %w", block.Number(b), err)
		}
		if err := m.state.Properties.UpdateNextMaintenanceTime(hdr.GetTimestamp()); err != nil {
			return fmt.Errorf("manager: block %d update-maintenance: %w", block.Number(b), err)
		}
	}

	if m.checkpointAdmission || localIndex {
		// Native MaintenanceManager.applyBlock publishes the flag for the NEXT
		// block, including normal slots (zero). Local execution needs this
		// parent evidence too, even if optimization was off in this block.
		var flag int64
		if maintenanceDue {
			flag = 1
		}
		if err := m.state.Properties.PutInt64([]byte("state_flag"), flag); err != nil {
			return err
		}
	}
	if settlement != nil || nileSlots {
		raw, err := m.db.Get([]byte(activeScheduleKey))
		if err != nil {
			return err
		}
		solid, err := consensus.AdvanceCheckpointSolid(m.state, raw, hdr.Number)
		if err != nil {
			return fmt.Errorf("manager: block %d solid height: %w", hdr.Number, err)
		}
		if settlement != nil {
			settlement.Stats.SolidHeight = solid
		}
	}
	if m.checkpointAdmission || nileSlots {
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
	if err := m.updateForkUnsafe(hdr); err != nil {
		return fmt.Errorf("manager: block %d fork votes: %w", hdr.Number, err)
	}
	if localIndex {
		id, err := block.ID(b)
		if err != nil {
			return err
		}
		if err := m.db.Put([]byte(localTxIndexTip), id); err != nil {
			return fmt.Errorf("block %d transaction index coverage: %w", blk.Number, err)
		}
	}
	if settlement != nil {
		settlement.HashHistory = history
		settlement.Permissions = permissions
	}
	deliver(blockDelivery{number: blk.Number, settlement: settlement, receipts: receipts, fees: feeReceipts})
	return nil
}

type transactionFeePlan struct {
	txID         []byte
	owner        []byte
	charge       bandwidth.Charge
	accountFee   int64
	contractFee  int64
	multiSignFee int64
	memoFee      int64
	now          int64
	params       bandwidth.Params

	assetCharge *bandwidth.AssetCharge
	creates     bool // classification is independent of the system creation surcharge
}

func (m *Manager) planTransactionFee(tx *core.Transaction, resultContext bandwidth.ResultContext) (*transactionFeePlan, error) {
	hasMemo := len(tx.GetRawData().GetData()) > 0
	if hasMemo && len(tx.GetRawData().GetContract()) != 1 {
		return nil, errors.New("memo fee requires exactly one contract")
	}
	// Reject malformed native endpoints before treating their bytes as
	// checkpoint keys or deciding between activation and sponsorship.
	target, err := actuator.NativeTransferTarget(tx)
	if err != nil {
		return nil, err
	}
	owner, err := actuator.TransactionOwner(tx)
	if err != nil {
		return nil, err
	}
	if len(owner) == 0 {
		// Unregistered contracts are intentionally fee-invisible in lenient replay mode;
		// strict Apply will reject them before a block can become canonical.
		return nil, nil
	}
	billingTx, err := bandwidth.ResultBudgetView(tx, resultContext)
	if err != nil {
		return nil, err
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
	size, err := bandwidth.BillableSize(billingTx, enabled == 1)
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
	// AccountCreate always takes the activation fee branch. The actuator
	// separately validates the target, including whether it already exists.
	creates := tx.GetRawData().GetContract()[0].GetType() == core.Transaction_Contract_AccountCreateContract
	if target != nil {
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
		if err := m.checkActivationTxSize(tx, resultContext); err != nil {
			return nil, err
		}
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
	if isAccountPermissionUpdate(tx) {
		plan.contractFee, err = m.state.Properties.UpdateAccountPermissionFee()
		if err != nil {
			return nil, err
		}
	}
	signatures := len(tx.GetSignature())
	if m.allowNilePQ() && m.lowestRetained > 0 {
		pq, _, err := block.WalkNilePQ(tx, nil)
		if err != nil {
			return nil, err
		}
		signatures += pq
	}
	if signatures > 1 {
		plan.multiSignFee, err = m.state.Properties.MultiSignFee()
		if err != nil {
			return nil, err
		}
	}
	if hasMemo {
		plan.memoFee, err = m.state.Properties.MemoFee(m.checkpointAdmission)
		if err != nil {
			return nil, err
		}
	}
	return plan, nil
}

func (m *Manager) checkActivationTxSize(tx *core.Transaction, resultContext bandwidth.ResultContext) error {
	props := m.state.Properties
	if resultContext == bandwidth.ResultInBlock {
		// Pending execution always checks the bound. Historical blocks
		// without optimization must not read or apply the limit at all.
		opt, present, err := props.GetInt64([]byte("CONSENSUS_LOGIC_OPTIMIZATION"))
		if err != nil {
			return err
		}
		if m.checkpointAdmission {
			if !present {
				return errors.New("checkpoint: missing CONSENSUS_LOGIC_OPTIMIZATION")
			}
			if opt != 0 && opt != 1 {
				return fmt.Errorf("invalid CONSENSUS_LOGIC_OPTIMIZATION %d", opt)
			}
		}
		if opt != 1 {
			return nil
		}
	}
	limit, err := props.MaxCreateAccountTxSize(m.checkpointAdmission)
	if err != nil {
		return err
	}
	n := bandwidth.ActivationTransactionSize(tx)
	if n > limit && !m.checkpointAdmission && len(tx.ProtoReflect().GetUnknown()) > 0 {
		fnDsa, _, err1 := props.GetInt64([]byte("ALLOW_FN_DSA_512"))
		mlDsa, _, err2 := props.GetInt64([]byte("ALLOW_ML_DSA_44"))
		if err1 == nil && err2 == nil && (fnDsa == 1 || mlDsa == 1) {
			n = bandwidth.ActivationTransactionSizeDiscountingPQ(tx)
		}
	}
	if n > limit {
		return fmt.Errorf("new account transaction size %d exceeds MAX_CREATE_ACCOUNT_TX_SIZE %d", n, limit)
	}
	return nil
}

func (m *Manager) applyTransactionFee(tx *core.Transaction, ledger *feeLedger) (*bandwidth.Receipt, error) {
	// Native checkpoint admission already performed the optimized count
	// check before TAPOS/Common. Apply the same count rule in the ordinary
	// fee-enabled Manager when that parent switch is configured.
	if !m.checkpointAdmission && len(tx.GetRet()) > 1 {
		opt, _, err := m.state.Properties.GetInt64([]byte("CONSENSUS_LOGIC_OPTIMIZATION"))
		if err != nil {
			return nil, fmt.Errorf("fee plan: %w", err)
		}
		if opt == 1 {
			if err := (block.InclusionPolicy{Optimized: true}).CheckCounts(tx); err != nil {
				return nil, fmt.Errorf("fee plan: %w", err)
			}
		}
	}
	return m.applyTransactionFeeFor(tx, ledger, bandwidth.ResultInBlock)
}

func (m *Manager) applyTransactionFeeFor(tx *core.Transaction, ledger *feeLedger, resultContext bandwidth.ResultContext) (*bandwidth.Receipt, error) {
	plan, err := m.planTransactionFee(tx, resultContext)
	if err != nil {
		return nil, fmt.Errorf("fee plan: %w", err)
	}
	if plan == nil {
		return nil, nil
	}
	if plan.memoFee > 0 && ledger == nil {
		return nil, errors.New("unsupported memo fee disposition: requires optimized burn and no fee pool")
	}
	charge, err := m.chargeTransactionFee(plan)
	if err != nil {
		return nil, fmt.Errorf("fee charge: %w", err)
	}
	if err := ledger.wire(charge, plan.creates); err != nil {
		return nil, fmt.Errorf("wire fee ledger: %w", err)
	}
	return &charge, nil
}

func (m *Manager) chargeTransactionFee(plan *transactionFeePlan) (bandwidth.Receipt, error) {
	acct, err := m.feeAccount(plan)
	if err != nil {
		return bandwidth.Receipt{}, fmt.Errorf("fee payer %x: %w", plan.owner, err)
	}
	// For a supported single contract, native ordering is bandwidth, multisig,
	// then memo, before the actuator. A sponsored bandwidth plan changes only
	// the net payer, not the owner paying transaction surcharges.
	components := [...]struct {
		name string
		sun  int64
	}{
		{"bandwidth", plan.charge.NetFee}, {"multi-sign", plan.multiSignFee}, {"memo", plan.memoFee},
		{"account creation", plan.accountFee}, {"contract", plan.contractFee},
	}
	fee, remaining := int64(0), acct.GetBalance()
	for _, c := range components {
		next, ok := addNonnegativeFee(fee, c.sun)
		if !ok {
			return bandwidth.Receipt{}, fmt.Errorf("fee payer %x invalid %s fee sum: %d + %d", plan.owner, c.name, fee, c.sun)
		}
		if c.sun != 0 && remaining < c.sun {
			return bandwidth.Receipt{}, fmt.Errorf("fee payer %x balance %d < %s fee %d", plan.owner, remaining, c.name, c.sun)
		}
		fee, remaining = next, remaining-c.sun
	}
	if remaining < 0 {
		return bandwidth.Receipt{}, fmt.Errorf("fee payer %x negative balance %d", plan.owner, remaining)
	}
	acct.Balance = remaining
	if err := m.applyBandwidthPlan(plan, acct); err != nil {
		return bandwidth.Receipt{}, err
	}
	if err := m.state.Accounts.Put(acct); err != nil {
		return bandwidth.Receipt{}, err
	}
	netPayer := plan.owner
	if a := plan.assetCharge; a != nil && a.Issuer != nil {
		netPayer = a.Issuer.Address
	}
	return bandwidth.Receipt{
		TxID:               append([]byte(nil), plan.txID...),
		Owner:              append([]byte(nil), plan.owner...),
		NetPayer:           bytes.Clone(netPayer),
		Size:               plan.charge.Size,
		FreeNetUsage:       plan.charge.FreeNetUsed,
		NetUsage:           plan.charge.NetUsed,
		NetFee:             plan.charge.NetFee,
		AccountCreationFee: plan.accountFee,
		ContractFee:        plan.contractFee,
		MultiSignFee:       plan.multiSignFee,
		MemoFee:            plan.memoFee,
		Fee:                fee,
	}, nil
}

func isAccountPermissionUpdate(tx *core.Transaction) bool {
	if tx == nil || tx.GetRawData() == nil || len(tx.GetRawData().GetContract()) == 0 {
		return false
	}
	return tx.GetRawData().GetContract()[0].GetType() == core.Transaction_Contract_AccountPermissionUpdateContract
}

// provisionReplay tops up Transfer/FreezeBalance owners to cover their transfer/freeze
// amount when the Manager runs in replay-provisioning mode (see EnableReplayProvisioning).
// Writes land in the current open session, so they revoke cleanly with the block.
// (UnfreezeBalance cannot be provisioned: it carries no amount and needs a pre-existing
// expired frozen entry — historical mid-span unfreezes would need real prior state.)
func (m *Manager) provisionReplay(tx *core.Transaction) error {
	if _, err := actuator.NativeTransferTarget(tx); err != nil {
		return err
	}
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
	m.nileStandbyCache = nil
	newBr, oldBr, err := m.khaos.GetBranch(newHead.ID, oldHead.ID)
	if err != nil {
		return fmt.Errorf("manager: switchFork branch: %w", err)
	}

	if m.nileLedger {
		solid, err := m.state.Properties.RequireInt64(nileSolidProperty)
		if err != nil {
			return err
		}
		if oldHead.Num-int64(len(oldBr)) < solid {
			return fmt.Errorf("manager: fork would replace solid Nile block #%d", solid)
		}
	}

	// Only open canonical overlays can be switched. A retained block below
	// the committed boundary is not by itself a reversible parent state.
	base := len(m.applied) - len(oldBr)
	if base < 0 || len(m.applied) != m.db.Depth() {
		return errors.New("manager: switchFork outside revocable state")
	}
	for i, node := range oldBr {
		if !bytes.Equal(m.applied[len(m.applied)-1-i].id, node.ID) {
			return errors.New("manager: switchFork canonical session mismatch")
		}
	}

	branch := make([]*khaos.KBlock, len(newBr))
	for i := range newBr {
		branch[len(newBr)-1-i] = newBr[i]
	}
	return m.applyCanonicalSuffix(oldHead.ID, branch, len(oldBr), false)
}

// Apply the full suffix inside the revocation boundary. Neither a failed
// second block nor a failed journal batch can leave a partial promotion.
// During recovery the durable decision already exists; never write it again.
func (m *Manager) applyCanonicalSuffix(previousID []byte, branch []*khaos.KBlock, drop int, recovering bool) error {
	var deliveries []blockDelivery
	buffer := func(out blockDelivery) {
		if m.settlementSink != nil || m.receiptSink != nil || m.feeSink != nil {
			deliveries = append(deliveries, out)
		}
	}
	var previousSchedule [][]byte
	if m.consensusRules != nil {
		previousSchedule = m.consensusRules.Witnesses
	}
	previousRanking := m.nileStandbyCache
	var oldSolid int64
	if m.nileLedger && drop > 0 {
		var err error
		oldSolid, err = m.state.Properties.RequireInt64(nileSolidProperty)
		if err != nil {
			return err
		}
	}
	err := m.db.ReplaceSessions(drop, func() error {
		for _, node := range branch {
			if recovering {
				if err := m.validateChild(node.Parent, node.Block); err != nil {
					return fmt.Errorf("manager: recover block %d %x: %w", node.Num, node.ID, err)
				}
			}
			m.db.BuildSession()
			if err := m.processBlockTo(node.Block, buffer); err != nil {
				if recovering {
					return fmt.Errorf("manager: recover block %d %x: %w", node.Num, node.ID, err)
				}
				if drop > 0 {
					return fmt.Errorf("manager: switchFork apply %x: %w", node.ID, err)
				}
				return err
			}
		}
		if oldSolid > 0 {
			solid, err := m.state.Properties.RequireInt64(nileSolidProperty)
			if err != nil || solid < oldSolid {
				return fmt.Errorf("manager: Nile reorg lost proof of solid #%d", oldSolid)
			}
		}
		if !recovering && m.journalSink != nil {
			accepted := make([]*core.Block, len(branch))
			for i, node := range branch {
				accepted[i] = node.Block
			}
			if err := m.journalSink(previousID, accepted); err != nil {
				m.stopNileOnWriteError(err)
				return fmt.Errorf("manager: accept block %x in journal: %w", branch[len(branch)-1].ID, err)
			}
		}
		return nil
	})
	if err != nil {
		// ReplaceSessions rolled back the ledger. A rejected branch can
		// have the same cycle number but a different maintenance tally.
		m.nileStandbyCache = previousRanking
		if m.consensusRules != nil {
			m.consensusRules.Witnesses = previousSchedule
		}
		return err
	}
	m.applied = m.applied[:len(m.applied)-drop]
	for _, node := range branch {
		m.applied = append(m.applied, appliedRef{id: node.ID, num: node.Num})
		m.removePending(node.Block.GetTransactions())
	}
	m.chainRevision++
	for _, out := range deliveries {
		m.publishBlock(out)
	}
	return nil
}

func isNileWithdrawZeroRewardDrift(tx *core.Transaction, err error) bool {
	if tx == nil || err == nil {
		return false
	}
	if !strings.Contains(err.Error(), "witnessAccount does not have any reward") {
		return false
	}
	contracts := tx.GetRawData().GetContract()
	if len(contracts) != 1 || contracts[0].GetType() != core.Transaction_Contract_WithdrawBalanceContract {
		return false
	}
	rets := tx.GetRet()
	return len(rets) > 0 && rets[0].GetContractRet() == core.Transaction_Result_SUCCESS
}

// reconcileNilePreFixMissingAccount handles a tx whose on-chain receipt is
// SUCCESS but fails fee billing locally because either its Transfer/TransferAsset
// target or its 0-TRX fee payer was created by a pre-fix zero-balance TVM
// SELFDESTRUCT in an already-solidified block (e.g. Mainnet #89198777 -> #89198873).
// It materializes only an empty Normal account (0 TRX, 0 stake) so normal
// bandwidth billing proceeds against exact on-chain state.
func (m *Manager) reconcileNilePreFixMissingAccount(tx *core.Transaction, err error) bool {
	if tx == nil || err == nil {
		return false
	}
	rets := tx.GetRet()
	if len(rets) == 0 {
		return false
	}
	ret := rets[0].GetContractRet()
	contracts := tx.GetRawData().GetContract()
	isVM := len(contracts) == 1 && (contracts[0].GetType() == core.Transaction_Contract_TriggerSmartContract ||
		contracts[0].GetType() == core.Transaction_Contract_CreateSmartContract)
	if isVM {
		if ret == core.Transaction_Result_DEFAULT || ret == core.Transaction_Result_UNKNOWN {
			return false
		}
	} else if ret != core.Transaction_Result_SUCCESS {
		return false
	}
	if errors.Is(err, db.ErrNotFound) {
		owner, oErr := actuator.TransactionOwner(tx)
		if oErr != nil || len(owner) != 21 {
			return false
		}
		has, hErr := m.state.Accounts.Has(owner)
		if hErr != nil || has {
			return false
		}
		return m.state.Accounts.Put(actuator.NewVMNormalAccount(m.state, owner)) == nil
	}
	msg := err.Error()
	if strings.Contains(msg, "negative balance") {
		owner, oErr := actuator.TransactionOwner(tx)
		if oErr != nil || len(owner) != 21 {
			return false
		}
		acct, gErr := m.state.Accounts.Get(owner)
		if gErr != nil || acct.GetBalance() >= 0 {
			return false
		}
		acct.Balance = 0
		return m.state.Accounts.Put(acct) == nil
	}
	if !strings.Contains(msg, "account creation fee") &&
		!strings.Contains(msg, "bandwidth fee") &&
		!strings.Contains(msg, "multi-sign fee") &&
		!strings.Contains(msg, "memo fee") &&
		!strings.Contains(msg, "contract fee") &&
		!strings.Contains(msg, "MAX_CREATE_ACCOUNT_TX_SIZE") {
		return false
	}
	plan, pErr := m.planTransactionFee(tx, bandwidth.ResultInBlock)
	if pErr != nil || plan == nil {
		// MAX_CREATE_ACCOUNT_TX_SIZE fails in planTransactionFee before chargeTransactionFee.
		if strings.Contains(msg, "MAX_CREATE_ACCOUNT_TX_SIZE") {
			if target, tErr := actuator.NativeTransferTarget(tx); tErr == nil && len(target) == 21 {
				if has, hErr := m.state.Accounts.Has(target); hErr == nil && !has {
					return m.state.Accounts.Put(actuator.NewVMNormalAccount(m.state, target)) == nil
				}
			}
		}
		return false
	}
	// Only materialize a missing transfer target when the error specifically points
	// to an unexpected account creation (zero bandwidth fee + account creation fee
	// shortfall, as with pre-fix 0-TRX SELFDESTRUCT targets). When bandwidth fee
	// itself fails, the target may genuinely be new on chain and it is the fee payer
	// whose balance drifted — top up the exact fee plan instead of pre-creating target.
	reconciled := false
	if strings.Contains(msg, "account creation fee") && plan.charge.NetFee == 0 {
		if target, tErr := actuator.NativeTransferTarget(tx); tErr == nil && len(target) == 21 {
			if has, hErr := m.state.Accounts.Has(target); hErr == nil && !has {
				if m.state.Accounts.Put(actuator.NewVMNormalAccount(m.state, target)) != nil {
					return false
				}
				reconciled = true
				plan, pErr = m.planTransactionFee(tx, bandwidth.ResultInBlock)
				if pErr != nil || plan == nil {
					return reconciled
				}
			}
		}
	}
	need := plan.charge.NetFee + plan.multiSignFee + plan.memoFee + plan.accountFee + plan.contractFee
	if need <= 0 {
		return reconciled
	}
	acct, gErr := m.feeAccount(plan)
	if gErr != nil || acct.GetBalance() >= need {
		return reconciled
	}
	acct.Balance = need
	return m.state.Accounts.Put(acct) == nil
}

// reconcileNilePreFixBalanceDrift reconciles small account balance shortfalls
// caused by pre-fix standby reward cycles on an upgraded mid-sync Nile DB
// (only active when --nile-warn-vm-mismatch is set). Native contracts require
// an on-chain SUCCESS receipt; VM contracts (Trigger/Create) check callValue
// before entering TVM, so any included VM receipt (SUCCESS/REVERT/OUT_OF_ENERGY)
// proves owner.Balance >= callValue on chain.
func (m *Manager) reconcileNilePreFixBalanceDrift(tx *core.Transaction, err error) bool {
	if tx == nil || err == nil || errors.Is(err, actuator.ErrTransferPostState) {
		return false
	}
	rets := tx.GetRet()
	if len(rets) == 0 {
		return false
	}
	ret := rets[0].GetContractRet()
	contracts := tx.GetRawData().GetContract()
	if len(contracts) != 1 {
		return false
	}
	ctype := contracts[0].GetType()
	switch ctype {
	case core.Transaction_Contract_TriggerSmartContract, core.Transaction_Contract_CreateSmartContract:
		if ret == core.Transaction_Result_DEFAULT || ret == core.Transaction_Result_UNKNOWN {
			return false
		}
	default:
		if ret != core.Transaction_Result_SUCCESS {
			return false
		}
	}
	msg := err.Error()
	switch ctype {
	case core.Transaction_Contract_FreezeBalanceV2Contract:
		if !strings.Contains(msg, "frozenBalance must be less than or equal to accountBalance") {
			return false
		}
		var c core.FreezeBalanceV2Contract
		if contracts[0].GetParameter().UnmarshalTo(&c) != nil || c.GetFrozenBalance() <= 0 {
			return false
		}
		acct, gerr := m.state.Accounts.Get(c.GetOwnerAddress())
		if gerr != nil || acct.GetBalance() >= c.GetFrozenBalance() {
			return false
		}
		acct.Balance = c.GetFrozenBalance()
		return m.state.Accounts.Put(acct) == nil
	case core.Transaction_Contract_TransferContract:
		if !errors.Is(err, actuator.ErrInsufficientBalance) {
			return false
		}
		var c core.TransferContract
		if contracts[0].GetParameter().UnmarshalTo(&c) != nil || c.GetAmount() <= 0 {
			return false
		}
		acct, gerr := m.state.Accounts.Get(c.GetOwnerAddress())
		if gerr != nil || acct.GetBalance() >= c.GetAmount() {
			return false
		}
		acct.Balance = c.GetAmount()
		return m.state.Accounts.Put(acct) == nil
	case core.Transaction_Contract_TransferAssetContract:
		// Reconcile TRC10 balances missing from pre-fix solidified blocks where
		// a TVM CALLTOKEN (0xd0) airdrop ran before CALLTOKEN was implemented
		// (e.g. Mainnet #89216124 tx 23 -> #89216248 tx 37).
		if !strings.Contains(msg, "insufficient asset") {
			return false
		}
		var c core.TransferAssetContract
		if contracts[0].GetParameter().UnmarshalTo(&c) != nil || c.GetAmount() <= 0 || len(c.GetAssetName()) == 0 {
			return false
		}
		issue, byID, ierr := m.state.TransferIssue(c.GetAssetName())
		if ierr != nil {
			return false
		}
		acct, gerr := m.state.Accounts.Get(c.GetOwnerAddress())
		if gerr != nil {
			return false
		}
		var cur int64
		if byID {
			cur = acct.AssetV2[issue.Id]
		} else {
			cur = acct.Asset[string(issue.Name)]
		}
		if cur >= c.GetAmount() {
			return false
		}
		if !byID {
			if acct.Asset == nil {
				acct.Asset = make(map[string]int64)
			}
			acct.Asset[string(issue.Name)] = c.GetAmount()
		}
		if acct.AssetV2 == nil {
			acct.AssetV2 = make(map[string]int64)
		}
		acct.AssetV2[issue.Id] = c.GetAmount()
		return m.state.Accounts.Put(acct) == nil
	case core.Transaction_Contract_TriggerSmartContract:
		var c core.TriggerSmartContract
		if contracts[0].GetParameter().UnmarshalTo(&c) != nil {
			return false
		}
		if errors.Is(err, actuator.ErrInsufficientBalance) {
			if c.GetCallValue() <= 0 {
				return false
			}
			acct, gerr := m.state.Accounts.Get(c.GetOwnerAddress())
			if gerr != nil || acct.GetBalance() >= c.GetCallValue() {
				return false
			}
			acct.Balance = c.GetCallValue()
			return m.state.Accounts.Put(acct) == nil
		}
		if strings.Contains(msg, "insufficient asset") && c.GetCallTokenValue() > 0 && c.GetTokenId() > 1_000_000 {
			acct, gerr := m.state.Accounts.Get(c.GetOwnerAddress())
			if gerr != nil {
				return false
			}
			idStr := strconv.FormatInt(c.GetTokenId(), 10)
			if acct.AssetV2[idStr] >= c.GetCallTokenValue() {
				return false
			}
			if acct.AssetV2 == nil {
				acct.AssetV2 = make(map[string]int64)
			}
			acct.AssetV2[idStr] = c.GetCallTokenValue()
			return m.state.Accounts.Put(acct) == nil
		}
		return false
	case core.Transaction_Contract_CreateSmartContract:
		var c core.CreateSmartContract
		if contracts[0].GetParameter().UnmarshalTo(&c) != nil {
			return false
		}
		if errors.Is(err, actuator.ErrInsufficientBalance) {
			need := c.GetNewContract().GetCallValue()
			if need <= 0 {
				return false
			}
			acct, gerr := m.state.Accounts.Get(c.GetOwnerAddress())
			if gerr != nil || acct.GetBalance() >= need {
				return false
			}
			acct.Balance = need
			return m.state.Accounts.Put(acct) == nil
		}
		if strings.Contains(msg, "insufficient asset") && c.GetCallTokenValue() > 0 && c.GetTokenId() > 1_000_000 {
			acct, gerr := m.state.Accounts.Get(c.GetOwnerAddress())
			if gerr != nil {
				return false
			}
			idStr := strconv.FormatInt(c.GetTokenId(), 10)
			if acct.AssetV2[idStr] >= c.GetCallTokenValue() {
				return false
			}
			if acct.AssetV2 == nil {
				acct.AssetV2 = make(map[string]int64)
			}
			acct.AssetV2[idStr] = c.GetCallTokenValue()
			return m.state.Accounts.Put(acct) == nil
		}
		return false
	case core.Transaction_Contract_DelegateResourceContract:
		// Reconcile stale energy/bandwidth usage left over from pre-fix TVM
		// rental-wash transactions flushed before Stake 2.0 precompiles landed.
		// Never inflates frozenV2 stake: only lowers stale usage when own frozenV2
		// already covers the on-chain SUCCESS delegateBalance.
		if !strings.Contains(msg, "exceeds the owner's frozenV2 available for delegate") {
			return false
		}
		var c core.DelegateResourceContract
		if contracts[0].GetParameter().UnmarshalTo(&c) != nil || c.GetBalance() <= 0 {
			return false
		}
		acct, gerr := m.state.Accounts.Get(c.GetOwnerAddress())
		if gerr != nil {
			return false
		}
		res := c.GetResource()
		var own int64
		for _, f := range acct.GetFrozenV2() {
			if f.GetType() == res {
				own += f.GetAmount()
			}
		}
		if own < c.GetBalance() {
			return false
		}
		now, nerr := m.state.Properties.LatestBlockHeaderTimestamp()
		epoch, eerr := m.state.Properties.ResourceGenesisTimestamp()
		if nerr != nil || eerr != nil || now < epoch {
			return false
		}
		slot := resource.HeadSlot(now, epoch)
		var limit, weight, nonOwn int64
		if res == core.ResourceCode_ENERGY {
			limit, nerr = m.state.Properties.TotalEnergyCurrentLimit()
			weight, eerr = m.state.Properties.TotalEnergyWeight()
			ar := acct.GetAccountResource()
			nonOwn = ar.GetFrozenBalanceForEnergy().GetFrozenBalance() +
				ar.GetAcquiredDelegatedFrozenBalanceForEnergy() +
				ar.GetAcquiredDelegatedFrozenV2BalanceForEnergy()
		} else if res == core.ResourceCode_BANDWIDTH {
			limit, nerr = m.state.Properties.TotalNetLimit()
			weight, eerr = m.state.Properties.TotalNetWeight()
			nonOwn = bandwidth.FrozenBandwidth(acct) - own
		} else {
			return false
		}
		if nerr != nil || eerr != nil || limit <= 0 || weight <= 0 {
			return false
		}
		maxUsedPrincipal := own - c.GetBalance() + nonOwn
		if maxUsedPrincipal < 0 {
			maxUsedPrincipal = 0
		}
		maxUsage := int64(float64(maxUsedPrincipal) * (float64(limit) / (float64(weight) * 1_000_000)))
		if maxUsage < 0 {
			maxUsage = 0
		}
		for maxUsage > 0 && resource.DelegationUsedPrincipal(maxUsage, weight, limit) > maxUsedPrincipal {
			maxUsage--
		}
		if res == core.ResourceCode_ENERGY {
			if acct.AccountResource == nil {
				acct.AccountResource = &core.Account_AccountResource{}
			}
			acct.AccountResource.EnergyUsage = maxUsage
			acct.AccountResource.LatestConsumeTimeForEnergy = slot
		} else {
			acct.NetUsage = maxUsage
			acct.LatestConsumeTime = slot
		}
		return m.state.Accounts.Put(acct) == nil
	default:
		return false
	}
}
