package node

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/genesis"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// seedVMRoot is shared by initial execution and local recovery. A snapshot
// identity may stand in for a mid-chain parent, never for a genesis block.
// Keep a value copy of the verified genesis ID even after the fork tree prunes it.
func (m *Manager) seedVMRoot(root *core.Block, snapshotID []byte) error {
	if m.headUnsafe() != nil {
		return errors.New("manager already seeded; use a fresh manager to change chains")
	}
	if root.GetBlockHeader().GetRawData() == nil || block.Number(root) < 0 {
		return errors.New("missing or invalid chain root header")
	}
	var genesis [block.HashLen]byte
	if block.Number(root) == 0 {
		if err := validateBlock(root); err != nil {
			return fmt.Errorf("genesis body: %w", err)
		}
		id, err := block.ID(root)
		if err != nil {
			return err
		}
		if snapshotID != nil && !bytes.Equal(snapshotID, id) {
			return fmt.Errorf("genesis ID mismatch: local %x supplied %x", id, snapshotID)
		}
		genesis = [block.HashLen]byte(id)
		snapshotID = id
		root = proto.CloneOf(root)
	} else if snapshotID != nil && block.NumberFromID(snapshotID) != block.Number(root) {
		return errors.New("snapshot ID height does not match chain root")
	}
	if snapshotID == nil {
		if err := m.khaos.Start(root); err != nil {
			return err
		}
	} else if err := m.khaos.StartWithID(root, snapshotID); err != nil {
		return err
	}
	m.vmGenesisID = genesis
	m.chainRevision++
	return nil
}

// Both the pending simulation and the canonical session take identity from
// the Manager, not from caller-supplied transaction or block context fields.
func (m *Manager) applyWithVMContext(tx *core.Transaction, blk actuator.BlockContext) (actuator.ApplyResult, error) {
	if err := m.bindVMIdentity(&blk); err != nil {
		return actuator.ApplyResult{}, err
	}
	return actuator.Apply(m.state, tx, blk)
}

func (m *Manager) bindVMIdentity(blk *actuator.BlockContext) error {
	blk.GenesisID = m.vmGenesisID
	blk.IsGenesisWitness = m.isGenesisWitness
	blk.BlackHoleAddress = m.blackHoleAddress
	blk.EnforceBlockRevert = m.nileWarnVMMismatch
	if m.checkpointAdmission && m.db.IsCheckpointView() {
		// The native overlay is mainnet-only: checkpoint.Open/checkAnchor
		// independently checked block-index[0] before it could be installed.
		// This is not a fallback for unbound StartAt or diagnostic providers.
		id, err := hex.DecodeString(checkpoint.MainnetGenesis)
		if err != nil || len(id) != block.HashLen {
			return errors.New("invalid native genesis pin")
		}
		if blk.GenesisID != [block.HashLen]byte{} && !bytes.Equal(blk.GenesisID[:], id) {
			return errors.New("native checkpoint conflicts with local genesis")
		}
		blk.GenesisID = [block.HashLen]byte(id)
	}
	// A native snapshot may be reopened without the genesis allocations.
	// Only a verified block-zero ID can supply a missing network default.
	if len(blk.BlackHoleAddress) == 0 {
		var encoded string
		switch hex.EncodeToString(blk.GenesisID[:]) {
		case checkpoint.MainnetGenesis:
			encoded = "TLsV52sRDL79HXGGm9yzwKibb6BeruhUzy"
		case checkpoint.NileGenesis:
			encoded = "TDPJULRzVtzVjnBmZvfaTcTNQ2tsVi6XxQ"
		default:
			return nil
		}
		addr, err := address.FromBase58(encoded)
		if err != nil {
			return fmt.Errorf("genesis Blackhole: %w", err)
		}
		blk.BlackHoleAddress = addr.Bytes()
	}
	return nil
}

// The genesis header does not encode its witnesses. Bind the configured
// set before journal replay as well as on initial chain creation.
func (m *Manager) bindGenesisWitnesses(cfg *genesis.Config) error {
	m.blackHoleAddress = nil
	if cfg != nil {
		for _, asset := range cfg.Assets {
			if asset.Name == "Blackhole" {
				addr, err := address.FromBase58(asset.Address)
				if err != nil {
					return fmt.Errorf("genesis Blackhole: %w", err)
				}
				m.blackHoleAddress = addr.Bytes()
				break
			}
		}
	}
	if cfg == nil || cfg.Witnesses == nil {
		m.isGenesisWitness = nil
		return nil
	}
	set := make(map[string]struct{}, len(cfg.Witnesses))
	for i, w := range cfg.Witnesses {
		addr, err := address.FromBase58(w.Address)
		if err != nil {
			return fmt.Errorf("genesis witness %d: %w", i, err)
		}
		set[string(addr.Bytes())] = struct{}{}
	}
	m.isGenesisWitness = func(addr []byte) bool {
		_, ok := set[string(addr)]
		return ok
	}
	return nil
}
