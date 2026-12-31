package actuator

import (
	"bytes"
	"errors"
	"math"
	"slices"

	"github.com/holiman/uint256"

	"github.com/Redchar1992/go-tron/internal/consensus"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

// A single TVM transaction cannot span reward cycles. The first successful
// vote or withdrawal settles the opening votes. Later actions replace this
// value without modifying snapshots already held by enclosing CALL frames.
type vmVoteState struct {
	allowance, lastWithdraw int64
	votes                   *core.Votes // nil if the transaction only withdrew rewards
	advance                 bool
	cycle                   int64
	snapshot                *state.AccountVote // nil if the opening vote list was empty
}

func (s *vmExecutionState) TVMVoteEnergyAdjustment() (bool, error) {
	on, err := s.flag("ALLOW_ENERGY_ADJUSTMENT", false)
	if err != nil {
		return false, s.failInput("VOTEWITNESS energy", err)
	}
	return on, nil
}

// A real missing witness is a validation failure. Corrupt, mismatched or
// unavailable state must stop the transaction, even through a caught CALL.
func (s *vmExecutionState) voteWitnessRecord(addr []byte) (*core.Witness, error) {
	w, err := s.st.Witnesses.Get(addr)
	if errors.Is(err, db.ErrNotFound) && s.provider == nil {
		return nil, nil
	}
	if err == nil && !bytes.Equal(w.GetAddress(), addr) {
		err = errors.New("witness address mismatch")
	}
	if err != nil {
		return nil, s.failInput("TVM witness", err)
	}
	return w, nil
}

func (s *vmExecutionState) voteAccount(addr []byte) (*core.Account, error) {
	var a *core.Account
	err := s.withStagedStake(func(st *state.State) error {
		var err error
		a, err = st.Accounts.Get(addr)
		return err
	})
	if pending := s.dirty[string(addr)]; a != nil && pending != nil && pending.voting != nil && pending.voting.votes != nil {
		a.Votes = pending.voting.votes.NewVotes
	}
	if errors.Is(err, db.ErrNotFound) && s.provider == nil {
		// CREATE/CREATE2 can run native operations during initialization.
		if pending := s.dirty[string(addr)]; pending != nil && pending.exists && pending.balDirty && pending.balanceErr == nil {
			return &core.Account{Address: addr, Type: core.AccountType_Contract}, nil
		}
		return nil, nil
	}
	if err == nil && !bytes.Equal(a.GetAddress(), addr) {
		err = errors.New("voter address mismatch")
	}
	if err != nil {
		return nil, s.failInput("TVM voter", err)
	}
	return a, nil
}

func openingVotes(owner *core.Account) vmVoteState {
	return vmVoteState{allowance: owner.GetAllowance(), lastWithdraw: owner.GetLatestWithdrawTime()}
}

// VoteRewardUtil.withdrawReward always uses the Vi index, including for
// the saved vote set at the first cycle of a two-part reward interval.
func (s *vmExecutionState) settleVotes(owner *core.Account) (vmVoteState, error) {
	// VoteRewardUtil.withdrawReward is a no-op even when called by a
	// processor enabled independently of the TVM vote opcodes.
	if enabled, err := s.TVMVoteEnabled(); err != nil || !enabled {
		return openingVotes(owner), err
	}
	addr := owner.GetAddress()
	a := s.load(addr)
	if a.voting != nil {
		return *a.voting, nil
	}
	v := openingVotes(owner)
	if a.balanceErr != nil {
		return v, a.balanceErr
	}
	begin, err := s.st.Delegation.GetBeginCycle(addr)
	if err != nil {
		return v, err
	}
	cycle, ok, err := s.st.Properties.GetInt64([]byte("CURRENT_CYCLE_NUMBER"))
	if err != nil {
		return v, err
	}
	if !ok && s.st.DB.IsCheckpointView() {
		return v, errors.New("missing CURRENT_CYCLE_NUMBER")
	}
	if begin < 0 || cycle < 0 || cycle == math.MaxInt64 {
		return v, errors.New("invalid TVM reward cycle")
	}
	if begin > cycle {
		return v, nil
	}
	if begin == cycle {
		av, err := s.st.Delegation.GetAccountVote(begin, addr)
		if err != nil || av != nil {
			return v, err
		}
	}
	v.allowance, err = rewardBalanceOf(s.st, addr, owner, computeViReward)
	if err != nil {
		return v, err
	}
	v.advance, v.cycle = true, cycle
	if len(owner.GetVotes()) != 0 {
		v.snapshot = snapshotFromAccount(owner)
	}
	return v, nil
}

func (v *vmVoteState) flush(st *state.State, acct *core.Account) error {
	addr := acct.GetAddress()
	acct.Allowance, acct.LatestWithdrawTime = v.allowance, v.lastWithdraw
	if v.votes != nil {
		acct.Votes = v.votes.NewVotes
		if err := st.Votes.Put(v.votes); err != nil {
			return err
		}
	}
	if !v.advance {
		return nil
	}
	if v.snapshot == nil {
		return st.Delegation.SetBeginCycle(addr, v.cycle+1)
	}
	if err := st.Delegation.SetBeginCycle(addr, v.cycle); err != nil {
		return err
	}
	if err := st.Delegation.SetEndCycle(addr, v.cycle+1); err != nil {
		return err
	}
	return st.Delegation.SetAccountVote(v.cycle, addr, v.snapshot)
}

func (s *vmExecutionState) TVMWithdrawReward(addr []byte, nowMS int64) (int64, error) {
	if enabled, err := s.TVMVoteEnabled(); err != nil || !enabled {
		return 0, err
	}
	if s.ctx != nil && s.ctx.Block.IsGenesisWitness != nil {
		if s.ctx.Block.IsGenesisWitness(addr) {
			return 0, nil
		}
	} else {
		// Manager.initWitness registers every guard. Removing genesis vote
		// power does not remove the witness. For a registered witness we
		// need the actual genesis list, never an active-schedule guess.
		w, err := s.voteWitnessRecord(addr)
		if err != nil {
			return 0, err
		}
		if w != nil {
			return 0, s.failInput("WITHDRAWREWARD", errors.New("missing genesis witness list for a registered witness"))
		}
	}
	owner, err := s.voteAccount(addr)
	if err != nil {
		return 0, err
	}
	if owner == nil {
		return 0, s.failInput("WITHDRAWREWARD", db.ErrNotFound)
	}
	v, err := s.settleVotes(owner)
	if err != nil {
		return 0, s.failInput("WITHDRAWREWARD", err)
	}
	a := s.load(addr)
	payout := max(v.allowance, 0)
	if payout > 0 {
		// An overflowing native credit rejects the entire operation,
		// including any settlement it would have made.
		if balance := a.balanceWord(); !balance.IsUint64() || balance.Uint64() > uint64(math.MaxInt64-payout) {
			return 0, nil
		}
		s.AddBalance(addr, uint256.NewInt(uint64(payout)))
		v.allowance, v.lastWithdraw = 0, nowMS
	}
	a.voting = &v
	return payout, nil
}

func (s *vmExecutionState) TVMVoteWitness(addr []byte, votes []tvm.WitnessVote) (bool, error) {
	if len(votes) > tvm.MaxVoteNumber {
		return false, nil
	}
	owner, err := s.voteAccount(addr)
	if err != nil {
		return false, err
	}
	if owner == nil {
		return false, s.failInput("VOTEWITNESS", db.ErrNotFound)
	}
	var total int64
	merged := make([]*core.Vote, 0, len(votes))
	byAddress := make(map[string]*core.Vote, len(votes))
	for _, vote := range votes {
		w, err := s.voteWitnessRecord(vote.Address)
		if err != nil {
			return false, err
		}
		if w == nil || vote.Count < 0 || vote.Count > math.MaxInt64/trxPrecision-total {
			return false, nil
		}
		if vote.Count == 0 {
			continue
		}
		total += vote.Count
		key := string(vote.Address)
		entry := byAddress[key]
		if entry == nil {
			entry = &core.Vote{VoteAddress: bytes.Clone(vote.Address)}
			byAddress[key] = entry
			merged = append(merged, entry)
		}
		entry.VoteCount += vote.Count
	}
	v, err := s.settleVotes(owner)
	if err != nil {
		return false, s.failInput("VOTEWITNESS", err)
	}
	optimize, err := s.optimizeVotePowerState()
	if err != nil {
		return false, err
	}
	initialized := optimize && initializeOldTronPower(owner)
	power, err := s.votePower(owner)
	if err != nil {
		return false, err
	}
	if total*trxPrecision > power {
		return false, nil
	}
	if err := orderWitnessVotes(merged); err != nil {
		return false, s.failInput("VOTEWITNESS", err)
	}
	if err := s.replaceVotes(owner, &v, merged); err != nil {
		return false, err
	}
	if initialized {
		s.stageResourceChange(owner, nil, nil, 0, 0)
	}
	s.load(addr).voting = &v
	return true, nil
}

func initializeOldTronPower(owner *core.Account) bool {
	if owner.OldTronPower != 0 {
		return false
	}
	owner.OldTronPower = tronPower(owner)
	if owner.OldTronPower == 0 {
		owner.OldTronPower = -1
	}
	return true
}

func (s *vmExecutionState) replaceVotes(owner *core.Account, v *vmVoteState, merged []*core.Vote) error {
	addr := owner.Address
	var err error
	// A re-vote must replace only NewVotes. Preserve the maintenance
	// baseline even if this is the second vote in one contract call.
	prev := v.votes
	if prev == nil {
		prev, err = s.st.Votes.Get(addr)
		if errors.Is(err, db.ErrNotFound) && s.provider == nil {
			prev = &core.Votes{Address: bytes.Clone(addr), OldVotes: cloneVotes(owner.GetVotes())}
		} else if err != nil {
			return s.failInput("VOTEWITNESS history", err)
		}
		if !bytes.Equal(prev.GetAddress(), addr) {
			return s.failInput("VOTEWITNESS", errors.New("pending vote address mismatch"))
		}
	}
	v.votes = &core.Votes{Address: prev.Address, OldVotes: prev.OldVotes, NewVotes: merged}
	return nil
}

// VoteWitnessProcessor emits HashMap<ByteString,Long>.entrySet() order.
// Reproduce the default Java table growth, then walk buckets in order,
// preserving first-insertion order within each linked list.
func orderWitnessVotes(votes []*core.Vote) error {
	hash := func(v *core.Vote) uint32 {
		h := uint32(consensus.ByteStringHash(v.VoteAddress))
		return h ^ (h >> 16)
	}
	capacity := uint32(16)
	for i, v := range votes {
		bucket := hash(v) & (capacity - 1)
		collisions := 0
		for _, old := range votes[:i] {
			if hash(old)&(capacity-1) == bucket {
				collisions++
			}
		}
		if collisions >= 8 && capacity >= 64 {
			// Tree bins can depend on JVM object identity. Do not publish
			// an invented order for a pathological collision set.
			return errors.New("unsupported Java tree bucket in vote list")
		}
		if collisions >= 8 || i+1 > int(capacity)*3/4 {
			capacity *= 2
		}
	}
	slices.SortStableFunc(votes, func(a, b *core.Vote) int {
		return int(hash(a)&(capacity-1)) - int(hash(b)&(capacity-1))
	})
	return nil
}

func (s *vmExecutionState) TVMWitnessVotes(addr []byte) (int64, bool, error) {
	w, err := s.voteWitnessRecord(addr)
	return w.GetVoteCount(), w != nil, err
}

// A nil witness requests all votes used by this account. A pending cast
// is visible to subsequent calls before maintenance updates witness totals.
func (s *vmExecutionState) TVMVotes(addr, witness []byte) (int64, error) {
	var votes []*core.Vote
	if a := s.dirty[string(addr)]; a != nil && a.voting != nil && a.voting.votes != nil {
		votes = a.voting.votes.NewVotes
	} else {
		acct, err := s.voteAccount(addr)
		if err != nil {
			return 0, err
		}
		votes = acct.GetVotes()
	}
	var total int64
	for _, v := range votes {
		if witness == nil || bytes.Equal(v.VoteAddress, witness) {
			total += v.VoteCount
		}
	}
	return total, nil
}
