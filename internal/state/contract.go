package state

import (
	"errors"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

var (
	codePrefix    = []byte("c/")
	storagePrefix = []byte("s/")
	metaPrefix    = []byte("m/")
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

// GetCode returns the runtime code at addr, or db.ErrNotFound.
func (s *ContractStore) GetCode(addr []byte) ([]byte, error) {
	return s.db.Get(nsKey(codePrefix, addr))
}

// Has reports whether addr has code.
func (s *ContractStore) Has(addr []byte) (bool, error) {
	return s.db.Has(nsKey(codePrefix, addr))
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
	return s.db.Delete(nsKey(storagePrefix, storageRowKey(addr, slot)))
}

// Get returns the raw row; a replay overlay may retain a zero as a tombstone.
func (s *StorageStore) Get(addr []byte, slot [32]byte) (value [32]byte, present bool, err error) {
	b, err := s.db.Get(nsKey(storagePrefix, storageRowKey(addr, slot)))
	if err == db.ErrNotFound {
		return [32]byte{}, false, nil
	}
	if err != nil {
		return [32]byte{}, false, err
	}
	copy(value[:], b)
	return value, true, nil
}
