package state

import "fmt"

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
	return s.forkPassed(27, forkClock{now: now, interval: interval})
}

// TVM fork votes are independent of proposal values and the incoming header.
func (s *PropertyStore) TVMSelfDestructChecks() (bool, error) {
	return s.tvmForkPassed(37) // VERSION_4_8_2_2
}

func (s *PropertyStore) TVMLegacyAliasCheck() (bool, error) {
	return s.tvmForkPassed(38) // VERSION_4_8_2_3
}

func (s *PropertyStore) tvmForkPassed(version int) (bool, error) {
	clock, err := s.forkClock(0)
	if err != nil {
		return false, err
	}
	return s.forkPassed(version, clock)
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
