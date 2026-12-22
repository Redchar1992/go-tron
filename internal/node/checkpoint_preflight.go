package node

import (
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/state"
)

// CheckpointInputs is deliberately not a CheckpointReport. The probe never
// calls PushBlock, exports a read set, or awards execution or comparison credit.
type CheckpointInputs struct {
	TargetSHA256  string                     `json:"targetSHA256,omitempty"`
	RecipeSHA256  string                     `json:"recipeSHA256,omitempty"`
	Network       string                     `json:"network"`
	GenesisID     string                     `json:"genesisID"`
	Parent        *checkpoint.Inventory      `json:"parent,omitempty"`
	Child         *checkpoint.Inventory      `json:"child,omitempty"`
	Permissions   *actuator.BlockPermissions `json:"transactionPermissions,omitempty"`
	RecentSHA256  string                     `json:"recentSHA256,omitempty"`
	ReceiptOracle *replay.ReceiptCoverage    `json:"receiptOracle"`
	EvidenceGaps  []string                   `json:"evidenceGaps"`
}

// CheckpointPreflightFile checks necessary inputs only. Even a valid inventory
// cannot predict all dynamic VM reads or establish an operator's independence.
func CheckpointPreflightFile(path, parentPath, childPath, output string) (*CheckpointInputs, error) {
	return CheckpointPreflightWithTarget(path, parentPath, childPath, output, "")
}

// CheckpointPreflightWithTarget binds the same target as the replay and
// export recheck, without using their outputs as an oracle.
func CheckpointPreflightWithTarget(path, parentPath, childPath, output, pin string) (*CheckpointInputs, error) {
	if parentPath == "" || childPath == "" {
		return nil, errors.New("preflight requires both parent and child checkpoints")
	}
	if err := checkpoint.ValidateExport(output, parentPath, childPath); err != nil {
		return nil, err
	}
	f, b, err := loadCheckpointTarget(path, pin)
	if err != nil {
		return nil, err
	}
	if _, err := checkpointParent(f, b); err != nil {
		return nil, err
	}
	header, err := f.AuditHeaderAdmission(b)
	if err != nil {
		return nil, err
	}
	vm, coverage, bills, err := f.CheckpointOracles()
	if err != nil {
		return nil, err
	}
	r := &CheckpointInputs{TargetSHA256: pin, RecipeSHA256: f.CheckpointRecipeSHA256, Network: f.Network, GenesisID: checkpoint.MainnetGenesis,
		ReceiptOracle: coverage, EvidenceGaps: []string{}}
	// Derive obligations independently of what the executor claims to have
	// compared. A missing storage map is not an explicitly empty write set.
	for _, bill := range bills {
		want, ok := vm[bill.ID]
		if !ok {
			continue
		}
		if want.StorageWrites == nil {
			r.EvidenceGaps = append(r.EvidenceGaps, bill.ID+":storage")
		}
		if bill.EnergyTotal == nil {
			r.EvidenceGaps = append(r.EvidenceGaps, bill.ID+":energy")
		}
		if want.EnergyPenaltyTotal == nil {
			r.EvidenceGaps = append(r.EvidenceGaps, bill.ID+":energyPenaltyTotal")
		}
	}

	// Probe both sides even if one is wrong, so an operator can fix both in
	// one handoff. Each snapshot is closed before opening the other.
	var failures []error
	parent := checkpoint.Anchor{Number: f.ParentHeader.Number, ID: f.ParentHeader.BlockID, Timestamp: f.ParentHeader.Timestamp}
	child := checkpoint.Anchor{Number: f.Block.Number, ID: f.Block.BlockID, Timestamp: f.Block.Timestamp}
	r.Parent, err = probeCheckpoint(parentPath, parent, func(s *checkpoint.Snapshot) error {
		m := NewManager(db.NewDatabase(s), 0)
		if err := m.checkCheckpointAdmission(b); err != nil {
			return err
		}
		if header != nil && header.Rotation != nil {
			if err := checkParentRotation(s, header.Rotation); err != nil {
				return err
			}
		}
		policy, err := m.checkpointInclusionPolicy(true)
		if err != nil {
			return err
		}
		if err := m.checkNativeSchedule(b.BlockHeader.RawData, policy); err != nil {
			return err
		}
		p, err := actuator.CheckBlockPermissions(m.state, b.Transactions)
		if err != nil {
			return err
		}
		r.Permissions = p
		return probeReferences(m.state, b)
	})
	if err != nil {
		failures = append(failures, fmt.Errorf("parent: %w", err))
	}
	r.Child, err = probeCheckpoint(childPath, child, func(s *checkpoint.Snapshot) error {
		if !s.MatchesTipSignature(b.GetBlockHeader().GetWitnessSignature()) {
			return errors.New("native child witness signature differs from signed target")
		}
		index, _, err := checkIndexRows(b, s.Get)
		if err != nil {
			return err
		}
		r.RecentSHA256 = index.RecentSHA256
		return nil
	})
	if err != nil {
		failures = append(failures, fmt.Errorf("child: %w", err))
	}
	return r, errors.Join(failures...)
}

func probeReferences(st *state.State, b *core.Block) error {
	for i, tx := range b.Transactions {
		if err := block.CheckTAPOS(tx.GetRawData(), st.RecentBlock); err != nil {
			return fmt.Errorf("tx %d: %w", i, err)
		}
		if err := st.RequireUnseenTransaction(actuator.TxID(tx)); err != nil {
			return fmt.Errorf("tx %d: %w", i, err)
		}
	}
	return nil
}

func probeCheckpoint(path string, tip checkpoint.Anchor, check func(*checkpoint.Snapshot) error) (*checkpoint.Inventory, error) {
	s, err := checkpoint.Open(path, tip)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	if err := check(s); err != nil {
		return nil, err
	}
	if err := probeFeeStocks(s); err != nil {
		return nil, err
	}
	if _, err := s.Scan([]byte("w/")); err != nil {
		return nil, err
	}
	return s.Inventory()
}

func probeFeeStocks(s *checkpoint.Snapshot) error {
	for _, name := range []string{burnStock, ordinaryNetStock, createNetStock} {
		if _, err := s.Get([]byte("p/" + name)); err != nil {
			return err
		}
	}
	return nil
}
