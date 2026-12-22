package node

import (
	"bytes"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/consensus"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const activeScheduleKey = "schedule/active"

// Called inside the revoking session, before tx 0: a child permission update
// must not authorize the header being checked. No default for a missing property.
func (m *Manager) checkCheckpointAdmission(b *core.Block) error {
	h := b.GetBlockHeader()
	declared := h.GetRawData().GetWitnessAddress()
	key := declared
	flag, ok, err := m.state.Properties.GetInt64([]byte("ALLOW_MULTI_SIGN"))
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("checkpoint: missing ALLOW_MULTI_SIGN")
	}
	if flag == 1 {
		a, e := m.state.Accounts.Get(declared)
		if e != nil {
			return fmt.Errorf("checkpoint: parent witness account %x: %w", declared, e)
		}
		if !bytes.Equal(a.GetAddress(), declared) {
			return fmt.Errorf("checkpoint: witness account address mismatch")
		}
		if keys := a.GetWitnessPermission().GetKeys(); len(keys) > 0 {
			key = keys[0].GetAddress() // AccountCapsule.getWitnessPermissionAddress
		}
	}
	if err := consensus.VerifyWitnessSignature(h, key, crypto.VerifyWitnessKey); err != nil {
		return err
	}
	return m.checkCheckpointTransferAddresses(b)
}

// The checkpoint probes and block path both inspect payer permissions
// before execution. Reject malformed transfer bytes before a parent lookup
// can turn an invalid endpoint into a missing read-set requirement.
func (m *Manager) checkCheckpointTransferAddresses(b *core.Block) error {
	for i, tx := range b.GetTransactions() {
		if _, err := actuator.NativeTransferTarget(tx); err != nil {
			if m.checkpointTx != nil {
				*m.checkpointTx = i
			}
			return fmt.Errorf("block %d tx %d: %w", block.Number(b), i, err)
		}
	}
	return nil
}

func (m *Manager) checkpointInclusionPolicy(checkSchedule bool) (block.InclusionPolicy, error) {
	var p block.InclusionPolicy
	read := m.state.Properties.RequireInt64
	head, err := read("LATEST_BLOCK_HEADER_TIMESTAMP")
	if err != nil {
		return p, err
	}
	p.ParentMS = head
	opt, e := read("CONSENSUS_LOGIC_OPTIMIZATION")
	if e != nil {
		return p, e
	}
	if opt != 0 && opt != 1 {
		return p, fmt.Errorf("invalid CONSENSUS_LOGIC_OPTIMIZATION %d", opt)
	}
	p.Optimized = opt == 1
	if p.Optimized || checkSchedule {
		flag, e := read("state_flag")
		if e != nil {
			return p, e
		}
		if flag != 0 && flag != 1 {
			return p, fmt.Errorf("invalid state_flag %d", flag)
		}
		p.AfterMaintenance = flag == 1
	}
	return p, nil
}

func (m *Manager) checkNativeSchedule(h *core.BlockHeaderRaw, p block.InclusionPolicy) error {
	raw, err := m.db.Get([]byte(activeScheduleKey))
	if err != nil {
		return fmt.Errorf("checkpoint: read witness_schedule/active_witnesses: %w", err)
	}
	want, err := consensus.MainnetScheduledWitness(raw, p.ParentMS, h.Timestamp, p.Optimized, p.AfterMaintenance)
	if err != nil {
		return fmt.Errorf("checkpoint: witness schedule: %w", err)
	}
	if !bytes.Equal(want, h.WitnessAddress) {
		return fmt.Errorf("checkpoint: unscheduled producer %x, expected %x", h.WitnessAddress, want)
	}
	return nil
}
