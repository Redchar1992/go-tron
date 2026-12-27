package state

import (
	"encoding/binary"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

var exchangePrefix = []byte("ex2/")

// ExchangeStore persists Bancor core.Exchange pools keyed by big-endian 8-byte exchange_id
// (matching java-tron ExchangeV2Store / ByteArray.fromLong).
type ExchangeStore struct{ db *db.Database }

func exchangeKey(id int64) []byte {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(id))
	return nsKey(exchangePrefix, buf[:])
}

// Get returns the exchange with id, or db.ErrNotFound.
func (s *ExchangeStore) Get(id int64) (*core.Exchange, error) {
	b, err := s.db.Get(exchangeKey(id))
	if err != nil {
		return nil, err
	}
	ex := new(core.Exchange)
	if err := proto.Unmarshal(b, ex); err != nil {
		return nil, err
	}
	return ex, nil
}

// Put stores ex under its ExchangeId.
func (s *ExchangeStore) Put(ex *core.Exchange) error {
	b, err := marshal.Marshal(ex)
	if err != nil {
		return err
	}
	return s.db.Put(exchangeKey(ex.GetExchangeId()), b)
}
