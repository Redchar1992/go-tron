package node

import (
	"bytes"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/khaos"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// LocalEnergyPriceAtHead returns a detached header, the retained head ID,
// the locally verified block-zero ID, and the raw SUN per unit of energy.
// A nil header and nil error mean no usable snapshot. This is a local read,
// not an execution price, a finality claim, or admission of new state.
func (m *Manager) LocalEnergyPriceAtHead() (header *core.BlockHeaderRaw, headID, genesisID [block.HashLen]byte, price int64, err error) {
	if m == nil {
		return nil, headID, genesisID, 0, nil
	}
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()
	head, err := m.localLedgerHeadLocked()
	if err != nil {
		return nil, headID, genesisID, 0, fmt.Errorf("local energy fee: %w", err)
	}
	if head == nil {
		return nil, headID, genesisID, 0, nil
	}
	raw := head.Block.GetBlockHeader().GetRawData()
	properties := m.state.Properties
	value, stored, err := properties.GetInt64([]byte("ENERGY_FEE"))
	if err != nil || value < 0 {
		return nil, headID, genesisID, 0, errors.New("local energy fee: invalid or unreadable property")
	}
	if !stored {
		return nil, headID, genesisID, 0, nil
	}
	// The API rehashes this exact header and validates the full retained ID
	// and chain anchors; no second head, property, or history read is needed.
	return proto.CloneOf(raw), [block.HashLen]byte(head.ID), m.vmGenesisID, value, nil
}

// localLedgerHeadLocked verifies the retained head, its stored clock and any visible index tip.
// The caller must hold chainMu while reading the requested data and copying
// the header. A nil head is an unavailable view, not proof of missing data.
func (m *Manager) localLedgerHeadLocked() (*khaos.KBlock, error) {
	var zeroID [block.HashLen]byte

	// The VM may use a separate native checkpoint or a synthetic replay
	// root. Neither is an authoritative local ledger for API reads.
	if m.db == nil || m.khaos == nil || m.state == nil || m.state.Properties == nil ||
		m.vmGenesisID == zeroID || m.vmSnapshotID != zeroID ||
		!m.usesLocalTxIndex() || !m.feeAccounting {
		return nil, nil
	}
	head := m.headUnsafe()
	if head == nil || head.Block.GetBlockHeader().GetRawData() == nil {
		return nil, nil
	}
	raw := head.Block.GetBlockHeader().GetRawData()
	if raw.GetNumber() < 0 || raw.GetNumber() != head.Num || raw.GetTimestamp() < 0 ||
		len(head.ID) != block.HashLen || block.NumberFromID(head.ID) != head.Num {
		return nil, errors.New("invalid retained head")
	}

	properties := m.state.Properties
	clock, stored, err := properties.GetInt64([]byte("LATEST_BLOCK_HEADER_TIMESTAMP"))
	if err != nil {
		return nil, errors.New("cannot read ledger clock")
	}
	if !stored {
		return nil, nil
	}
	if clock != raw.GetTimestamp() {
		return nil, errors.New("ledger clock does not match head")
	}

	// Read the visible marker in the same revocable view as the property
	// and account rows. Compatibility only covers an exact missing row;
	// a damaged marker or a read failure cannot attest to the view.
	tip, err := m.db.Get([]byte(localTxIndexTip))
	switch {
	case tip == nil && err == db.ErrNotFound:
		return head, nil
	case err != nil:
		return nil, errors.New("cannot read local transaction index tip")
	case head.Num <= 0 || len(tip) != block.HashLen || !bytes.Equal(tip, head.ID):
		return nil, errors.New("local transaction index tip does not match ledger head")
	}
	return head, nil
}
