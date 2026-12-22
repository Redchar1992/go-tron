package node

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/khaos"
)

// Local coverage starts with the first executed child of genesis. A single
// tip binds the per-ID rows to a contiguous, unfiltered sequence of sessions.
// It is NOT a native property or proof for arbitrary imported state. A store
// that removes inclusion rows must also invalidate this marker before reuse.
const localTxIndexTip = "local/tx-index-tip/v1"

// Some component comparisons (asset sponsorship, delegation recall) use
// the same native overlay without running full signed header admission.
// These are not local ledgers either. Never probe a local key on them.
func (*checkpointOverlay) CheckpointView() {}

func (m *Manager) usesLocalTxIndex() bool {
	return !m.checkpointAdmission && !m.lenient && m.replayFilter == nil &&
		m.stateProvider == nil && !m.db.IsCheckpointView()
}

// An unindexed old checkpoint or a filtered replay cannot establish absence.
// Pruning the Khaos block cache is independent of the revocable inclusion rows.
func (m *Manager) requireLocalTxIndex(parent *khaos.KBlock) error {
	if parent == nil || parent.Num < 0 || len(parent.ID) != block.HashLen || block.NumberFromID(parent.ID) != parent.Num {
		return errors.New("local transaction index: unknown parent")
	}
	tip, err := m.db.Get([]byte(localTxIndexTip))
	if errors.Is(err, db.ErrNotFound) {
		if parent.Num == 0 {
			return nil
		}
		return fmt.Errorf("local transaction index: missing coverage for parent %d %x", parent.Num, parent.ID)
	}
	if err != nil {
		return fmt.Errorf("local transaction index: read coverage: %w", err)
	}
	if !bytes.Equal(tip, parent.ID) {
		return fmt.Errorf("local transaction index: coverage does not match parent %d %x", parent.Num, parent.ID)
	}
	return nil
}
