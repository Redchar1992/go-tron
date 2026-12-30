package state

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/db"
)

// AllowStrictECDSAValidation mirrors DynamicPropertiesStore. The property
// defaults to zero and only the exact value 1 enables TIP-935.
func (s *PropertyStore) AllowStrictECDSAValidation() (bool, error) {
	v, _, err := s.GetInt64([]byte("ALLOW_STRICT_ECDSA_VALIDATION"))
	return v == 1, err
}

// DuplicateSignaturesByAddress implements ForkController.pass(VERSION_4_7_1).
// The parent clock and persisted upgrade votes, not the running software
// or the incoming header version, select the duplicate-signature rule.
func (s *PropertyStore) DuplicateSignaturesByAddress() (bool, error) {
	const start = 1_596_780_000_000
	now, err := s.RequireInt64("LATEST_BLOCK_HEADER_TIMESTAMP")
	if err != nil {
		return false, err
	}
	interval, err := s.RequireInt64("MAINTENANCE_TIME_INTERVAL")
	if err != nil {
		return false, err
	}
	if interval <= 0 {
		return false, fmt.Errorf("invalid MAINTENANCE_TIME_INTERVAL %d", interval)
	}
	// now >= ceil(start / interval) * interval, without overflowing the product.
	if now/interval <= (start-1)/interval {
		return false, nil
	}
	votes, err := s.db.Get(nsKey(propertyPrefix, []byte("FORK_VERSION_27")))
	if errors.Is(err, db.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// ForkController compares against its 1024-byte VERSION_UPGRADE array.
	if len(votes) > 1024 {
		return false, errors.New("oversized FORK_VERSION_27")
	}
	return len(votes) > 0 && bytes.Count(votes, []byte{1})*100 >= len(votes)*80, nil
}

// DefaultActiveOperations supplies permission 2 at native creation with multisign
// enabled, or for the absent-account authorization fallback. It must not fill
// gaps in an existing account's active permissions.
func (s *PropertyStore) DefaultActiveOperations() ([]byte, error) {
	v, err := s.db.Get(nsKey(propertyPrefix, []byte("ACTIVE_DEFAULT_OPERATIONS")))
	if err != nil {
		return nil, fmt.Errorf("ACTIVE_DEFAULT_OPERATIONS: %w", err)
	}
	if len(v) != 32 {
		return nil, fmt.Errorf("ACTIVE_DEFAULT_OPERATIONS: invalid default operations length %d", len(v))
	}
	return v, nil
}
