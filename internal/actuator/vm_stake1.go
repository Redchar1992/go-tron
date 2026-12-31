package actuator

import (
	"bytes"
	"errors"

	"github.com/holiman/uint256"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// The VM processors store a delegated row even when its last stake is
// released. They do not maintain the native actuator's delegation index.
func (s *vmExecutionState) delegatedV1(from, to []byte) (*core.DelegatedResource, error) {
	var dr *core.DelegatedResource
	err := s.withStagedStake(func(st *state.State) error {
		var err error
		dr, err = st.Delegated.Get(from, to)
		if errors.Is(err, db.ErrNotFound) {
			dr = &core.DelegatedResource{From: from, To: to}
			return nil
		}
		return err
	})
	if err != nil {
		return nil, s.failInput("TVM delegated stake", err)
	}
	return dr, nil
}

func changeDelegationV1(a, b *core.Account, dr *core.DelegatedResource, kind byte, delta, expires int64) {
	if kind == 0 {
		dr.FrozenBalanceForBandwidth += delta
		dr.ExpireTimeForBandwidth = expires
		a.DelegatedFrozenBalanceForBandwidth += delta
		if b != nil {
			b.AcquiredDelegatedFrozenBalanceForBandwidth = max(0, b.AcquiredDelegatedFrozenBalanceForBandwidth+delta)
		}
	} else {
		dr.FrozenBalanceForEnergy += delta
		dr.ExpireTimeForEnergy = expires
		addDelegatedEnergy(a, delta)
		if b != nil {
			setAcquiredDelegatedEnergy(b, max(0, acquiredDelegatedEnergy(b)+delta))
		}
	}
}

func (s *vmExecutionState) TVMFreezeBalance(owner, to []byte, amount int64, kind byte) (bool, error) {
	if amount < trxPrecision || kind > 1 {
		return false, nil
	}
	a, err := s.voteAccount(owner)
	if err != nil {
		return false, err
	}
	value := uint256.NewInt(uint64(amount))
	if a == nil || len(a.Frozen) > 1 || s.TVMSpendableBalance(owner).Lt(value) {
		return false, nil
	}
	now, err := s.st.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return false, s.failInput("FREEZE", err)
	}
	days, err := s.st.Properties.MinFrozenTime()
	if err != nil {
		return false, s.failInput("FREEZE", err)
	}
	expires := now + days*frozenPeriodMs
	optimize, err := s.optimizeVotePowerState()
	if err != nil {
		return false, err
	}
	if optimize {
		initializeOldTronPower(a)
	}
	var b *core.Account
	var dr *core.DelegatedResource
	if !bytes.Equal(owner, to) {
		b, err = s.voteAccount(to)
		if err != nil {
			return false, err
		}
		if b.GetType() == core.AccountType_Contract {
			return false, nil
		}
		dr, err = s.delegatedV1(owner, to)
		if err != nil {
			return false, err
		}
		if b == nil {
			b = NewVMNormalAccount(s.st, to)
			s.CreateAccount(to)
		}
		changeDelegationV1(a, b, dr, kind, amount, expires)
	} else if kind == 0 {
		a.Frozen = []*core.Account_Frozen{{FrozenBalance: sumFrozen(a) + amount, ExpireTime: expires}}
	} else {
		ensureResource(a)
		a.AccountResource.FrozenBalanceForEnergy = &core.Account_Frozen{FrozenBalance: energyFrozen(a) + amount, ExpireTime: expires}
	}
	s.SubBalance(owner, value)
	s.stageResourceChange(a, b, dr, core.ResourceCode(kind), amount/trxPrecision)
	return true, nil
}

func (s *vmExecutionState) TVMFreezeExpireTime(owner, to []byte, kind byte) (int64, error) {
	var amount, expires int64
	if !bytes.Equal(owner, to) {
		dr, err := s.delegatedV1(owner, to)
		if err != nil {
			return 0, err
		}
		amount, expires = dr.FrozenBalanceForBandwidth, dr.ExpireTimeForBandwidth
		if kind == 1 {
			amount, expires = dr.FrozenBalanceForEnergy, dr.ExpireTimeForEnergy
		}
	} else {
		a, err := s.voteAccount(owner)
		if err != nil {
			return 0, err
		}
		var f *core.Account_Frozen
		if kind == 1 {
			f = a.GetAccountResource().GetFrozenBalanceForEnergy()
		} else if len(a.GetFrozen()) > 0 {
			f = a.Frozen[0]
		}
		amount, expires = f.GetFrozenBalance(), f.GetExpireTime()
	}
	if amount == 0 || kind > 1 {
		return 0, nil
	}
	return expires, nil
}

func (s *vmExecutionState) TVMUnfreezeBalance(owner, to []byte, kind byte) (bool, error) {
	a, err := s.voteAccount(owner)
	if err != nil || a == nil || kind > 1 {
		return false, err
	}
	now, err := s.st.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return false, s.failInput("UNFREEZE", err)
	}
	var b *core.Account
	var dr *core.DelegatedResource
	var amount int64
	var remaining []*core.Account_Frozen
	if !bytes.Equal(owner, to) {
		dr, err = s.delegatedV1(owner, to)
		if err != nil {
			return false, err
		}
		amount = dr.FrozenBalanceForBandwidth
		expires := dr.ExpireTimeForBandwidth
		if kind == 1 {
			amount, expires = dr.FrozenBalanceForEnergy, dr.ExpireTimeForEnergy
		}
		if amount <= 0 || expires > now {
			return false, nil
		}
		b, err = s.voteAccount(to)
		if err != nil {
			return false, err
		}
	} else if kind == 0 {
		for _, f := range a.Frozen {
			if f.ExpireTime <= now {
				amount += f.FrozenBalance
			} else {
				remaining = append(remaining, f)
			}
		}
		if len(remaining) == len(a.Frozen) {
			return false, nil
		}
	} else {
		amount = energyFrozen(a)
		if amount <= 0 || a.AccountResource.FrozenBalanceForEnergy.ExpireTime > now {
			return false, nil
		}
	}

	// TIP-944 settles even retained votes using the pre-unfreeze account.
	optimize, err := s.optimizeVotePowerState()
	if err != nil {
		return false, err
	}
	vote, err := s.TVMVoteEnabled()
	if err != nil {
		return false, err
	}
	var v vmVoteState
	var v2 bool
	if optimize && vote {
		v, err = s.settleVotes(a)
		if err != nil {
			return false, s.failInput("UNFREEZE rewards", err)
		}
	}
	if optimize {
		initializeOldTronPower(a)
		v2, err = s.TVMFreezeV2()
		if err != nil {
			return false, err
		}
	}
	if dr != nil {
		changeDelegationV1(a, b, dr, kind, -amount, 0)
	} else if kind == 0 {
		a.Frozen = remaining
	} else {
		a.AccountResource.FrozenBalanceForEnergy = nil
	}

	clearVotes := optimize && v2 && a.OldTronPower != -1
	if !v2 && len(a.Votes) > 0 {
		var used int64
		for _, entry := range a.Votes {
			used += entry.VoteCount
		}
		clearVotes = vote && tronPower(a) < used*trxPrecision
		if clearVotes && !optimize {
			v, err = s.settleVotes(a)
			if err != nil {
				return false, s.failInput("UNFREEZE rewards", err)
			}
		}
	}
	if clearVotes {
		// UnfreezeBalanceProcessor clears legacy votes under TIP-944 + V2
		// even when VoteRewardUtil is disabled. Preserve reward fields.
		if !vote {
			v = openingVotes(a)
		}
		if err := s.replaceVotes(a, &v, nil); err != nil {
			return false, err
		}
	}
	if optimize {
		a.OldTronPower = -1
	}
	if (optimize && vote) || clearVotes {
		s.load(owner).voting = &v
	}
	s.AddBalance(owner, uint256.NewInt(uint64(amount)))
	s.stageResourceChange(a, b, dr, core.ResourceCode(kind), -amount/trxPrecision)
	return true, nil
}
