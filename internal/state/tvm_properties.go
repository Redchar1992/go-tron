package state

func (s *PropertyStore) AllowTVMVotePowerOptimization() (bool, error) {
	v, err := s.getOr([]byte("ALLOW_TVM_VOTE_POWER_OPTIMIZATION"), 0)
	return v == 1, err
}

func (s *PropertyStore) AllowOptimizeTVMStorage() (bool, error) {
	v, err := s.getOr([]byte("ALLOW_OPTIMIZE_TVM_STORAGE"), 0)
	return v == 1, err
}

func (s *PropertyStore) AllowOptimizeTVMStorageKey() (bool, error) {
	v, err := s.getOr([]byte("ALLOW_OPTIMIZE_TVM_STORAGE_KEY"), 0)
	return v == 1, err
}

// AllowTVMStorageOptimization mirrors DynamicPropertiesStore.allowTvmStorageOptimization.
func (s *PropertyStore) AllowTVMStorageOptimization() (bool, error) {
	on, err := s.AllowOptimizeTVMStorage()
	if on || err != nil {
		return on, err
	}
	return s.AllowOptimizeTVMStorageKey()
}
