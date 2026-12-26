package actuator

import (
	"bytes"
	"fmt"
	"math"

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

// StandbyRanking caches the immutable top-127 standby witness vote ranking for
// a single maintenance cycle (witness VoteCounts only change at RunMaintenance).
type StandbyRanking struct {
	Cycle      int64
	Optimized  bool
	Candidates int
	Ranked     []StandbyWitness
	TotalVotes int64
}

type StandbyWitness struct {
	Address   []byte
	VoteCount int64
}

// ComputeStandbyRanking ranks all candidates with positive votes for a cycle,
// matching v37 WitnessStore.getWitnessStandby.
func ComputeStandbyRanking(st *state.State, cycle int64, optimized bool) (*StandbyRanking, error) {
	var ranked []*core.Witness
	candidates := 0
	err := st.Witnesses.Each(func(w *core.Witness) error {
		candidates++
		if w.VoteCount > 0 {
			ranked = append(ranked, w)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	consensus.SortNativeWitnesses(ranked, optimized)
	n := min(len(ranked), consensus.MaxStandbyWitnesses)
	ranked = ranked[:n]
	out := &StandbyRanking{
		Cycle:      cycle,
		Optimized:  optimized,
		Candidates: candidates,
		Ranked:     make([]StandbyWitness, 0, n),
	}
	for _, w := range ranked {
		if w.VoteCount > math.MaxInt64-out.TotalVotes {
			return nil, fmt.Errorf("standby vote sum overflow")
		}
		out.TotalVotes += w.VoteCount
		out.Ranked = append(out.Ranked, StandbyWitness{
			Address:   append([]byte(nil), w.Address...),
			VoteCount: w.VoteCount,
		})
	}
	return out, nil
}

// SettleCheckpointRewards runs inside the block's revocable session, after
// transactions and before maintenance. The strict fee ledger excludes fee pools.
func SettleCheckpointRewards(st *state.State, producer []byte, optimized bool) (*CheckpointRewards, error) {
	return settleCheckpointRewards(st, producer, optimized, nil)
}

// SettleCheckpointRewardsWithRanking settles producer + top-127 standby rewards
// using a caller-maintained per-cycle StandbyRanking cache (invalidated on
// maintenance and fork switches).
func SettleCheckpointRewardsWithRanking(st *state.State, producer []byte, ranking *StandbyRanking) (*CheckpointRewards, error) {
	if ranking == nil {
		return nil, fmt.Errorf("nil standby ranking")
	}
	return settleCheckpointRewards(st, producer, ranking.Optimized, ranking)
}

func settleCheckpointRewards(st *state.State, producer []byte, optimized bool, ranking *StandbyRanking) (*CheckpointRewards, error) {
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

	if ranking == nil || ranking.Cycle != r.Cycle || ranking.Optimized != optimized {
		ranking, err = ComputeStandbyRanking(st, r.Cycle, optimized)
		if err != nil {
			return nil, err
		}
	}
	r.Candidates = ranking.Candidates
	r.Standby = len(ranking.Ranked)
	r.Votes = ranking.TotalVotes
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
	for _, sw := range ranking.Ranked {
		share := int64(float64(sw.VoteCount) * perVote)
		if err = r.split(st, sw.Address, share); err != nil {
			return nil, err
		}
		r.StandbyPaidSun += share
	}
	return r, nil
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
