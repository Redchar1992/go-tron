package state

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"

	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/resource"
)

// Parameter.ForkBlockVersionEnum (v4.8.3). Zero entries are unassigned.
// ENERGY_LIMIT (5) uses a height instead of the witness count.
var forkRates = [...]int{
	5: 100, 6: 100, 7: 100, 8: 100, 9: 100, 10: 100, 16: 100,
	17: 80, 19: 80, 20: 80, 21: 80, 22: 80, 23: 80, 24: 80, 25: 80, 26: 80, 27: 80, 28: 80, 29: 80,
	30: 80, 31: 80, 32: 80, 33: 70, 34: 80, 35: 70, 36: 80, 37: 70, 38: 70, 39: 70, 40: 80,
}

func forkKey(version int) []byte {
	return nsKey(propertyPrefix, []byte("FORK_VERSION_"+strconv.Itoa(version)))
}

func (s *PropertyStore) forkVotes(version int) ([]byte, error) {
	v, err := s.db.Get(forkKey(version))
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(v) > 1024 {
		return nil, fmt.Errorf("oversized FORK_VERSION_%d", version)
	}
	return v, nil
}

type forkClock struct{ height, now, interval int64 }

func (s *PropertyStore) forkClock(height int64) (forkClock, error) {
	now, err := s.LatestBlockHeaderTimestamp()
	if err != nil {
		return forkClock{}, err
	}
	interval, err := s.MaintenanceTimeInterval()
	if err != nil {
		return forkClock{}, err
	}
	if interval <= 0 {
		return forkClock{}, fmt.Errorf("invalid MAINTENANCE_TIME_INTERVAL %d", interval)
	}
	return forkClock{height, now, interval}, nil
}

func (c forkClock) eligible(version int) bool {
	// now >= ceil(start / interval) * interval, without overflowing the product.
	const start = 1_596_780_000_000
	return version <= 16 || c.now/c.interval > (start-1)/c.interval
}

func (c forkClock) passed(version int, votes []byte) bool {
	if version == 5 {
		return c.height >= resource.MainnetEnergyLimitForkParent
	}
	return c.eligible(version) && len(votes) > 0 && bytes.Count(votes, []byte{1})*100 >= len(votes)*forkRates[version]
}

func (s *PropertyStore) forkPassed(version int, clock forkClock) (bool, error) {
	if !clock.eligible(version) {
		return false, nil
	}
	votes, err := s.forkVotes(version)
	return clock.passed(version, votes), err
}

// ResetForkVotes runs after election with the parent clock. Passed vectors
// remain intact even when the active schedule changes size.
func (s *PropertyStore) ResetForkVotes(parentHeight int64, size int) error {
	clock, err := s.forkClock(parentHeight)
	if err != nil {
		return err
	}
	for v, rate := range forkRates {
		if rate == 0 {
			continue
		}
		votes, err := s.forkVotes(v)
		if err != nil {
			return err
		}
		if votes != nil && !clock.passed(v, votes) {
			if err := s.db.Put(forkKey(v), make([]byte, size)); err != nil {
				return err
			}
		}
	}
	return nil
}

// UpdateForkVotes mirrors ForkController.update for an active producer
// above VERSION_NUMBER. The block clock has advanced before this call.
func (s *PropertyStore) UpdateForkVotes(height int64, version, slot, size int) error {
	if version < 5 || version >= len(forkRates) || forkRates[version] == 0 || slot < 0 || slot >= size {
		return nil
	}
	clock, err := s.forkClock(height)
	if err != nil {
		return err
	}
	// A lower version retracts this seat's outstanding higher votes.
	for v := version + 1; v < len(forkRates); v++ {
		if forkRates[v] == 0 {
			continue
		}
		votes, err := s.forkVotes(v)
		if err != nil {
			return err
		}
		if slot < len(votes) && votes[slot] != 0 && !clock.passed(v, votes) {
			votes[slot] = 0
			if err := s.db.Put(forkKey(v), votes); err != nil {
				return err
			}
		}
	}
	votes, err := s.forkVotes(version)
	if err != nil {
		return err
	}
	// pass() observes the persisted vector before this block's vote.
	// Only a subsequent block of that version promotes lower versions.
	if !clock.passed(version, votes) {
		if len(votes) != size {
			votes = make([]byte, size)
		}
		votes[slot] = 1
		return s.db.Put(forkKey(version), votes)
	}
	for v := 5; v < version; v++ {
		if forkRates[v] == 0 {
			continue
		}
		lower, err := s.forkVotes(v)
		if err != nil {
			return err
		}
		if clock.passed(v, lower) {
			continue
		}
		n := len(lower)
		if n == 0 {
			n = size
		}
		if err := s.db.Put(forkKey(v), bytes.Repeat([]byte{1}, n)); err != nil {
			return err
		}
	}
	return s.PutInt64([]byte("VERSION_NUMBER"), int64(version))
}
