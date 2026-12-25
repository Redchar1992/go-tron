package node

import (
	"bytes"
	"errors"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

var (
	errLocalCodeAccount  = errors.New("cannot verify local code account")
	errLocalCodeMetadata = errors.New("cannot verify local contract metadata")
	errLocalCodeRows     = errors.New("cannot verify local runtime code row")
)

// LocalContractCodeAtHead returns detached runtime bytes and their account
// and head evidence. A nil header is not proof of empty code.
func (m *Manager) LocalContractCodeAtHead(addr []byte) (code []byte, resolved address.Address, header *core.BlockHeaderRaw, headID, genesisID [block.HashLen]byte, err error) {
	if m == nil {
		return nil, resolved, nil, headID, genesisID, nil
	}
	target, err := address.FromBytes(addr)
	if err != nil {
		return nil, resolved, nil, headID, genesisID, errLocalCodeAccount
	}
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	head, err := m.localLedgerHeadLocked()
	if head == nil || err != nil {
		return nil, resolved, nil, headID, genesisID, err
	}
	if m.state.Accounts == nil || m.state.Contracts == nil {
		return nil, resolved, nil, headID, genesisID, nil
	}
	runtime, err := m.runtimeCodeLocked(target)
	if err != nil {
		return nil, resolved, nil, headID, genesisID, err
	}
	raw := head.Block.GetBlockHeader().GetRawData()
	return bytes.Clone(runtime), target, proto.CloneOf(raw), [block.HashLen]byte(head.ID), m.vmGenesisID, nil
}

func (m *Manager) runtimeCodeLocked(addr address.Address) ([]byte, error) {
	a, err := m.state.Accounts.Get(addr[:])
	if err != nil || a == nil || !bytes.Equal(a.GetAddress(), addr[:]) {
		return nil, errLocalCodeAccount
	}
	normal := a.GetType() == core.AccountType_Normal
	if normal {
		if len(a.GetCode()) != 0 || len(a.GetCodeHash()) != 0 {
			return nil, errLocalCodeAccount
		}
	} else if a.GetType() != core.AccountType_Contract {
		return nil, errLocalCodeAccount
	}

	// Read ContractStore's existing metadata point as a (bytes, error)
	// pair. GetMetadata would discard a value returned alongside ErrNotFound
	// and make a contradictory result look absent for a normal account.
	stored, metaErr := m.db.Get(append([]byte("m/"), addr[:]...))
	var meta core.SmartContract
	if normal {
		if stored != nil || metaErr != db.ErrNotFound {
			return nil, errLocalCodeMetadata
		}
	} else if metaErr != nil || proto.Unmarshal(stored, &meta) != nil ||
		!bytes.Equal(meta.GetContractAddress(), addr[:]) {
		return nil, errLocalCodeMetadata
	}

	code, err := m.state.Contracts.GetCode(addr[:])
	if normal {
		if code == nil && err == db.ErrNotFound {
			return nil, nil
		}
		return nil, errLocalCodeRows
	}
	if err != nil {
		return nil, errLocalCodeRows
	}
	if hash := meta.GetCodeHash(); len(hash) != 0 &&
		(len(hash) != block.HashLen || !bytes.Equal(hash, crypto.Keccak256(code))) {
		return nil, errLocalCodeRows
	}
	return code, nil // nil bytes with nil store error can be a present empty row.
}
