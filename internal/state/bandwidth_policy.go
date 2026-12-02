package state

// Unlike CREATE_ACCOUNT_FEE (fallback bandwidth burn), the system charge is
// payable even when staked bandwidth covers the activation.
func (s *PropertyStore) CreateAccountSystemFee() (int64, error) {
	return s.getOr([]byte("CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT"), 0)
}

func (s *PropertyStore) CreateAccountBandwidthRate() (int64, error) {
	return s.getOr([]byte("CREATE_NEW_ACCOUNT_BANDWIDTH_RATE"), 1)
}
