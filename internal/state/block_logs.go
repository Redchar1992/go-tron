package state

import (
	"encoding/binary"
	"encoding/json"
	"errors"

	"github.com/Redchar1992/go-tron/internal/db"
)

var blockLogsPrefix = []byte("l/")

// StoredLog is a single non-reverted EVM/TVM log emitted during a block.
type StoredLog struct {
	TxIndex  uint32     `json:"txIndex"`
	TxHash   [32]byte   `json:"txHash"`
	LogIndex uint32     `json:"logIndex"`
	Address  [20]byte   `json:"address"`
	Topics   [][32]byte `json:"topics"`
	Data     []byte     `json:"data,omitempty"`
}

// BlockLogStore persists non-reverted VM logs keyed by canonical block height
// inside the revocable DB so fork rollbacks automatically discard reverted logs.
type BlockLogStore struct{ db *db.Database }

func blockLogKey(height int64) []byte {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(height))
	return nsKey(blockLogsPrefix, buf[:])
}

func (s *BlockLogStore) Put(height int64, logs []StoredLog) error {
	if len(logs) == 0 {
		return nil
	}
	b, err := json.Marshal(logs)
	if err != nil {
		return err
	}
	return s.db.Put(blockLogKey(height), b)
}

func (s *BlockLogStore) Get(height int64) ([]StoredLog, error) {
	b, err := s.db.Get(blockLogKey(height))
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []StoredLog
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}
