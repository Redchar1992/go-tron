package actuator

import (
	"bytes"
	"fmt"
	"math"
	"sort"

	"github.com/Redchar1992/go-tron/internal/consensus"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// Same supported SUN range as the pinned proposal audit. Reject malformed
// budgets before the JVM double conversion or accumulating any deltas.
const maxCheckpointPay int64 = 100_000_000_000

// CheckpointRewards is a delta, not a claim about the opening balances.
// Producer and standby overlap: each payment is split and truncated separately.
type CheckpointRewards struct {
	Delegated        bool  `json:"delegated"`
	Optimized        bool  `json:"optimized"`
	Cycle            int64 `json:"cycle"`
	Candidates       int   `json:"candidates"`
	Standby          int   `json:"standby"`
	Votes            int64 `json:"votes"`
	ProducerSun      int64 `json:"producerSun"`
	StandbyBudgetSun int64 `json:"standbyBudgetSun"`
	StandbyPaidSun   int64 `json:"standbyPaidSun"`
	AllowanceSun     int64 `json:"allowanceSun"`
	VoterSun         int64 `json:"voterSun"`
}

// SettleCheckpointRewards runs inside the block's revocable session, after
// transactions and before maintenance. The strict fee ledger excludes fee pools.
func SettleCheckpointRewards(st *state.State, producer []byte, optimized bool) (*CheckpointRewards, error) {
	read := st.Properties.RequireInt64
	flag, err := read("CHANGE_DELEGATION")
	if err != nil {
		return nil, err
	}
	if flag != 0 && flag != 1 {
		return nil, fmt.Errorf("invalid CHANGE_DELEGATION %d", flag)
	}
	amount, err := read("WITNESS_PAY_PER_BLOCK")
	if err != nil {
		return nil, err
	}
	if amount < 0 || amount > maxCheckpointPay {
		return nil, fmt.Errorf("invalid WITNESS_PAY_PER_BLOCK %d", amount)
	}
	r := &CheckpointRewards{Delegated: flag == 1, Optimized: optimized, ProducerSun: amount}
	if !r.Delegated {
		if err := creditCheckpointAllowance(st, producer, amount); err != nil {
			return nil, err
		}
		r.AllowanceSun = amount
		return r, nil
	}
	if r.Cycle, err = read("CURRENT_CYCLE_NUMBER"); err != nil {
		return nil, err
	}
	if r.Cycle < 0 {
		return nil, fmt.Errorf("invalid CURRENT_CYCLE_NUMBER %d", r.Cycle)
	}
	w, err := st.Witnesses.Get(producer)
	if err != nil {
		return nil, fmt.Errorf("producer witness %x: %w", producer, err)
	}
	if !bytes.Equal(producer, w.Address) {
		return nil, fmt.Errorf("producer witness address mismatch")
	}
	if err = r.split(st, producer, amount); err != nil {
		return nil, err
	}

	// v37 WitnessStore.getWitnessStandby ranks ALL candidates, not just the
	// active schedule. Filtering nonpositive votes first gives the same top set.
	var ranked []*core.Witness
	err = st.Witnesses.Each(func(w *core.Witness) error {
		r.Candidates++
		if w.VoteCount > 0 {
			ranked = append(ranked, w)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if a.VoteCount != b.VoteCount {
			return a.VoteCount > b.VoteCount
		}
		if optimized {
			return bytes.Compare(a.Address, b.Address) > 0
		}
		return byteStringHash(a.Address) > byteStringHash(b.Address)
	})
	r.Standby = min(len(ranked), consensus.MaxStandbyWitnesses)
	ranked = ranked[:r.Standby]
	for _, w := range ranked {
		if w.VoteCount > math.MaxInt64-r.Votes {
			return nil, fmt.Errorf("standby vote sum overflow")
		}
		r.Votes += w.VoteCount
	}
	if r.Votes == 0 {
		return r, nil
	}
	if r.StandbyBudgetSun, err = read("WITNESS_127_PAY_PER_BLOCK"); err != nil {
		return nil, err
	}
	if r.StandbyBudgetSun < 0 || r.StandbyBudgetSun > maxCheckpointPay {
		return nil, fmt.Errorf("invalid WITNESS_127_PAY_PER_BLOCK %d", r.StandbyBudgetSun)
	}
	// Preserve the JVM double division before multiplication (no dust sweep).
	perVote := float64(r.StandbyBudgetSun) / float64(r.Votes)
	for _, w := range ranked {
		share := int64(float64(w.VoteCount) * perVote)
		if err = r.split(st, w.Address, share); err != nil {
			return nil, err
		}
		r.StandbyPaidSun += share
	}
	return r, nil
}

// Java protobuf ByteString.hashCode uses signed bytes and int32 wraparound.
func byteStringHash(addr []byte) int32 {
	h := int32(len(addr))
	for _, b := range addr {
		h = 31*h + int32(int8(b))
	}
	if h == 0 {
		return 1
	}
	return h
}

func (r *CheckpointRewards) split(st *state.State, addr []byte, amount int64) error {
	pct, err := st.Delegation.GetBrokerageAt(r.Cycle, addr)
	if err != nil {
		return err
	}
	if pct < 0 || pct > 100 {
		return fmt.Errorf("invalid brokerage %d for %x", pct, addr)
	}
	allowance := rewardBrokerage(pct, amount)
	voters := amount - allowance
	stock, err := st.Delegation.GetReward(r.Cycle, addr)
	if err != nil {
		return err
	}
	if stock < 0 || stock > math.MaxInt64-voters {
		return fmt.Errorf("invalid reward stock for %x", addr)
	}
	// DelegationStore.addReward writes even a zero share.
	if err = st.Delegation.AddReward(r.Cycle, addr, voters); err != nil {
		return err
	}
	if allowance > 0 {
		if err = creditCheckpointAllowance(st, addr, allowance); err != nil {
			return err
		}
	}
	r.AllowanceSun += allowance
	r.VoterSun += voters
	return nil
}

func creditCheckpointAllowance(st *state.State, addr []byte, sun int64) error {
	a, err := st.Accounts.Get(addr)
	if err != nil {
		return fmt.Errorf("witness account %x: %w", addr, err)
	}
	if !bytes.Equal(a.Address, addr) || a.Allowance < 0 || a.Allowance > math.MaxInt64-sun {
		return fmt.Errorf("invalid witness account or allowance %x", addr)
	}
	a.Allowance += sun
	return st.Accounts.Put(a)
}
