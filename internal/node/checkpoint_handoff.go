package node

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/consensus"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// PairProbe accounts for native input checks, not execution or agreement
// between Go and Java. The same checks run again on exported probe reads.
type PairProbe struct {
	Parent      TipProbe                   `json:"parent"`
	Child       TipProbe                   `json:"child"`
	Permissions *actuator.BlockPermissions `json:"transactionPermissions"`
	TAPOS       int                        `json:"taposMatched"`
}

type TipProbe struct {
	Inventory    *checkpoint.Inventory `json:"inventory"`
	ParentID     string                `json:"parentID"`
	Witness      string                `json:"witnessAddress"`
	Active       int                   `json:"activeWitnesses"`
	IndexRows    int                   `json:"verifiedIndexRows"`
	RecentSHA256 string                `json:"recentSHA256"`
}

// ProbeCheckpointPair validates the stored blocks without a fixture, a
// receipt oracle, a fork-head mutation or a PushBlock. The parent signature
// needs an independently resolved H-2 key: neither post-state can authorize it.
func ProbeCheckpointPair(parent, child *checkpoint.Snapshot, parentSigner []byte) (*PairProbe, error) {
	if err := child.CheckRetainedParent(parent); err != nil {
		return nil, err
	}
	p, err := parent.TipBlock()
	if err != nil {
		return nil, err
	}
	b, err := child.TipBlock()
	if err != nil {
		return nil, err
	}
	if len(b.Transactions) == 0 {
		return nil, errors.New("empty handoff target")
	}
	if err := consensus.VerifyWitnessSignature(p.BlockHeader, parentSigner, crypto.VerifyWitnessKey); err != nil {
		return nil, fmt.Errorf("parent witness signature against pinned key: %w", err)
	}
	m := NewManager(db.NewDatabase(parent), 0)
	if err := m.checkCheckpointAdmission(b); err != nil {
		return nil, fmt.Errorf("child witness admission: %w", err)
	}
	policy, err := m.checkpointInclusionPolicy(true)
	if err != nil {
		return nil, err
	}
	if err := m.checkNativeSchedule(b.BlockHeader.RawData, policy); err != nil {
		return nil, err
	}
	for i, tx := range b.Transactions {
		if err := policy.CheckCounts(tx); err != nil {
			return nil, fmt.Errorf("tx %d: %w", i, err)
		}
		if err := policy.CheckCommon(tx); err != nil {
			return nil, fmt.Errorf("tx %d: %w", i, err)
		}
	}
	if err := probeReferences(m.state, b); err != nil {
		return nil, err
	}
	permissions, err := actuator.CheckBlockPermissions(m.state, b.Transactions)
	if err != nil {
		return nil, err
	}
	r := &PairProbe{Permissions: permissions, TAPOS: len(b.Transactions)}
	if r.Parent, err = probeTip(parent, p); err != nil {
		return nil, fmt.Errorf("parent: %w", err)
	}
	if r.Child, err = probeTip(child, b); err != nil {
		return nil, fmt.Errorf("child: %w", err)
	}
	return r, nil
}

func probeTip(s *checkpoint.Snapshot, b *core.Block) (TipProbe, error) {
	var result TipProbe
	if err := probeFeeStocks(s); err != nil {
		return result, err
	}
	flag, err := s.Get([]byte("p/ALLOW_MULTI_SIGN"))
	if err != nil {
		return result, err
	}
	if binary.BigEndian.Uint64(flag) > 1 {
		return result, errors.New("invalid ALLOW_MULTI_SIGN")
	}
	// Validate the entire enumeration before using membership. A short
	// schedule must not redefine the denominator of the mainnet check.
	if _, err := s.Scan([]byte("w/")); err != nil {
		return result, err
	}
	witness := b.BlockHeader.RawData.WitnessAddress
	if _, err := s.Get(append([]byte("w/"), witness...)); err != nil {
		return result, fmt.Errorf("producer missing from witness range: %w", err)
	}
	active, err := s.Get([]byte(activeScheduleKey))
	if err != nil {
		return result, err
	}
	if len(active) != 21*consensus.MaxActiveWitnesses {
		return result, fmt.Errorf("incomplete mainnet schedule: %d bytes", len(active))
	}
	seen := map[string]bool{}
	for len(active) != 0 {
		addr := active[:21]
		if seen[string(addr)] {
			return result, errors.New("repeated active witness")
		}
		if _, err := s.Get(append([]byte("w/"), addr...)); err != nil {
			return result, fmt.Errorf("active witness %x missing: %w", addr, err)
		}
		seen[string(addr)] = true
		active = active[21:]
	}

	id, err := block.ID(b)
	if err != nil {
		return result, err
	}
	slot, want, err := block.RecentReference(id)
	if err != nil {
		return result, err
	}
	got, err := s.Get(append([]byte("rb/"), slot...))
	if err != nil || !bytes.Equal(got, want) {
		return result, fmt.Errorf("wrong recent-block tip slot %x: %x (%v)", slot, got, err)
	}
	index, keys, err := checkIndexRows(b, s.Get)
	if err != nil {
		return result, err
	}
	result.Inventory, err = s.Inventory()
	if err != nil {
		return result, err
	}
	result.ParentID = hex.EncodeToString(block.ParentHash(b))
	result.Witness = hex.EncodeToString(witness)
	result.Active = len(seen)
	result.IndexRows = len(keys)
	result.RecentSHA256 = index.RecentSHA256
	return result, nil
}
