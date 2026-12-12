package checkpoint

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

// Keep a corrupt store from growing an unbounded map, independent of the
// number of unrelated point reads in this block.
const maxNativeWitnesses = 100_000

// A few point lookups do not establish the standby set. Bind the complete
// enumeration to the exported native points without duplicating their values.
// As with the read set itself, this checks integrity, not source authenticity.
type witnessRange struct {
	Count  int    `json:"count"`
	SHA256 string `json:"sha256"`
}

func (s *Snapshot) scanWitnesses() ([]db.KVPair, error) {
	if s.portable && s.data.WitnessRange == nil {
		return nil, errors.New("missing complete native witness range")
	}
	if !s.portable && s.data.WitnessRange == nil {
		table, err := s.t.open("witness")
		if err != nil {
			return nil, err
		}
		it := table.NewIterator(nil, nil)
		defer it.Release()
		size, count := 0, 0
		for it.Next() {
			count++
			size += len(it.Key()) + len(it.Value())
			if len(it.Key()) != 21 || size > readSetLimit || count > maxNativeWitnesses {
				return nil, errors.New("invalid or excessive native witness range")
			}
			s.data.Points[rawKey("witness", it.Key())] = append([]byte{}, it.Value()...)
		}
		if err := it.Error(); err != nil {
			return nil, err
		}
	}
	var rows []db.KVPair
	for k, v := range s.data.Points {
		suffix, ok := strings.CutPrefix(k, "witness:")
		if !ok || v == nil {
			continue
		}
		if len(rows) >= maxNativeWitnesses {
			return nil, errors.New("excessive native witness range")
		}
		addr, e := hex.DecodeString(suffix)
		var w core.Witness
		if e != nil || len(addr) != 21 || addr[0] != 0x41 || k != rawKey("witness", addr) || proto.Unmarshal(v, &w) != nil || !bytes.Equal(addr, w.Address) {
			return nil, fmt.Errorf("invalid native witness key or capsule %q", k)
		}
		rows = append(rows, db.KVPair{Key: append([]byte("w/"), addr...), Value: bytes.Clone(v)})
	}
	if len(rows) == 0 {
		return nil, errors.New("empty native witness range")
	}
	sort.Slice(rows, func(i, j int) bool { return bytes.Compare(rows[i].Key, rows[j].Key) < 0 })
	hash := sha256.New()
	for _, row := range rows {
		hash.Write(row.Key[2:])
		digest := sha256.Sum256(row.Value)
		hash.Write(digest[:])
	}
	manifest := witnessRange{Count: len(rows), SHA256: hex.EncodeToString(hash.Sum(nil))}
	if s.data.WitnessRange != nil && *s.data.WitnessRange != manifest {
		return nil, errors.New("incomplete or modified native witness range")
	}
	s.data.WitnessRange = &manifest
	s.witnessesScanned = true
	return rows, nil
}
