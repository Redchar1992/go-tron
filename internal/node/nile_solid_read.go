package node

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// ReadVerifiedNileSolidBlock serves protocol.WalletSolidity/GetNowBlock2 and
// GetBlockByNum2 directly from the Manager's DPoS-verified solidified Nile ledger.
// A height of -1 selects the verified solidified anchor itself.
func (m *Manager) ReadVerifiedNileSolidBlock(ctx context.Context, height int64) (
	genesisID [block.HashLen]byte,
	solid *core.BlockHeaderRaw,
	solidID [block.HashLen]byte,
	target *core.Block,
	targetID [block.HashLen]byte,
	err error,
) {
	if err = ctx.Err(); err != nil {
		return
	}
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()

	if !m.nileLedger {
		err = errors.New("node: verified Nile solid ledger is not active")
		return
	}
	view := &managerNileView{m: m}
	snap, snapErr := view.snapshotLocked()
	if snapErr != nil {
		err = snapErr
		return
	}
	genesisID = snap.GenesisID
	solidID = snap.Solid.ID

	solidBlock, solidErr := m.blockByNumberLocked(snap.Solid.Number)
	if solidErr != nil || solidBlock == nil {
		err = fmt.Errorf("node: load verified Nile solid block #%d: %w", snap.Solid.Number, solidErr)
		return
	}
	solidRaw := solidBlock.GetBlockHeader().GetRawData()
	if solidRaw == nil {
		err = errors.New("node: verified Nile solid block missing header")
		return
	}
	solid = proto.Clone(solidRaw).(*core.BlockHeaderRaw)

	targetHeight := height
	if targetHeight == -1 {
		targetHeight = snap.Solid.Number
	}
	if targetHeight > snap.Solid.Number {
		// Return solid header + nil target so the WalletSolidity gRPC layer
		// reports codes.OutOfRange per nile_solidity_v2.go contract.
		return genesisID, solid, solidID, nil, [block.HashLen]byte{}, nil
	}
	if targetHeight < 0 {
		err = fmt.Errorf("node: negative solid block height %d", targetHeight)
		return
	}

	if targetHeight == snap.Solid.Number {
		return genesisID, solid, solidID, solidBlock, solidID, nil
	}

	tb, tbErr := m.blockByNumberLocked(targetHeight)
	if tbErr != nil || tb == nil {
		err = fmt.Errorf("node: load verified Nile solid target #%d: %w", targetHeight, tbErr)
		return
	}
	if targetHeight == 0 {
		return genesisID, solid, solidID, tb, genesisID, nil
	}
	tid, ok, tidErr := view.canonicalIDLocked(targetHeight)
	if tidErr != nil || !ok {
		err = fmt.Errorf("node: verify canonical Nile target #%d: %w", targetHeight, tidErr)
		return
	}
	return genesisID, solid, solidID, tb, tid, nil
}
