package state

import (
	"bytes"
	"errors"
	"fmt"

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
type ContractStore struct{ db *db.Database }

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
	return s.db.Delete(nsKey(metaPrefix, addr))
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
	return s.db.Put(nsKey(metaPrefix, meta.GetContractAddress()), b)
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
	return s.db.Put(nsKey(metaPrefix, addr), raw)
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
type StorageStore struct{ db *db.Database }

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
	b, err := s.db.Get(nsKey(storagePrefix, storageRowKey(addr, slot)))
	if err == nil {
		copy(value[:], b)
		return value, true, nil
	}
	if !errors.Is(err, db.ErrNotFound) {
		return [32]byte{}, false, err
	}
	if !s.db.IsCheckpointView() {
		if newKey, oldKey, ok := s.physicalKeys(addr, slot); ok {
			raw, rerr := s.db.Get(nsKey(rawStoragePrefix, newKey[:]))
			if rerr == nil {
				copy(value[:], raw)
				if value == ([32]byte{}) {
					// Explicit zero tombstone written by java-tron Storage.putNew.
					return [32]byte{}, false, nil
				}
				return value, true, nil
			}
			if !errors.Is(rerr, db.ErrNotFound) {
				return [32]byte{}, false, rerr
			}

			raw, rerr = s.db.Get(nsKey(rawStoragePrefix, oldKey[:]))
			if rerr == nil {
				copy(value[:], raw)
				return value, true, nil
			}
			if !errors.Is(rerr, db.ErrNotFound) {
				return [32]byte{}, false, rerr
			}
		}
	}
	return [32]byte{}, false, nil
}

func (s *StorageStore) physicalKeys(addr []byte, slot [32]byte) (newKey [48]byte, oldKey [32]byte, ok bool) {
	if len(addr) != 21 || addr[0] != 0x41 {
		return newKey, oldKey, false
	}
	b, err := s.db.Get(nsKey(metaPrefix, addr))
	if err != nil {
		return newKey, oldKey, false
	}
	var meta core.SmartContract
	if proto.Unmarshal(b, &meta) != nil || !bytes.Equal(meta.GetContractAddress(), addr) || meta.Version < 0 || meta.Version > 1 {
		return newKey, oldKey, false
	}
	salt := meta.GetTrxHash()
	if len(salt) > 0 && len(salt) != 32 {
		return newKey, oldKey, false
	}
	input := make([]byte, 0, len(addr)+len(salt))
	input = append(input, addr...)
	if len(salt) > 0 {
		input = append(input, salt...)
	}
	addrHash := crypto.Keccak256(input)

	// New 48-byte key (java-tron Storage.getNewRowKey):
	// addrHash[:16] || keccak256(addrHash || rawSlot)
	copy(newKey[:16], addrHash[:16])
	copy(newKey[16:], crypto.Keccak256(addrHash, slot[:]))

	// Legacy 32-byte key (java-tron Storage.getOldRowKey / compose):
	// addrHash[:16] || (v1 ? keccak256(slot) : slot)[16:]
	copy(oldKey[:16], addrHash[:16])
	key := slot[:]
	if meta.Version == 1 {
		key = crypto.Keccak256(key)
	}
	copy(oldKey[16:], key[16:])
	return newKey, oldKey, true
}
