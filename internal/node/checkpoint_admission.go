package node

import (
	"bytes"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/consensus"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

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
	if err := consensus.VerifyWitnessSignature(h, key, crypto.VerifyTransactionSignature); err != nil {
		return err
	}
	for i, tx := range b.GetTransactions() {
		if err := block.CheckTAPOS(tx.GetRawData(), m.state.RecentBlock); err != nil {
			return fmt.Errorf("block %d tx %d: %w", block.Number(b), i, err)
		}
	}
	return nil
}
