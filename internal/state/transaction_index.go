package state

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// The native "trans" table is keyed by SHA256(transaction.raw_data), not by
// a Merkle leaf (which includes signatures and ret). In a confirmed block
// TransactionStore.put records the block height as an eight-byte Java long.
func TransactionIndexKey(id []byte) ([]byte, error) {
	if len(id) != 32 {
		return nil, errors.New("transaction index requires a 32-byte ID")
	}
	return nsKey([]byte("txi/"), id), nil
}
func (s *State) RequireUnseenTransaction(id []byte) error {
	k, e := TransactionIndexKey(id)
	if e != nil {
		return e
	}
	exists, e := s.DB.Has(k)
	if e != nil {
		return e
	}
	if exists {
		return fmt.Errorf("duplicate transaction %x", id)
	}
	return nil
}
func (s *State) IndexTransaction(n int64, id []byte) error {
	k, e := TransactionIndexKey(id)
	if e != nil {
		return e
	}
	if n < 0 {
		return errors.New("negative transaction inclusion height")
	}
	return s.DB.Put(k, binary.BigEndian.AppendUint64(nil, uint64(n)))
}

// RecentTransactionRow returns the two-byte native key and the exact JSON
// capsule used by Manager.updateRecentTransaction. Even the empty block writes
// an empty array; older bytes in the same ring slot are replaced, not appended.
func RecentTransactionRow(n int64, ids [][]byte) (slot, value []byte, err error) {
	if n < 0 {
		return nil, nil, errors.New("negative recent transaction height")
	}
	row := struct {
		Num int64    `json:"num"`
		IDs []string `json:"transactionIds"`
	}{n, make([]string, len(ids))}
	for i, id := range ids {
		if len(id) != 32 {
			return nil, nil, errors.New("recent transaction requires a 32-byte ID")
		}
		row.IDs[i] = hex.EncodeToString(id)
	}
	b, e := json.Marshal(row)
	return binary.BigEndian.AppendUint16(nil, uint16(n)), b, e
}
func RecentTransactionKey(slot []byte) []byte { return nsKey([]byte("rti/"), slot) }
func (s *State) SaveRecentTransactions(n int64, ids [][]byte) error {
	k, v, e := RecentTransactionRow(n, ids)
	if e != nil {
		return e
	}
	return s.DB.Put(RecentTransactionKey(k), v)
}
