package state

import "fmt"

// Local chain configuration, not a java-tron governance property. Fresh private
// chains persist their own epoch; a mainnet mid-chain replay starts at zero,
// the actual genesis header time (not the time of block one).
var resourceGenesisTimeKey = []byte("gotron:resource-genesis-time-ms")

func (s *PropertyStore) ResourceGenesisTimestamp() (int64, error) {
	return s.getOr(resourceGenesisTimeKey, 0)
}

func (s *PropertyStore) SaveResourceGenesisTimestamp(ms int64) error {
	if ms < 0 {
		return fmt.Errorf("negative resource genesis timestamp %d", ms)
	}
	prior, ok, err := s.GetInt64(resourceGenesisTimeKey)
	if err != nil {
		return err
	}
	if ok {
		if prior != ms {
			return fmt.Errorf("resource genesis already set to %d, not %d", prior, ms)
		}
		return nil
	}
	return s.PutInt64(resourceGenesisTimeKey, ms)
}
