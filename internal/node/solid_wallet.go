package node

import (
	"bytes"
	"encoding/binary"
	"errors"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/api"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/p2p"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

var _ api.VerifiedSolidStateReader = (*Manager)(nil)

// chainMu pins the session stack until all reads at this depth complete.
// An imported block history may extend further back than its state.
func (m *Manager) solidSessionLocked() (p2p.NileChainSnapshot, int, error) {
	if !m.nileLedger || m.lowestRetained <= 0 {
		return p2p.NileChainSnapshot{}, 0, errors.New("no imported ledger")
	}
	view, err := (&managerNileView{m: m}).snapshotLocked()
	if err != nil {
		return p2p.NileChainSnapshot{}, 0, err
	}
	point := view.Solid
	base := view.Head.Number - int64(len(m.applied))
	if point.Number < base {
		return p2p.NileChainSnapshot{}, 0, errors.New("solid state predates imported snapshot")
	}
	depth := int(point.Number - base)
	if depth > 0 {
		ref := m.applied[depth-1]
		if ref.num != point.Number || !bytes.Equal(ref.id, point.ID[:]) {
			return p2p.NileChainSnapshot{}, 0, errors.New("solid session does not match canonical block")
		}
	}
	tip, err := m.db.GetAtDepth([]byte(localTxIndexTip), depth)
	if err != nil || !bytes.Equal(tip, point.ID[:]) {
		return p2p.NileChainSnapshot{}, 0, errors.New("solid state lacks matching transaction index tip")
	}
	return view, depth, nil
}

// solidKV exposes only point reads so every property, asset and account used
// by resource calculations comes from the same depth. Never fall through to
// the merged head overlay for unsupported operations.
type solidKV struct {
	store *db.Database
	depth int
}

var errSolidReadOnly = errors.New("solid wallet view supports only point reads")

func (v solidKV) Get(k []byte) ([]byte, error) { return v.store.GetAtDepth(k, v.depth) }
func (v solidKV) Has(k []byte) (bool, error) {
	_, err := v.Get(k)
	if err == db.ErrNotFound {
		return false, nil
	}
	return err == nil, err
}
func (solidKV) Put([]byte, []byte) error         { return errSolidReadOnly }
func (solidKV) Delete([]byte) error              { return errSolidReadOnly }
func (solidKV) Scan([]byte) ([]db.KVPair, error) { return nil, errSolidReadOnly }
func (solidKV) Close() error                     { return nil }

func (m *Manager) solidWalletLocked() (*state.State, api.WalletResourceHead, error) {
	snap, depth, err := m.solidSessionLocked()
	if err != nil {
		return nil, api.WalletResourceHead{}, err
	}
	anchor, err := m.blockByNumberLocked(snap.Solid.Number)
	if err != nil {
		return nil, api.WalletResourceHead{}, err
	}
	id, err := block.ID(anchor)
	if err != nil || !bytes.Equal(id, snap.Solid.ID[:]) || block.Number(anchor) != snap.Solid.Number {
		return nil, api.WalletResourceHead{}, errors.New("invalid solid wallet anchor")
	}
	h := api.WalletResourceHead{Header: anchor.GetBlockHeader().GetRawData(), ID: snap.Solid.ID, GenesisID: snap.GenesisID}
	st := state.New(db.NewDatabase(solidKV{m.db, depth}))
	clock, err := st.Properties.RequireInt64("LATEST_BLOCK_HEADER_TIMESTAMP")
	if err != nil || clock != h.Header.GetTimestamp() {
		return nil, api.WalletResourceHead{}, errors.New("solid session clock does not match anchor")
	}
	return st, h, nil
}

func (m *Manager) ReadVerifiedNileSolidAccount(addr []byte) (*core.Account, api.WalletResourceHead, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	st, h, err := m.solidWalletLocked()
	if err != nil {
		return nil, h, err
	}
	a, err := walletAccount(st, addr, h.Header)
	if err == db.ErrNotFound {
		return nil, h, nil
	}
	return a, h, err
}

func (m *Manager) ReadVerifiedNileSolidAccountResource(addr []byte) (*apiProto.AccountResourceMessage, api.WalletResourceHead, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	st, h, err := m.solidWalletLocked()
	if err != nil {
		return nil, h, err
	}
	return walletAccountResource(st, addr, h)
}

func (m *Manager) ReadVerifiedNileSolidChainParameters() (*core.ChainParameters, api.WalletResourceHead, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	st, h, err := m.solidWalletLocked()
	if err != nil {
		return nil, h, err
	}
	params, err := st.Properties.ChainParameters()
	return params, h, err
}

func (m *Manager) ReadVerifiedNileSolidTransaction(id []byte, receipt bool) (*api.SolidTransaction, api.WalletResourceHead, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	st, h, err := m.solidWalletLocked()
	if err != nil {
		return nil, h, err
	}
	key, err := state.TransactionIndexKey(id)
	if err != nil {
		return nil, h, err
	}
	row, err := st.DB.Get(key)
	if err == db.ErrNotFound {
		// solidSessionLocked only serves imported ledgers. The tip pins the
		// session, but imports can omit legacy rows and have no proof of
		// continuous transaction indexing from genesis.
		return nil, h, api.ErrSolidTxIndexIncomplete
	}
	if err != nil {
		return nil, h, err
	}
	if len(row) != 8 || binary.BigEndian.Uint64(row) > uint64(h.Header.Number) {
		return nil, h, errors.New("invalid solid transaction index")
	}
	height := int64(binary.BigEndian.Uint64(row))
	canonical, ok, err := (&managerNileView{m: m}).canonicalIDLocked(height)
	if err != nil || !ok {
		return nil, h, errors.New("missing canonical solid transaction block")
	}
	b, err := m.blockByNumberLocked(height)
	if err != nil {
		return nil, h, err
	}
	got, err := block.ID(b)
	if err != nil || !bytes.Equal(got, canonical[:]) {
		return nil, h, errors.New("invalid solid transaction block")
	}
	result := &api.SolidTransaction{Block: b, BlockID: canonical}
	for _, tx := range b.GetTransactions() {
		if bytes.Equal(actuator.TxID(tx), id) {
			if receipt {
				result.Info, _, err = retainedReceipt(tx, b, id)
			}
			return result, h, err
		}
	}
	return nil, h, errors.New("inconsistent solid transaction index")
}
