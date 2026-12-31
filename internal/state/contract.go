package state

import (
	"bytes"
	"errors"
	"fmt"
	"sync"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

var (
	codePrefix       = []byte("c/")
	storagePrefix    = []byte("s/")
	rawStoragePrefix = []byte("sr/")
	metaPrefix       = []byte("m/")
	abiPrefix        = []byte("abi/")
)

// ContractStore persists deployed contract runtime code and SmartContract metadata, keyed
// by 21-byte 0x41 address. Metadata is needed by the live energy bill: trigger calls inherit
// the origin address, consume_user_resource_percent, and origin_energy_limit from the
// deployment record rather than silently charging every call to its caller.
type ContractStore struct {
	db           *db.Database
	onMetaChange func(addr []byte)
}

// PutCode stores runtime code at addr.
func (s *ContractStore) PutCode(addr, code []byte) error {
	return s.db.Put(nsKey(codePrefix, addr), code)
}

// ClearABI writes an empty ABI record for addr, matching java-tron ClearABIContractActuator.
func (s *ContractStore) ClearABI(addr []byte) error {
	return s.db.Put(nsKey(abiPrefix, addr), nil)
}

// GetCode returns the runtime code at addr, or db.ErrNotFound.
func (s *ContractStore) GetCode(addr []byte) ([]byte, error) {
	return s.db.Get(nsKey(codePrefix, addr))
}

// Has reports whether addr has code.
func (s *ContractStore) Has(addr []byte) (bool, error) {
	return s.db.Has(nsKey(codePrefix, addr))
}

// DeleteCode removes the runtime code at addr.
func (s *ContractStore) DeleteCode(addr []byte) error {
	return s.db.Delete(nsKey(codePrefix, addr))
}

// DeleteMetadata removes the SmartContract deployment metadata at addr.
func (s *ContractStore) DeleteMetadata(addr []byte) error {
	if err := s.db.Delete(nsKey(metaPrefix, addr)); err != nil {
		return err
	}
	if s.onMetaChange != nil {
		s.onMetaChange(addr)
	}
	return nil
}

// PutMetadata stores the deployment metadata used by TriggerSmartContract energy splitting.
func (s *ContractStore) PutMetadata(meta *core.SmartContract) error {
	if meta == nil || len(meta.GetContractAddress()) == 0 {
		return errors.New("state: contract metadata has no address")
	}
	b, err := marshal.Marshal(meta)
	if err != nil {
		return err
	}
	if err := s.db.Put(nsKey(metaPrefix, meta.GetContractAddress()), b); err != nil {
		return err
	}
	if s.onMetaChange != nil {
		s.onMetaChange(meta.GetContractAddress())
	}
	return nil
}

// PutCheckpointCodeHash stages the native EXTCODEHASH refresh, not a deployment.
// The caller owns a revoking session covering both the contract and ABI rows.
func (s *ContractStore) PutCheckpointCodeHash(meta *core.SmartContract) error {
	if !s.db.IsCheckpointView() || s.db.Depth() == 0 {
		return errors.New("checkpoint code_hash write requires a revoking checkpoint session")
	}
	addr := meta.GetContractAddress()
	if len(addr) != 21 || addr[0] != 0x41 || len(meta.GetCodeHash()) != 32 {
		return errors.New("invalid checkpoint code_hash metadata")
	}
	abiKey := nsKey(abiPrefix, addr)
	_, err := s.db.Get(abiKey)
	missing := errors.Is(err, db.ErrNotFound)
	if err != nil && !missing {
		return fmt.Errorf("ABI point %x: %w", addr, err)
	}
	var sidecar []byte
	if missing && meta.GetAbi() != nil {
		sidecar, err = marshal.Marshal(meta.GetAbi())
		if err != nil {
			return fmt.Errorf("encode ABI %x: %w", addr, err)
		}
	}
	// RepositoryImpl only creates a missing sidecar. ContractStore always
	// strips the embedded ABI, leaving every other (including unknown) field.
	native := proto.CloneOf(meta)
	native.Abi = nil
	raw, err := marshal.Marshal(native)
	if err != nil {
		return fmt.Errorf("encode refreshed contract %x: %w", addr, err)
	}
	if missing {
		// Put(nil) is a present zero-byte row here, never a deletion.
		if err := s.db.Put(abiKey, sidecar); err != nil {
			return err
		}
	}
	if err := s.db.Put(nsKey(metaPrefix, addr), raw); err != nil {
		return err
	}
	if s.onMetaChange != nil {
		s.onMetaChange(addr)
	}
	return nil
}

// GetMetadata returns the deployment metadata for addr, or db.ErrNotFound when the contract
// predates metadata persistence (older databases remain executable with caller-only billing).
func (s *ContractStore) GetMetadata(addr []byte) (*core.SmartContract, error) {
	b, err := s.db.Get(nsKey(metaPrefix, addr))
	if err != nil {
		return nil, err
	}
	meta := new(core.SmartContract)
	if err := proto.Unmarshal(b, meta); err != nil {
		return nil, err
	}
	return meta, nil
}

// StorageStore persists contract storage slots, keyed by 21-byte 0x41 address ++ 32-byte
// slot -> 32-byte word (java-tron StorageRowStore analog). Both key halves are fixed-width,
// so the concatenation is unambiguous.
type StorageStore struct {
	db        *db.Database
	physMu    sync.RWMutex
	physCache map[[21]byte]cachedPhysMeta
}

type cachedPhysMeta struct {
	addrHash [32]byte
	version  int32
}

const maxPhysMetaCacheEntries = 16384

func (s *StorageStore) invalidatePhysicalMeta(addr []byte) {
	if len(addr) != 21 {
		return
	}
	var k [21]byte
	copy(k[:], addr)
	s.physMu.Lock()
	delete(s.physCache, k)
	s.physMu.Unlock()
}

func (s *StorageStore) cachePhysicalMeta(addr [21]byte, cm cachedPhysMeta) {
	s.physMu.Lock()
	if s.physCache == nil || len(s.physCache) >= maxPhysMetaCacheEntries {
		s.physCache = make(map[[21]byte]cachedPhysMeta, 256)
	}
	s.physCache[addr] = cm
	s.physMu.Unlock()
}

// ContractAddrHash derives java-tron's contract address hash and storage version
// from SmartContract deployment metadata for sr/ physical storage-row lookups.
func ContractAddrHash(addr []byte, meta *core.SmartContract) (addrHash [32]byte, version int32, ok bool) {
	if len(addr) != 21 || addr[0] != 0x41 || meta == nil || !bytes.Equal(meta.GetContractAddress(), addr) || meta.Version < 0 || meta.Version > 1 {
		return addrHash, 0, false
	}
	salt := meta.GetTrxHash()
	if len(salt) > 0 && len(salt) != 32 {
		return addrHash, 0, false
	}
	var input [21 + 32]byte
	copy(input[:21], addr)
	n := 21
	if len(salt) > 0 {
		copy(input[21:], salt)
		n += 32
	}
	copy(addrHash[:], crypto.Keccak256(input[:n]))
	return addrHash, meta.Version, true
}

// PhysicalStorageKeysFromHash builds java-tron's 48-byte optimized (PR #7007)
// and 32-byte legacy physical storage keys from a precomputed ContractAddrHash.
func PhysicalStorageKeysFromHash(addrHash [32]byte, version int32, slot [32]byte) (newKey [48]byte, oldKey [32]byte) {
	// New 48-byte key (java-tron Storage.getNewRowKey):
	// addrHash[:16] || keccak256(addrHash || rawSlot)
	copy(newKey[:16], addrHash[:16])
	copy(newKey[16:], crypto.Keccak256(addrHash[:], slot[:]))

	// Legacy 32-byte key (java-tron Storage.getOldRowKey / compose):
	// addrHash[:16] || (v1 ? keccak256(slot) : slot)[16:]
	copy(oldKey[:16], addrHash[:16])
	key := slot[:]
	if version == 1 {
		key = crypto.Keccak256(key)
	}
	copy(oldKey[16:], key[16:])
	return newKey, oldKey
}

func storageRowKey(addr []byte, slot [32]byte) []byte {
	k := make([]byte, 0, len(addr)+32)
	k = append(k, addr...)
	return append(k, slot[:]...)
}

// Put writes a storage slot value.
func (s *StorageStore) Put(addr []byte, slot [32]byte, value [32]byte) error {
	return s.db.Put(nsKey(storagePrefix, storageRowKey(addr, slot)), value[:])
}

// Delete removes a zero row at the transaction boundary (java-tron Storage.commit).
func (s *StorageStore) Delete(addr []byte, slot [32]byte) error {
	if err := s.db.Delete(nsKey(storagePrefix, storageRowKey(addr, slot))); err != nil {
		return err
	}
	if !s.db.IsCheckpointView() {
		if newKey, oldKey, ok := s.physicalKeys(addr, slot); ok {
			if err := s.db.Delete(nsKey(rawStoragePrefix, newKey[:])); err != nil {
				return err
			}
			return s.db.Delete(nsKey(rawStoragePrefix, oldKey[:]))
		}
	}
	return nil
}

// Get returns the raw row; a replay overlay may retain a zero as a tombstone.
// For databases imported from a native java-tron LevelDB snapshot, untouched
// slots fall back to the raw storage-row namespace (sr/<physical-key>).
//
// Matching java-tron Storage.getOptimized (ALLOW_OPTIMIZE_TVM_STORAGE_KEY /
// PR #7007), the 48-byte key (addrHash[:16] || keccak256(addrHash || slot))
// is checked first; an explicit all-zero value under the 48-byte key is a
// tombstone that suppresses fallback to the legacy 32-byte key.
func (s *StorageStore) Get(addr []byte, slot [32]byte) (value [32]byte, present bool, err error) {
	// Checkpoint reads must also see physical writes in the current block
	// session, which are newer than the immutable logical snapshot.
	optimized := true
	if s.db.IsCheckpointView() {
		optimized, err = (&PropertyStore{db: s.db}).AllowTVMStorageOptimization()
		if err != nil {
			return value, false, err
		}
	}
	row, err := s.ReadSlot(addr, slot, optimized, nil)
	return row.Value, row.Present(), err
}

// SlotSource records which native row supplied a TVM read. In particular a
// zero SlotNew is a tombstone and must never fall through to a provider.
type SlotSource uint8

const (
	SlotAbsent SlotSource = iota
	SlotLogical
	SlotNew
	SlotLegacy
	SlotSuppressed // another logical slot owns this legacy key
	SlotUnread     // system put without a preceding Storage.getValue
)

type StorageRead struct {
	Source    SlotSource
	Value     [32]byte
	LegacyKey [32]byte
}

func (r StorageRead) Present() bool {
	return r.Source == SlotLogical || r.Source == SlotLegacy || (r.Source == SlotNew && r.Value != [32]byte{})
}

// ReadSlot probes the optimized row before consulting the legacy owner.
// Under #99 alone a claimed legacy key must not be read, even for presence.
func (s *StorageStore) ReadSlot(addr []byte, slot [32]byte, optimized bool, skipLegacy func([32]byte) bool) (StorageRead, error) {
	var row StorageRead
	logical := nsKey(storagePrefix, storageRowKey(addr, slot))
	// On a checkpoint the base s/ reader translates to a legacy physical
	// row. Go overlay writes still take precedence over both native keys.
	checkpoint := s.db.IsCheckpointView()
	if !checkpoint || s.db.HasOverlay(logical) || !optimized {
		b, err := s.db.Get(logical)
		if err == nil {
			row.Source = SlotLogical
			copy(row.Value[:], b)
			if optimized {
				_, row.LegacyKey, _ = s.physicalKeys(addr, slot)
			}
			return row, nil
		}
		if !errors.Is(err, db.ErrNotFound) {
			return row, err
		}
		if checkpoint && !optimized {
			return row, nil
		}
	}
	newKey, oldKey, ok := s.physicalKeys(addr, slot)
	if !ok {
		if checkpoint && optimized {
			// Preserve the checkpoint's validation of missing contract metadata.
			_, err := s.db.Get(logical)
			if !errors.Is(err, db.ErrNotFound) {
				return row, err
			}
		}
		return row, nil
	}
	row.LegacyKey = oldKey
	read := func(key []byte, kind SlotSource) error {
		b, err := s.db.Get(nsKey(rawStoragePrefix, key))
		if errors.Is(err, db.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(b) != 32 {
			return errors.New("invalid storage word width")
		}
		row.Source = kind
		copy(row.Value[:], b)
		return nil
	}
	if optimized {
		if err := read(newKey[:], SlotNew); err != nil || row.Source == SlotNew {
			return row, err
		}
		if skipLegacy != nil && skipLegacy(oldKey) {
			row.Source = SlotSuppressed
			return row, nil
		}
	}
	err := read(oldKey[:], SlotLegacy)
	return row, err
}

// CommitOptimized persists zero words too. A previous NEW or EMPTY read
// protects an unrelated legacy slot sharing the same low 128 bits.
func (s *StorageStore) CommitOptimized(addr []byte, slot, value [32]byte, source SlotSource) error {
	newKey, oldKey, ok := s.physicalKeys(addr, slot)
	if !ok {
		return s.Put(addr, slot, value)
	}
	if source == SlotLogical || (source == SlotUnread && !s.db.IsCheckpointView()) {
		if err := s.db.Delete(nsKey(storagePrefix, storageRowKey(addr, slot))); err != nil {
			return err
		}
	}
	if err := s.db.Put(nsKey(rawStoragePrefix, newKey[:]), value[:]); err != nil {
		return err
	}
	if source == SlotLegacy || source == SlotSuppressed || source == SlotUnread {
		return s.db.Delete(nsKey(rawStoragePrefix, oldKey[:]))
	}
	return nil
}

func (s *StorageStore) LegacyKey(addr []byte, slot [32]byte) ([32]byte, bool) {
	_, old, ok := s.physicalKeys(addr, slot)
	return old, ok
}

func (s *StorageStore) physicalKeys(addr []byte, slot [32]byte) (newKey [48]byte, oldKey [32]byte, ok bool) {
	if len(addr) != 21 || addr[0] != 0x41 {
		return newKey, oldKey, false
	}
	var addrArr [21]byte
	copy(addrArr[:], addr)

	var metaKey [2 + 21]byte
	copy(metaKey[:2], metaPrefix)
	copy(metaKey[2:], addr)

	inOverlay := s.db.HasOverlay(metaKey[:])
	var cm cachedPhysMeta
	var hit bool
	if !inOverlay {
		s.physMu.RLock()
		cm, hit = s.physCache[addrArr]
		s.physMu.RUnlock()
	}
	if !hit {
		b, err := s.db.Get(metaKey[:])
		if err != nil {
			return newKey, oldKey, false
		}
		var meta core.SmartContract
		if proto.Unmarshal(b, &meta) != nil {
			return newKey, oldKey, false
		}
		addrHash, version, valid := ContractAddrHash(addr, &meta)
		if !valid {
			return newKey, oldKey, false
		}
		cm = cachedPhysMeta{addrHash: addrHash, version: version}
		if !inOverlay {
			s.cachePhysicalMeta(addrArr, cm)
		}
	}
	newKey, oldKey = PhysicalStorageKeysFromHash(cm.addrHash, cm.version, slot)
	return newKey, oldKey, true
}
