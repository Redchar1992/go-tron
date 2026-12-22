package state

import "fmt"

// Unlike CREATE_ACCOUNT_FEE (fallback bandwidth burn), the system charge is
// payable even when staked bandwidth covers the activation.
func (s *PropertyStore) CreateAccountSystemFee() (int64, error) {
	return s.getOr([]byte("CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT"), 0)
}

func (s *PropertyStore) CreateAccountBandwidthRate() (int64, error) {
	return s.getOr([]byte("CREATE_NEW_ACCOUNT_BANDWIDTH_RATE"), 1)
}

// MaxCreateAccountTxSize is the v37 activation-transaction bound. A local
// unconfigured store uses CommonParameter's default. A strict checkpoint
// has no independently bound Java configuration to substitute for its row.
func (s *PropertyStore) MaxCreateAccountTxSize(strict bool) (int64, error) {
	const key = "MAX_CREATE_ACCOUNT_TX_SIZE"
	n, present, err := s.GetInt64([]byte(key))
	if err != nil {
		return 0, err
	}
	if !present {
		if strict {
			return 0, fmt.Errorf("checkpoint: missing %s", key)
		}
		return 1000, nil
	}
	// ProposalUtil admits only the inclusive [500, 10000] domain.
	if n < 500 || n > 10_000 {
		return 0, fmt.Errorf("invalid %s %d: want 500..10000", key, n)
	}
	return n, nil
}
