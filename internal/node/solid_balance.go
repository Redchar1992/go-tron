package node

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// SolidBalanceSample is a detached local observation, never a state proof.
type SolidBalanceSample struct {
	Height  int64
	BlockID [block.HashLen]byte
	Account address.Address
	SUN     int64
}

// SampleSolidBalance picks one native transfer recipient from the solid
// block itself. Sampling a changed account makes an exact-height balance
// trace likely. A later transfer at head must not leak into this read.
func (m *Manager) SampleSolidBalance() (SolidBalanceSample, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	var empty SolidBalanceSample
	if !m.nileLedger || m.lowestRetained <= 0 {
		return empty, errors.New("no imported ledger")
	}
	view, err := (&managerNileView{m: m}).snapshotLocked()
	if err != nil {
		return empty, err
	}
	point := view.Solid
	base := view.Head.Number - int64(len(m.applied))
	if point.Number < base {
		return empty, errors.New("solid state predates imported snapshot")
	}
	depth := int(point.Number - base)
	if depth > 0 {
		ref := m.applied[depth-1]
		if ref.num != point.Number || !bytes.Equal(ref.id, point.ID[:]) {
			return empty, errors.New("solid session does not match canonical block")
		}
	}
	tip, err := m.db.GetAtDepth([]byte(localTxIndexTip), depth)
	if err != nil || !bytes.Equal(tip, point.ID[:]) {
		return empty, errors.New("solid state lacks matching transaction index tip")
	}
	kb := m.khaos.Get(point.ID[:])
	if kb == nil || kb.Block == nil || kb.Num != point.Number {
		return empty, errors.New("solid block outside sampling window")
	}
	id, err := block.ID(kb.Block)
	if err != nil || !bytes.Equal(id, point.ID[:]) {
		return empty, errors.New("solid block header mismatch")
	}
	if err := validateBlock(kb.Block); err != nil {
		return empty, err
	}
	txs := kb.Block.GetTransactions()
	if len(txs) == 0 {
		return empty, fmt.Errorf("empty solid block #%d", point.Number)
	}
	// Rotate the starting position instead of always picking the first transfer.
	start := int(binary.BigEndian.Uint32(point.ID[28:]) % uint32(len(txs)))
	for i := range txs {
		cs := txs[(start+i)%len(txs)].GetRawData().GetContract()
		if len(cs) != 1 || cs[0].GetType() != core.Transaction_Contract_TransferContract {
			continue
		}
		var tx core.TransferContract
		if err := cs[0].GetParameter().UnmarshalTo(&tx); err != nil {
			return empty, err
		}
		account, err := address.FromBytes(tx.ToAddress)
		if err != nil {
			return empty, err
		}
		a, err := m.state.Accounts.GetAtDepth(account[:], depth)
		if err != nil {
			return empty, fmt.Errorf("read solid account at #%d: %w", point.Number, err)
		}
		if !bytes.Equal(a.Address, account[:]) {
			return empty, errors.New("solid account address mismatch")
		}
		return SolidBalanceSample{Height: point.Number, BlockID: point.ID, Account: account, SUN: a.Balance}, nil
	}
	return empty, fmt.Errorf("no native transfer in solid block #%d", point.Number)
}
