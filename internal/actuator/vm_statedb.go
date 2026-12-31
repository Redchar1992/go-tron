package actuator

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"sort"
	"strconv"

	"github.com/holiman/uint256"

	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

// vmStateDB adapts the node's chain stores (state.State over the revoking db) to the TVM's
// tvm.StateDB interface. It is the M3.5a bridge that lets the finished internal/tvm engine
// execute a real transaction against durable state.
//
// It is a per-transaction working copy in the spirit of java-tron's Deposit/Repository:
// reads fall through to the node stores; writes accumulate in an in-memory dirty layer;
// Snapshot/RevertToSnapshot clone that layer (matching MemStateDB's model) so the VM's
// nested CALL/CREATE frames roll back exactly what they touched; Flush persists the dirty
// layer to the node stores at the end (only when the transaction succeeds — the caller
// decides). Block-level rollback still rides the db revoking session the Manager opened.
//
// Addresses are the 21-byte 0x41 TRON form the interpreter already produces (wordToAddr /
// sha3omit12), which is also the node stores' key form — no 20/21-byte remap is needed.
//
// For mid-chain replay (M3.5c), a callee's code/storage/balance may predate the replay
// window and be absent from the node stores; reads then fall through to an optional
// StateProvider (the historical-state oracle). A nil provider means genesis-contiguous
// replay, where all state is built by the replay itself.
type vmStateDB struct {
	config           *tvm.VMConfig
	aliasCheck       *bool
	blackHoleAddress []byte
	deployment       *core.SmartContract // root constructor, before metadata is persisted
	st               *state.State
	provider         StateProvider
	dirty            map[string]*vmAccount
	codeHashUpdates  map[string]*core.SmartContract // immutable staged EXTCODEHASH updates
	stakeOps         []vmStakeOp
	snaps            []vmSnapshot
}

type vmSnapshot struct {
	accounts        map[string]*vmAccount
	codeHashUpdates map[string]*core.SmartContract
	stakeLen        int
}

// StateProvider supplies historical pre-state (balance, code, storage) for accounts that
// predate a mid-chain replay window — the M3.5c real-block oracle the vmStateDB consults
// on a node-store miss. All lookups are at the replay's start height (one provider per
// window). Backed offline by a captured pre-state fixture (replay.MapProvider), or by an
// archive-node RPC when capturing.
type StateProvider interface {
	Balance(addr []byte) (int64, bool)
	Code(addr []byte) ([]byte, bool)
	Storage(addr []byte, slot [32]byte) ([32]byte, bool)
}

// ContractMetadataProvider is an optional extension for archive-backed replay providers.
// Older providers can continue supplying only balance/code/storage; in that case a trigger
// falls back to caller-only energy billing when the local metadata store is also absent.
type ContractMetadataProvider interface {
	ContractMetadata(addr []byte) (*core.SmartContract, bool)
}

// vmAccount is one working-copy account in the dirty layer. Loaded fields (balance, code,
// storage slots) are pulled lazily from the node stores; the *Dirty flags mark what Flush
// must write back.
type vmAccount struct {
	balance    uint256.Int
	signedBase int64 // negative opening balance of the genesis Blackhole
	balanceErr error // provenance of the opening balance, not of code or later credits
	code       []byte
	storage    map[[32]byte][32]byte // loaded-clean AND written slots
	// originalStorage records the value observed on the first access to a slot.  It lets
	// the receipt path expose a net storage delta without walking the backing store after
	// execution (and without leaking writes from a reverted snapshot).
	originalStorage map[[32]byte][32]byte
	sources         map[[32]byte]state.SlotSource // optimized reads only
	legacyOwners    map[[32]byte][32]byte
	migrateLegacy   bool
	loadedSlot      map[[32]byte]bool // slots already looked up (so absence is cached)
	dirtySlot       map[[32]byte]bool // slots Flush must persist
	balDirty        bool
	codeDirty       bool
	tokens          map[string]int64 // loaded or mutated TRC10 AssetV2 balances (keyed by decimal token ID)
	tokensLoaded    bool
	tokensDirty     bool
	childMetadata   *core.SmartContract // immutable; staged with a nested CREATE's code
	voting          *vmVoteState        // immutable once installed, replaced on the next successful action
	selfDestructed  bool                // transaction-local, even if TIP-650 preserves the account
	destroyChild    bool                // removed on successful top-level finalization only
	sweptTo         []byte              // beneficiary receiving TRC10 assets from SELFDESTRUCT
	exists          bool
}

func newVMStateDB(st *state.State, provider StateProvider) *vmStateDB {
	return &vmStateDB{st: st, provider: provider, dirty: make(map[string]*vmAccount)}
}

func (a *vmAccount) clone() *vmAccount {
	c := &vmAccount{
		balance:        a.balance, // uint256.Int is a [4]uint64 value — copied by assignment
		signedBase:     a.signedBase,
		balanceErr:     a.balanceErr,
		balDirty:       a.balDirty,
		codeDirty:      a.codeDirty,
		tokensLoaded:   a.tokensLoaded,
		tokensDirty:    a.tokensDirty,
		childMetadata:  a.childMetadata,
		voting:         a.voting,
		destroyChild:   a.destroyChild,
		selfDestructed: a.selfDestructed,
		sweptTo:        append([]byte(nil), a.sweptTo...),
		exists:         a.exists,
	}
	if a.code != nil {
		c.code = append([]byte(nil), a.code...)
	}
	// A loaded, empty map must remain writable after a child reverts.
	c.tokens = maps.Clone(a.tokens)
	c.sources = maps.Clone(a.sources)
	c.legacyOwners = maps.Clone(a.legacyOwners)
	c.migrateLegacy = a.migrateLegacy
	c.storage = make(map[[32]byte][32]byte, len(a.storage))
	for k, v := range a.storage {
		c.storage[k] = v
	}
	c.originalStorage = make(map[[32]byte][32]byte, len(a.originalStorage))
	for k, v := range a.originalStorage {
		c.originalStorage[k] = v
	}
	c.loadedSlot = make(map[[32]byte]bool, len(a.loadedSlot))
	for k := range a.loadedSlot {
		c.loadedSlot[k] = true
	}
	c.dirtySlot = make(map[[32]byte]bool, len(a.dirtySlot))
	for k := range a.dirtySlot {
		c.dirtySlot[k] = true
	}
	return c
}

// load returns the working account for addr, pulling balance (AccountStore) and code
// (ContractStore) from the node stores on first touch. Storage is loaded per-slot lazily.
func (s *vmStateDB) load(addr []byte) *vmAccount {
	k := string(addr)
	if a := s.dirty[k]; a != nil {
		return a
	}
	a := &vmAccount{
		storage:         make(map[[32]byte][32]byte),
		originalStorage: make(map[[32]byte][32]byte),
		loadedSlot:      make(map[[32]byte]bool),
		dirtySlot:       make(map[[32]byte]bool),
	}
	acct, err := s.st.Accounts.Get(addr)
	if err == nil {
		if bal := acct.GetBalance(); bal >= 0 {
			a.balance.SetUint64(uint64(bal))
		} else if len(s.blackHoleAddress) == 21 && bytes.Equal(addr, s.blackHoleAddress) {
			a.signedBase = bal
		} else if s.st.DB.IsCheckpointView() {
			a.balanceErr = fmt.Errorf("negative stored account balance %d", bal)
		}
		a.exists = true
		if !bytes.Equal(acct.Address, addr) {
			a.balanceErr = errors.New("account address mismatch")
		}
	} else {
		// A code lookup also loads the account. Remember failures without
		// making a balance observation compulsory for unrelated bytecode.
		a.balanceErr = err
		if s.provider != nil {
			if bal, ok := s.provider.Balance(addr); ok {
				if bal >= 0 {
					a.balance.SetUint64(uint64(bal))
				} else {
					a.balanceErr = fmt.Errorf("negative provider account balance %d", bal)
				}
				a.exists = true
			}
		}
		if errors.Is(err, db.ErrNotFound) && !s.st.DB.IsCheckpointView() && (s.provider == nil || a.exists) {
			// Local null account (zero), or a supplied historical balance.
			a.balanceErr = nil
		}
	}
	if code, err := s.st.Contracts.GetCode(addr); err == nil {
		a.code = code
		a.exists = true
	} else if s.provider != nil {
		if c, ok := s.provider.Code(addr); ok {
			a.code = c
			a.exists = true
		}
	}
	s.dirty[k] = a
	return a
}

// Exist reports whether the account exists in the working copy or node stores.
func (s *vmStateDB) Exist(addr []byte) bool { return s.load(addr).exists }

// CreateAccount marks an (empty) account present at addr.
func (s *vmStateDB) CreateAccount(addr []byte) {
	a := s.load(addr)
	if s.provider == nil && errors.Is(a.balanceErr, db.ErrNotFound) {
		// A new constructor can start from proven absence. A diagnostic
		// provider miss does not certify absence. Unknown or corrupt
		// checkpoint points are not ErrNotFound.
		a.balanceErr = nil
	}
	a.exists = true
	a.balDirty = true // ensure a record is materialized on Flush
}

// DataWord(long) zero-extends the low 64 bits of the signed Java balance.
func (a *vmAccount) balanceWord() *uint256.Int {
	if a.signedBase != 0 {
		return uint256.NewInt(uint64(a.signedBase) + a.balance.Uint64())
	}
	return a.balance.Clone()
}

// A negative Blackhole balance is observable by bytecode but cannot fund a transfer.
func (s *vmStateDB) TVMSpendableBalance(addr []byte) *uint256.Int {
	a := s.load(addr)
	word := a.balanceWord()
	if a.signedBase != 0 && int64(word.Uint64()) < 0 {
		word.Clear()
	}
	return word
}

// GetBalance returns a copy of the account balance (zero if absent).
func (s *vmStateDB) GetBalance(addr []byte) *uint256.Int {
	return s.load(addr).balanceWord()
}

// Read the working balance after value transfer, not the original row.
// Propagate an unknown opening balance even if a parent catches the fault.
func (s *vmExecutionState) TVMSelfBalance(addr []byte, pc int) (*uint256.Int, error) {
	a := s.load(addr)
	if a.balanceErr != nil {
		return nil, s.failInput(fmt.Sprintf("SELFBALANCE pc=%d account=%x", pc, addr), a.balanceErr)
	}
	return a.balanceWord(), nil
}

// AddBalance credits amount to addr.
func (s *vmStateDB) AddBalance(addr []byte, amount *uint256.Int) {
	a := s.load(addr)
	a.balance.Add(&a.balance, amount)
	a.balDirty = true
	a.exists = true
}

// SubBalance debits amount from addr.
func (s *vmStateDB) SubBalance(addr []byte, amount *uint256.Int) {
	a := s.load(addr)
	a.balance.Sub(&a.balance, amount)
	a.balDirty = true
	a.exists = true
}

func (s *vmStateDB) loadTokens(addr []byte, a *vmAccount) error {
	if a.tokensLoaded {
		return nil
	}
	a.tokens = make(map[string]int64)
	acct, err := s.st.Accounts.Get(addr)
	if err == nil {
		for k, v := range acct.AssetV2 {
			a.tokens[k] = v
		}
	} else if !errors.Is(err, db.ErrNotFound) {
		return fmt.Errorf("actuator: read TRC10 account %x: %w", addr, err)
	}
	a.tokensLoaded = true
	return nil
}

// TVMTokenBalance returns addr's working TRC10 AssetV2 balance for tokenID.
func (s *vmStateDB) TVMTokenBalance(addr []byte, tokenID int64) (int64, error) {
	a := s.load(addr)
	if err := s.loadTokens(addr, a); err != nil {
		return 0, err
	}
	return a.tokens[strconv.FormatInt(tokenID, 10)], nil
}

// TVMTokenTransfer validates and transfers amount of TRC10 tokenID from from to to
// inside the transaction's journaled working copy (rolled back on Snapshot revert).
// Matches java-tron Program.callToAddress + VMUtils.validateForSmartContract (TRC10).
func (s *vmStateDB) TVMTokenTransfer(from, to []byte, tokenID, amount int64, createIfMissing bool) error {
	if amount <= 0 || bytes.Equal(from, to) {
		return nil
	}
	idStr := strconv.FormatInt(tokenID, 10)
	if _, err := s.st.AssetIssues.Get([]byte(idStr), true); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return tvm.ErrTransferFailed
		}
		return err
	}
	src := s.load(from)
	if !src.exists {
		return tvm.ErrTransferFailed
	}
	if err := s.loadTokens(from, src); err != nil {
		return err
	}
	srcBal := src.tokens[idStr]
	if srcBal < amount {
		return tvm.ErrTransferFailed
	}
	dst := s.load(to)
	if !dst.exists {
		allowCreate := createIfMissing
		if v, ok, err := s.st.Properties.GetInt64([]byte("ALLOW_TVM_SOLIDITY_059")); err == nil && ok {
			allowCreate = v == 1
		}
		if !allowCreate {
			return tvm.ErrTransferFailed
		}
		dst.exists = true
		dst.balDirty = true
	}
	if err := s.loadTokens(to, dst); err != nil {
		return err
	}
	dstBal := dst.tokens[idStr]
	if dstBal > math.MaxInt64-amount {
		return tvm.ErrTransferFailed
	}
	src.tokens[idStr] = srcBal - amount
	src.tokensDirty = true
	dst.tokens[idStr] = dstBal + amount
	dst.tokensDirty = true
	return nil
}

// GetCode returns the account code (nil if absent).
func (s *vmStateDB) GetCode(addr []byte) []byte { return s.load(addr).code }

// SetCode sets the account code and marks it for persistence.
func (s *vmStateDB) SetCode(addr []byte, code []byte) {
	a := s.load(addr)
	a.code = code
	a.codeDirty = true
	a.exists = true
	// Ordinary code deposit supersedes its logical hash. In a checkpoint
	// keep any refresh so Flush can reject this unsupported mixed write
	// rather than discard the ABI obligation. Reversion restores both.
	if !s.st.DB.IsCheckpointView() {
		delete(s.codeHashUpdates, string(addr))
	}
}

// GetCodeHash returns Keccak-256 of the code, or all-zero for an absent account.
func (s *vmStateDB) GetCodeHash(addr []byte) [32]byte {
	a := s.load(addr)
	if !a.exists {
		return [32]byte{}
	}
	var h [32]byte
	copy(h[:], crypto.Keccak256(a.code))
	return h
}

// GetCodeSize returns the byte length of the account code.
func (s *vmStateDB) GetCodeSize(addr []byte) int { return len(s.load(addr).code) }

// GetStorage reports row presence for SSTORE pricing. A transaction-local zero
// row is present until commit; a checkpoint zero is known evidence of absence.
func (s *vmStateDB) GetStorage(addr []byte, key [32]byte) ([32]byte, bool) {
	value, present, _ := s.readSlot(addr, key)
	return value, present
}

func (s *vmExecutionState) TVMStorage(addr []byte, key [32]byte) ([32]byte, bool, error) {
	value, present, err := s.readSlot(addr, key)
	if err != nil && !errors.Is(err, tvm.ErrOutOfTime) {
		return value, false, s.failInput("storage", err)
	}
	return value, present, err
}

func (s *vmStateDB) readSlot(addr []byte, key [32]byte) ([32]byte, bool, error) {
	a := s.load(addr)
	if v, ok := a.storage[key]; ok {
		return v, true, nil
	}
	if a.loadedSlot[key] {
		return [32]byte{}, false, nil
	}
	var optimized bool
	if s.config != nil {
		optimized = s.config.AllowOptimizeTvmStorage || s.config.AllowOptimizeTvmStorageKey
	} else {
		var err error
		optimized, err = s.st.Properties.AllowTVMStorageOptimization()
		if err != nil {
			return [32]byte{}, false, err
		}
	}
	// Legacy Storage.checkAlias claims even missing rows. SSTORE pricing
	// goes through this same read before the write. The owner map is
	// snapshotted with the account, including absent reads.
	if !optimized {
		if s.aliasCheck == nil {
			on, err := s.st.Properties.TVMLegacyAliasCheck()
			if err != nil {
				return [32]byte{}, false, err
			}
			s.aliasCheck = &on
		}
		if *s.aliasCheck {
			meta := a.childMetadata
			if meta == nil && bytes.Equal(addr, s.deployment.GetContractAddress()) {
				meta = s.deployment
			}
			legacy, ok := s.st.Storage.LegacyKey(addr, key)
			if !ok || meta != nil {
				// A constructor has no persisted metadata yet. Within a
				// single account only the composed suffix distinguishes rows.
				_, legacy = state.PhysicalStorageKeysFromHash([32]byte{}, meta.GetVersion(), key)
			}
			if a.legacyOwners == nil {
				a.legacyOwners = make(map[[32]byte][32]byte)
			}
			if other, exists := a.legacyOwners[legacy]; exists && other != key {
				return [32]byte{}, false, tvm.ErrOutOfTime
			}
			a.legacyOwners[legacy] = key
		}
	}
	if optimized && a.sources == nil {
		protected, err := s.storageKeyProtection()
		if err != nil {
			return [32]byte{}, false, err
		}
		a.migrateLegacy = !protected
		a.sources = make(map[[32]byte]state.SlotSource)
		a.legacyOwners = make(map[[32]byte][32]byte)
	}
	taken := func(legacy [32]byte) bool {
		owner, ok := a.legacyOwners[legacy]
		return ok && owner != key
	}
	var skipLegacy func([32]byte) bool
	if a.migrateLegacy {
		skipLegacy = taken
	}
	row, err := s.st.Storage.ReadSlot(addr, key, optimized, skipLegacy)
	if err != nil {
		return [32]byte{}, false, err
	}
	if optimized {
		if row.Source == state.SlotSuppressed || (row.Source != state.SlotNew && row.Source != state.SlotLogical && taken(row.LegacyKey)) {
			if row.Source == state.SlotLegacy {
				return [32]byte{}, false, tvm.ErrOutOfTime
			}
			// Suppression is not a cached EMPTY read. A later write still
			// deletes the legacy key as a put without a preceding read.
			a.sources[key] = state.SlotSuppressed
			return [32]byte{}, false, nil
		}
		a.sources[key] = row.Source
		if row.Value != ([32]byte{}) || row.Source == state.SlotLegacy {
			if _, taken := a.legacyOwners[row.LegacyKey]; !taken {
				a.legacyOwners[row.LegacyKey] = key
			}
		}
	}
	a.loadedSlot[key] = true
	value := row.Value
	if row.Source == state.SlotAbsent && s.provider != nil {
		if v, ok := s.provider.Storage(addr, key); ok {
			value = v
		}
	}
	a.originalStorage[key] = value
	if value == ([32]byte{}) && row.Source != state.SlotLegacy {
		return value, false, nil
	}
	a.storage[key] = value
	return value, true, nil
}

// SetStorage writes a storage slot into the working copy and marks it for persistence.
func (s *vmStateDB) SetStorage(addr []byte, key [32]byte, value [32]byte) {
	a := s.load(addr)
	if !a.loadedSlot[key] {
		// Capture the pre-write value before replacing it.  SetStorage is also used by
		// contracts that never SLOAD the slot first.
		if _, _, err := s.readSlot(addr, key); err != nil {
			return
		}
	}
	if a.sources != nil {
		if legacy, ok := s.st.Storage.LegacyKey(addr, key); ok {
			if _, taken := a.legacyOwners[legacy]; !taken {
				a.legacyOwners[legacy] = key
			}
		}
	}
	a.storage[key] = value
	a.loadedSlot[key] = true
	a.dirtySlot[key] = true
	a.exists = true
}

// StorageChange records the first observed and final committed words in a
// single transaction. A second transaction can change the same slot again.
type StorageChange struct {
	Address string `json:"address"`
	Slot    string `json:"slot"`
	Before  string `json:"before"`
	After   string `json:"after"`
}

// storageDelta returns the net storage delta from the successful top-level execution.
// The returned keys are lowercase hex (21-byte address, 32-byte slot and value), matching
// the vmoracle wire schema.  Reverted frames disappear when RevertToSnapshot restores the
// dirty layer, so this method cannot report writes that did not survive the transaction.
func (s *vmStateDB) storageDelta() (map[string]map[string]string, []StorageChange) {
	out := make(map[string]map[string]string)
	changes := make([]StorageChange, 0)
	for addr, a := range s.dirty {
		for slot := range a.dirtySlot {
			before := a.originalStorage[slot]
			after := a.storage[slot]
			if before == after {
				continue
			}
			address, key := hex.EncodeToString([]byte(addr)), hex.EncodeToString(slot[:])
			if out[address] == nil {
				out[address] = make(map[string]string)
			}
			// Deleting a slot is represented as the all-zero word, which is how the
			// chain's storage trie observes a cleared value.
			value := hex.EncodeToString(after[:])
			out[address][key] = value
			changes = append(changes, StorageChange{address, key, hex.EncodeToString(before[:]), value})
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].Address != changes[j].Address {
			return changes[i].Address < changes[j].Address
		}
		return changes[i].Slot < changes[j].Slot
	})
	return out, changes
}

// Snapshot clones the dirty layer and returns its index (matches MemStateDB semantics).
func (s *vmStateDB) Snapshot() int {
	clone := make(map[string]*vmAccount, len(s.dirty))
	for k, a := range s.dirty {
		clone[k] = a.clone()
	}
	s.snaps = append(s.snaps, vmSnapshot{
		accounts:        clone,
		codeHashUpdates: maps.Clone(s.codeHashUpdates),
		stakeLen:        len(s.stakeOps),
	})
	return len(s.snaps) - 1
}

// RevertToSnapshot restores the dirty layer to snapshot id and discards later snapshots.
func (s *vmStateDB) RevertToSnapshot(id int) {
	if id < 0 || id >= len(s.snaps) {
		return
	}
	s.dirty = s.snaps[id].accounts
	s.codeHashUpdates = s.snaps[id].codeHashUpdates
	s.stakeOps = s.stakeOps[:s.snaps[id].stakeLen]
	s.snaps = s.snaps[:id]
}

// Flush persists the dirty layer to the node stores. It must be called inside the block's
// open revoking session so the writes commit/revoke with the block. Balances are written
// read-modify-write to preserve other Account fields. Only dirty slots, changed
// code and staged contract metadata are written.
func (s *vmStateDB) Flush() error {
	if len(s.codeHashUpdates) == 0 || !s.st.DB.IsCheckpointView() {
		return s.flushDirty()
	}
	for addr := range s.codeHashUpdates {
		if a := s.dirty[addr]; a != nil && a.codeDirty {
			return errors.New("checkpoint: EXTCODEHASH ABI refresh combined with code deposit is not supported")
		}
	}
	// A native ABI lookup belongs at commit, after all frame reversions.
	// Stage this entire flush in the caller's revoking session; an error
	// on a later ABI point cannot expose an earlier metadata-only write.
	d := s.st.DB
	if d.Depth() == 0 {
		return errors.New("checkpoint EXTCODEHASH flush requires a revoking session")
	}
	d.BuildSession()
	if err := s.flushDirty(); err != nil {
		d.Revoke()
		return err
	}
	_, err := d.Commit()
	return err
}

// NewVMNormalAccount constructs a Normal account materialized during TVM
// execution (java-tron RepositoryImpl.createNormalAccount). Outside strict
// checkpoint views, initializes CreateTime and default owner/active permissions
// when ALLOW_MULTI_SIGN is enabled.
func NewVMNormalAccount(st *state.State, addr []byte) *core.Account {
	acct := &core.Account{Address: bytes.Clone(addr), Type: core.AccountType_Normal}
	if st == nil || st.DB == nil || st.DB.IsCheckpointView() {
		return acct
	}
	if now, err := st.Properties.LatestBlockHeaderTimestamp(); err == nil && now > 0 {
		acct.CreateTime = now
	}
	if multi, ok, err := st.Properties.GetInt64([]byte("ALLOW_MULTI_SIGN")); err == nil && ok && multi == 1 {
		if ops, err := st.Properties.DefaultActiveOperations(); err == nil && len(ops) == 32 {
			acct.OwnerPermission = defaultOwnerPermission(bytes.Clone(addr))
			acct.ActivePermission = []*core.Permission{{
				Type: core.Permission_Active, Id: 2, PermissionName: "active", Threshold: 1,
				Operations: bytes.Clone(ops), Keys: []*core.Key{{Address: bytes.Clone(addr), Weight: 1}},
			}}
		}
	}
	return acct
}

func (s *vmStateDB) flushDirty() error {
	if err := s.replayStagedStake(); err != nil {
		return fmt.Errorf("actuator: flush TVM stake: %w", err)
	}
	dirtyKeys := make([]string, 0, len(s.dirty))
	for k := range s.dirty {
		dirtyKeys = append(dirtyKeys, k)
	}
	sort.Strings(dirtyKeys)

	// Pass 1: sweep legacy (pre-AssetV2) TRC10 assets for any SELFDESTRUCT accounts
	// before balances are flushed or destroyed accounts are deleted. AssetV2 balances
	// are swept in-memory inside TVMSelfDestruct so snapshots/reverts and subsequent
	// TOKENBALANCE/CALLTOKEN ops observe them cleanly.
	for _, k := range dirtyKeys {
		a := s.dirty[k]
		if len(a.sweptTo) == 0 {
			continue
		}
		addr := []byte(k)
		srcAcct, err := s.st.Accounts.Get(addr)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				continue
			}
			return fmt.Errorf("actuator: selfdestruct read source assets: %w", err)
		}
		sweepV2 := !a.tokensLoaded
		hasAssets := false
		if sweepV2 {
			for _, v := range srcAcct.AssetV2 {
				if v > 0 {
					hasAssets = true
					break
				}
			}
		}
		if !hasAssets {
			for _, v := range srcAcct.Asset {
				if v > 0 {
					hasAssets = true
					break
				}
			}
		}
		if !hasAssets {
			continue
		}
		dstAcct, err := s.st.Accounts.Get(a.sweptTo)
		if err != nil {
			if !errors.Is(err, db.ErrNotFound) {
				return fmt.Errorf("actuator: selfdestruct read beneficiary: %w", err)
			}
			dstAcct = NewVMNormalAccount(s.st, a.sweptTo)
		}
		if sweepV2 && len(srcAcct.AssetV2) > 0 {
			if dstAcct.AssetV2 == nil {
				dstAcct.AssetV2 = make(map[string]int64, len(srcAcct.AssetV2))
			}
			for id, v := range srcAcct.AssetV2 {
				if v > 0 {
					dstAcct.AssetV2[id] += v
				}
			}
			srcAcct.AssetV2 = nil
		}
		if len(srcAcct.Asset) > 0 {
			if dstAcct.Asset == nil {
				dstAcct.Asset = make(map[string]int64, len(srcAcct.Asset))
			}
			for id, v := range srcAcct.Asset {
				if v > 0 {
					dstAcct.Asset[id] += v
				}
			}
			srcAcct.Asset = nil
		}
		if err := s.st.Accounts.Put(dstAcct); err != nil {
			return fmt.Errorf("actuator: selfdestruct credit beneficiary assets: %w", err)
		}
		if !a.destroyChild {
			if err := s.st.Accounts.Put(srcAcct); err != nil {
				return fmt.Errorf("actuator: selfdestruct clear source assets: %w", err)
			}
		}
	}

	for _, k := range dirtyKeys {
		a := s.dirty[k]
		addr := []byte(k)
		if a.destroyChild {
			if a.voting != nil {
				if err := a.voting.flush(s.st, &core.Account{Address: addr}); err != nil {
					return err
				}
			}
			if s.provider != nil {
				return errors.New("actuator: selfdestruct delete unsupported with replay provider")
			}
			if err := s.st.Accounts.Delete(addr); err != nil {
				return fmt.Errorf("actuator: selfdestruct delete account: %w", err)
			}
			if err := s.st.Contracts.DeleteCode(addr); err != nil {
				return fmt.Errorf("actuator: selfdestruct delete code: %w", err)
			}
			if err := s.st.Contracts.DeleteMetadata(addr); err != nil {
				return fmt.Errorf("actuator: selfdestruct delete metadata: %w", err)
			}
			for slot := range a.dirtySlot {
				if err := s.st.Storage.Delete(addr, slot); err != nil {
					return err
				}
			}
			continue
		}
		if a.balDirty || a.tokensDirty || a.voting != nil {
			acct, err := s.st.Accounts.Get(addr)
			if err != nil {
				if !errors.Is(err, db.ErrNotFound) || (a.voting != nil && !a.balDirty && !a.tokensDirty) {
					return fmt.Errorf("actuator: flush balance: %w", err)
				}
				acct = NewVMNormalAccount(s.st, addr)
			}
			if len(a.code) > 0 {
				acct.Type = core.AccountType_Contract
			}
			if a.voting != nil {
				if err := a.voting.flush(s.st, acct); err != nil {
					return err
				}
			}
			if a.tokensDirty {
				if len(a.tokens) == 0 {
					acct.AssetV2 = nil
				} else {
					acct.AssetV2 = maps.Clone(a.tokens)
				}
			}
			if a.balDirty {
				// The delta can exceed MaxInt64 when the opening balance was
				// negative. Unsigned subtraction also handles MinInt64.
				maxCredit := uint64(math.MaxInt64) - uint64(a.signedBase)
				if !a.balance.IsUint64() || a.balance.Uint64() > maxCredit {
					return fmt.Errorf("actuator: flush balance out of int64 range for %x: %s", addr, a.balance.Dec())
				}
				acct.Balance = int64(a.balanceWord().Uint64())
			}
			if err := s.st.Accounts.Put(acct); err != nil {
				return err
			}
		}
		if a.codeDirty {
			if err := s.st.Contracts.PutCode(addr, a.code); err != nil {
				return err
			}
			if a.childMetadata != nil {
				if err := s.st.Contracts.PutMetadata(a.childMetadata); err != nil {
					return err
				}
			}
		}
		if a.migrateLegacy {
			for slot, source := range a.sources {
				if source == state.SlotLegacy && a.loadedSlot[slot] && !a.dirtySlot[slot] {
					if err := s.st.Storage.CommitOptimized(addr, slot, a.storage[slot], source); err != nil {
						return err
					}
				}
			}
		}
		for slot := range a.dirtySlot {
			value := a.storage[slot]
			if source, optimized := a.sources[slot]; optimized {
				if err := s.st.Storage.CommitOptimized(addr, slot, value, source); err != nil {
					return err
				}
				continue
			}
			// A replay overlay needs a tombstone so a cleared slot cannot fall
			// through to a nonzero parent. A normal node deletes it on commit.
			if value == ([32]byte{}) && s.provider == nil {
				if err := s.st.Storage.Delete(addr, slot); err != nil {
					return err
				}
				continue
			}
			if err := s.st.Storage.Put(addr, slot, value); err != nil {
				return err
			}
		}
	}
	keys := make([]string, 0, len(s.codeHashUpdates))
	for key := range s.codeHashUpdates {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if a := s.dirty[key]; a != nil && a.destroyChild {
			continue
		}
		meta := s.codeHashUpdates[key]
		put := s.st.Contracts.PutMetadata
		if s.st.DB.IsCheckpointView() {
			put = s.st.Contracts.PutCheckpointCodeHash
		}
		if err := put(meta); err != nil {
			return fmt.Errorf("actuator: persist EXTCODEHASH metadata: %w", err)
		}
	}
	return nil
}
