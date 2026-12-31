package node

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/state"
)

type CheckpointHistoryWrite struct {
	Slot               uint64 `json:"slot"`
	PhysicalKey        string `json:"physicalKey"`
	PreviousID         string `json:"previousID,omitempty"`
	WrittenID          string `json:"writtenID"`
	ParentRowsMatched  int    `json:"parentRowsMatched,omitempty"`
	GoChildRowsMatched int    `json:"goChildRowsMatched,omitempty"`
}

// HistoryBlockHashUtil.write is a system action outside transaction receipts.
// Perform it in the same block session before even the first TVM read.
func (m *Manager) writeCheckpointHistory(h *core.BlockHeaderRaw) (*CheckpointHistoryWrite, error) {
	if h.Number <= 0 {
		return nil, nil
	}
	flag, _, err := m.state.Properties.GetInt64([]byte("BLOCK_HASH_HISTORY_INSTALLED"))
	if err != nil {
		return nil, err
	}
	if flag == 0 {
		return nil, nil
	}
	if flag != 1 || len(h.ParentHash) != 32 {
		return nil, fmt.Errorf("invalid native history marker or parent ID")
	}
	addr, _ := hex.DecodeString(block.HistoryAddress)
	// Native writes use unsalted, version-zero Storage. Do not let foreign
	// metadata redirect the logical slot to another physical row.
	meta, err := m.state.Contracts.GetMetadata(addr)
	if err != nil {
		return nil, fmt.Errorf("history metadata: %w", err)
	}
	if meta.Version != 0 || len(meta.TrxHash) != 0 || meta.Name != "BlockHashHistory" || hex.EncodeToString(meta.OriginAddress) != block.HistoryDeployer || meta.ConsumeUserResourcePercent != 100 {
		return nil, fmt.Errorf("foreign history contract metadata")
	}
	code, err := m.state.Contracts.GetCode(addr)
	if err != nil {
		return nil, fmt.Errorf("history code: %w", err)
	}
	if hex.EncodeToString(code) != block.HistoryRuntime {
		return nil, fmt.Errorf("foreign history runtime")
	}
	parent := uint64(h.Number - 1)
	key := block.HistorySlot(parent)
	hash, version, valid := state.ContractAddrHash(addr, meta)
	if !valid {
		return nil, fmt.Errorf("invalid history storage metadata")
	}
	optimized, err := m.state.Properties.AllowTVMStorageOptimization()
	if err != nil {
		return nil, err
	}
	newKey, oldKey := state.PhysicalStorageKeysFromHash(hash, version, key)
	physical := oldKey[:]
	if optimized {
		physical = newKey[:]
	}
	// Capture PreviousID for the audit only. HistoryBlockHashUtil uses
	// a fresh Storage.put, so even a NEW or EMPTY observation here must
	// not protect the legacy row from deletion.
	old, present, err := readHistorySlot(m.state, addr, key, optimized)
	if err != nil {
		return nil, err
	}
	out := &CheckpointHistoryWrite{Slot: parent % block.HistoryWindow, PhysicalKey: hex.EncodeToString(physical), WrittenID: hex.EncodeToString(h.ParentHash)}
	if present {
		out.PreviousID = hex.EncodeToString(old[:])
	}
	if optimized {
		err = m.state.Storage.CommitOptimized(addr, key, [32]byte(h.ParentHash), state.SlotUnread)
	} else {
		err = m.state.Storage.Put(addr, key, [32]byte(h.ParentHash))
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func readHistorySlot(st *state.State, addr []byte, key [32]byte, optimized bool) ([32]byte, bool, error) {
	row, err := st.Storage.ReadSlot(addr, key, optimized, nil)
	return row.Value, row.Present(), err
}

// Read the complete ring from the native parent and the Go child session.
// These are reads, never a source of funding or fallback values. The overlay
// also binds every logical row to the independent child when one is supplied.
func verifyHistoryWindow(parent, child *state.State, write *CheckpointHistoryWrite, want *replay.HashHistoryAudit) error {
	if write == nil {
		return fmt.Errorf("TIP-2935 installation not attested by the native parent")
	}
	// The linked proof requires both proposals before its earliest ID.
	// Native switches must corroborate it, even when no call uses PUSH0.
	for _, name := range []string{"ALLOW_TVM_SHANGHAI", "ALLOW_TVM_PRAGUE"} {
		value, err := parent.Properties.RequireInt64(name)
		if err != nil {
			return err
		}
		if value != 1 {
			return fmt.Errorf("native %s disagrees with TIP-2935 window policy", name)
		}
	}
	if write.Slot != want.Slot || write.PreviousID != want.PreviousID || write.WrittenID != want.WrittenID {
		return fmt.Errorf("native TIP-2935 overwrite disagrees with the rehashed ancestry")
	}
	addr, _ := hex.DecodeString(block.HistoryAddress)
	for _, view := range []struct {
		name    string
		st      *state.State
		digest  string
		matched *int
	}{
		{"parent", parent, want.ParentDigest, &write.ParentRowsMatched},
		{"Go child", child, want.ChildDigest, &write.GoChildRowsMatched},
	} {
		optimized, err := view.st.Properties.AllowTVMStorageOptimization()
		if err != nil {
			return err
		}
		hash := sha256.New()
		for i := uint64(0); i < block.HistoryWindow; i++ {
			value, ok, err := readHistorySlot(view.st, addr, block.HistorySlot(i), optimized)
			if err != nil {
				return fmt.Errorf("%s history slot %d: %w", view.name, i, err)
			}
			if !ok {
				return fmt.Errorf("missing %s history slot %d", view.name, i)
			}
			hash.Write(value[:])
		}
		if hex.EncodeToString(hash.Sum(nil)) != view.digest {
			return fmt.Errorf("%s TIP-2935 ring differs from rehashed ancestry", view.name)
		}
		*view.matched = block.HistoryWindow
	}
	return nil
}
