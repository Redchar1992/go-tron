package node

import (
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/api"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/state"
)

const maxFilterLogSpan int64 = 5000

// ConstantCall executes a pure read-only TVM call against the current canonical head state.
func (m *Manager) ConstantCall(from, to, data []byte, value int64, blockNum *int64) ([]byte, bool, error) {
	// Stake processors use temporary sessions on the shared revoking DB.
	// Keep the entire simulation exclusive until all sessions are revoked.
	m.chainMu.Lock()
	defer m.chainMu.Unlock()

	head := m.headUnsafe()
	if head == nil || head.Block == nil {
		return nil, false, errors.New("node: chain head is not ready")
	}
	hdr := head.Block.GetBlockHeader().GetRawData()
	if hdr == nil {
		return nil, false, errors.New("node: chain head missing header")
	}
	if blockNum != nil && *blockNum > hdr.GetNumber() {
		return nil, false, fmt.Errorf("node: requested block %d exceeds head %d", *blockNum, hdr.GetNumber())
	}

	blk := actuator.BlockContext{
		Number:           hdr.GetNumber(),
		Timestamp:        hdr.GetTimestamp(),
		Witness:          hdr.GetWitnessAddress(),
		Version:          hdr.GetVersion(),
		GenesisID:        m.vmGenesisID,
		IsGenesisWitness: m.isGenesisWitness,
		BlackHoleAddress: m.blackHoleAddress,
		AncestorID:       m.vmAncestors(hdr.GetNumber(), hdr.GetParentHash()),
	}
	return actuator.ConstantCall(m.state, blk, from, to, data, value)
}

// FilterLogs returns canonical VM logs matching the given block range, address list, and topic filter.
func (m *Manager) FilterLogs(fromBlock, toBlock int64, addresses [][20]byte, topics [][][32]byte) ([]api.RPCLog, error) {
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()

	head := m.headUnsafe()
	if head == nil || head.Block == nil {
		return nil, errors.New("node: chain head is not ready")
	}
	headNum := head.Num
	if toBlock < 0 || toBlock > headNum {
		toBlock = headNum
	}
	if fromBlock < 0 {
		fromBlock = headNum
	}
	if fromBlock > toBlock {
		return []api.RPCLog{}, nil
	}
	if toBlock-fromBlock > maxFilterLogSpan {
		return nil, fmt.Errorf("node: eth_getLogs block range %d..%d exceeds max span %d", fromBlock, toBlock, maxFilterLogSpan)
	}

	out := make([]api.RPCLog, 0)
	for h := fromBlock; h <= toBlock; h++ {
		stored, err := m.state.BlockLogs.Get(h)
		if err != nil {
			return nil, fmt.Errorf("node: read block %d logs: %w", h, err)
		}
		if len(stored) == 0 {
			continue
		}
		var bhash [block.HashLen]byte
		if blk, bErr := m.blockByNumberLocked(h); bErr == nil && blk != nil {
			if bid, idErr := block.ID(blk); idErr == nil && len(bid) == block.HashLen {
				copy(bhash[:], bid)
			}
		}
		for _, lg := range stored {
			if !matchLogAddress(lg.Address, addresses) || !matchLogTopics(lg.Topics, topics) {
				continue
			}
			out = append(out, api.RPCLog{
				Address:          lg.Address,
				Topics:           lg.Topics,
				Data:             lg.Data,
				BlockNumber:      h,
				BlockHash:        bhash,
				TransactionHash:  lg.TxHash,
				TransactionIndex: lg.TxIndex,
				LogIndex:         lg.LogIndex,
			})
		}
	}
	return out, nil
}

func matchLogAddress(addr [20]byte, want [][20]byte) bool {
	if len(want) == 0 {
		return true
	}
	for _, w := range want {
		if addr == w {
			return true
		}
	}
	return false
}

func matchLogTopics(have [][32]byte, filter [][][32]byte) bool {
	if len(filter) == 0 {
		return true
	}
	for i, opts := range filter {
		if len(opts) == 0 {
			continue // wildcard at position i
		}
		if i >= len(have) {
			return false
		}
		matched := false
		for _, opt := range opts {
			if have[i] == opt {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func collectStoredBlockLogs(txIndex uint32, txID []byte, receipts []*actuator.Receipt, dst []state.StoredLog) []state.StoredLog {
	var txHash [32]byte
	copy(txHash[:], txID)
	for _, vm := range receipts {
		if vm == nil || vm.Reverted || len(vm.Logs) == 0 {
			continue
		}
		for _, lg := range vm.Logs {
			if lg == nil {
				continue
			}
			var addr20 [20]byte
			if len(lg.Address) == 21 && lg.Address[0] == 0x41 {
				copy(addr20[:], lg.Address[1:])
			} else if len(lg.Address) == 20 {
				copy(addr20[:], lg.Address)
			} else {
				continue
			}
			topics := make([][32]byte, len(lg.Topics))
			for j, tp := range lg.Topics {
				topics[j] = tp
			}
			dst = append(dst, state.StoredLog{
				TxIndex:  txIndex,
				TxHash:   txHash,
				LogIndex: uint32(len(dst)),
				Address:  addr20,
				Topics:   topics,
				Data:     append([]byte(nil), lg.Data...),
			})
		}
	}
	return dst
}
