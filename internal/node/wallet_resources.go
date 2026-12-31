package node

import (
	"bytes"
	"errors"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/api"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"google.golang.org/protobuf/proto"
)

func (m *Manager) resourceHeadLocked() (api.WalletResourceHead, error) {
	h, err := m.localLedgerHeadLocked()
	if err != nil || h == nil {
		return api.WalletResourceHead{}, err
	}
	return api.WalletResourceHead{
		Header: proto.CloneOf(h.Block.GetBlockHeader().GetRawData()),
		ID:     [block.HashLen]byte(h.ID), GenesisID: m.vmGenesisID,
	}, nil
}

// LocalAccountResourceAtHead returns nil with a valid header for a missing
// account only. Missing asset issues and unreadable properties are errors.
func (m *Manager) LocalAccountResourceAtHead(addr []byte) (*apiProto.AccountResourceMessage, api.WalletResourceHead, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	h, err := m.resourceHeadLocked()
	if err != nil || h.Header == nil {
		return nil, h, err
	}
	return walletAccountResource(m.state, addr, h)
}

func walletAccountResource(st *state.State, addr []byte, h api.WalletResourceHead) (*apiProto.AccountResourceMessage, api.WalletResourceHead, error) {
	a, err := st.Accounts.Get(addr)
	if err == db.ErrNotFound {
		return nil, h, nil
	}
	if err != nil {
		return nil, h, err
	}
	if !bytes.Equal(a.GetAddress(), addr) || a.GetBalance() < 0 {
		return nil, h, errors.New("invalid resource account")
	}
	result, err := actuator.AccountResource(st, a)
	return result, h, err
}

func (m *Manager) LocalChainParametersAtHead() (*core.ChainParameters, api.WalletResourceHead, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	h, err := m.resourceHeadLocked()
	if err != nil || h.Header == nil {
		return nil, h, err
	}
	result, err := m.state.Properties.ChainParameters()
	return result, h, err
}
