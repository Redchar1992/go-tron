package block

import (
	"bytes"
	"errors"
	"fmt"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// RecentReference is the exact recent-block row Manager.updateRecentBlock writes.
// The high six height bytes and the first eight hash bytes are not part of its value.
func RecentReference(id []byte) (key, value []byte, err error) {
	if len(id) != HashLen {
		return nil, nil, errors.New("invalid recent block ID length")
	}
	return id[6:8], id[8:16], nil
}

// CheckTAPOS reads only the signed low two height bytes and eight hash bytes.
// ref_block_num is not the key. Lookups must refer to the parent branch, not the child.
func CheckTAPOS(raw *core.TransactionRaw, get func(key []byte) ([]byte, error)) error {
	key, hash := raw.GetRefBlockBytes(), raw.GetRefBlockHash()
	if len(key) != 2 || len(hash) != 8 {
		return fmt.Errorf("TAPOS: invalid reference lengths %d/%d", len(key), len(hash))
	}
	v, err := get(key)
	if err != nil {
		return fmt.Errorf("TAPOS: recent block %x: %w", key, err)
	}
	if !bytes.Equal(v, hash) {
		return fmt.Errorf("TAPOS: reference %x contains %x, transaction requires %x", key, v, hash)
	}
	return nil
}
