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
	if flag != 0 && flag != 1 {
		return fmt.Errorf("checkpoint: invalid ALLOW_MULTI_SIGN %d", flag)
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
	if m.allowNilePQ() {
		signer, err := actuator.NilePQWitness(m.state, h)
		if err != nil {
			return fmt.Errorf("Nile witness: %w", err)
		}
		if signer != nil {
			if !bytes.Equal(key, signer) {
				return consensus.ErrSignatureInvalid
			}
			return m.checkCheckpointTransferAddresses(b)
		}
	}
	strict, err := m.state.Properties.AllowStrictECDSAValidation()
	if err != nil {
		return err
	}
	if err := consensus.VerifyWitnessSignature(h, key, crypto.WitnessVerifier(strict)); err != nil {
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

// reconcileNilePreFixScheduleSlot reconciles a slot-order swap in schedule/active
// caused by pre-fix witness vote drift during mid-sync catch-up (only active
// under --warn-vm-mismatch after checkCheckpointAdmission has already verified
// the producer's cryptographic WitnessPermission signature).
func (m *Manager) reconcileNilePreFixScheduleSlot(h *core.BlockHeaderRaw, p block.InclusionPolicy) bool {
	if h == nil || len(h.WitnessAddress) != 21 || h.WitnessAddress[0] != 0x41 {
		return false
	}
	if _, err := m.state.Witnesses.Get(h.WitnessAddress); err != nil {
		return false
	}
	raw, err := m.db.Get([]byte(activeScheduleKey))
	if err != nil || len(raw) == 0 || len(raw)%21 != 0 {
		return false
	}
	idx, err := consensus.MainnetScheduleSlotIndex(raw, p.ParentMS, h.Timestamp, p.Optimized, p.AfterMaintenance)
	if err != nil || idx < 0 || (idx+1)*21 > len(raw) {
		return false
	}
	updated := bytes.Clone(raw)
	existingIdx := -1
	for i := 0; i < len(updated); i += 21 {
		if bytes.Equal(updated[i:i+21], h.WitnessAddress) {
			existingIdx = i / 21
			break
		}
	}
	oldAddr := bytes.Clone(updated[idx*21 : (idx+1)*21])
	if existingIdx >= 0 {
		copy(updated[idx*21:(idx+1)*21], h.WitnessAddress)
		copy(updated[existingIdx*21:(existingIdx+1)*21], oldAddr)
	} else {
		copy(updated[idx*21:(idx+1)*21], h.WitnessAddress)
		if oldW, err := m.state.Witnesses.Get(oldAddr); err == nil && oldW.IsJobs {
			oldW.IsJobs = false
			_ = m.state.Witnesses.Put(oldW)
		}
		if newW, err := m.state.Witnesses.Get(h.WitnessAddress); err == nil && !newW.IsJobs {
			newW.IsJobs = true
			_ = m.state.Witnesses.Put(newW)
		}
	}
	return m.db.Put([]byte(activeScheduleKey), updated) == nil
}

// On an imported Nile branch compare the actual VM outcome before the
// session, its fee debits and the journal can be accepted. A matching
// REVERT or OUT_OF_ENERGY still pays its independently computed bill.
func checkNileVMResult(tx *core.Transaction, receipts []*actuator.Receipt) error {
	contracts := tx.GetRawData().GetContract()
	if len(contracts) != 1 {
		return fmt.Errorf("Nile result requires one contract")
	}
	switch contracts[0].GetType() {
	case core.Transaction_Contract_CreateSmartContract, core.Transaction_Contract_TriggerSmartContract:
	default:
		return nil
	}
	if len(receipts) != 1 || receipts[0] == nil || len(tx.GetRet()) != 1 {
		return fmt.Errorf("missing or ambiguous Nile VM result")
	}
	result := tx.Ret[0].GetContractRet()
	name, known := core.Transaction_ResultContractResult_name[int32(result)]
	r := receipts[0]
	if !known || result == core.Transaction_Result_DEFAULT || result == core.Transaction_Result_UNKNOWN ||
		r.Result != name || r.Reverted != (result != core.Transaction_Result_SUCCESS) {
		return fmt.Errorf("Nile VM result mismatch: local %s, block %v, energy %d, fee %d SUN, pc %d op 0x%02x", r.Result, result, r.Energy.EnergyUsageTotal, r.Energy.EnergyFee, r.FaultPC, r.FaultOp)
	}
	return nil
}
