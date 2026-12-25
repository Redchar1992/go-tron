package node

import (
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// LocalAccountAtHead reads an account and its local ledger evidence under
// one chain read lock. The returned header and account are detached. A valid
// header is returned even when the account read fails (including ErrNotFound);
// a nil header never attests that an account is absent.
func (m *Manager) LocalAccountAtHead(addr []byte) (account *core.Account, header *core.BlockHeaderRaw, headID, genesisID [block.HashLen]byte, err error) {
	if m == nil {
		return nil, nil, headID, genesisID, nil
	}
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()

	head, err := m.localLedgerHeadLocked()
	if err != nil || head == nil {
		return nil, nil, headID, genesisID, err
	}
	if m.state.Accounts == nil {
		return nil, nil, headID, genesisID, nil
	}
	raw := head.Block.GetBlockHeader().GetRawData()
	a, err := m.state.Accounts.Get(addr)
	return proto.CloneOf(a), proto.CloneOf(raw), [block.HashLen]byte(head.ID), m.vmGenesisID, err
}
