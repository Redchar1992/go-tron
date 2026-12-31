package actuator

import (
	"bytes"
	"errors"
	"math"

	"github.com/holiman/uint256"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

// TVMSelfDestructCost mirrors java-tron EnergyCost.getSuicideCost3.
// Under ALLOW_TVM_SELFDESTRUCT_RESTRICTION (TIP-650 / EIP-6780), base cost is
// 5000 energy; creating a missing beneficiary adds 25000 energy.
func (s *vmExecutionState) TVMSelfDestructCost(beneficiary []byte) (uint64, error) {
	restricted, err := s.flag("ALLOW_TVM_SELFDESTRUCT_RESTRICTION", false)
	if err != nil {
		return 0, s.failInput("SELFDESTRUCT", err)
	}
	var cost uint64
	if restricted {
		cost = 5000
	}
	target, err := s.st.Accounts.Get(beneficiary)
	if err != nil {
		if !errors.Is(err, db.ErrNotFound) {
			return 0, s.failInput("SELFDESTRUCT beneficiary", err)
		}
		if d := s.dirty[string(beneficiary)]; d == nil || !d.exists {
			cost += 25000
		}
		return cost, nil
	}
	if !bytes.Equal(target.GetAddress(), beneficiary) {
		return 0, s.failInput("SELFDESTRUCT", errors.New("beneficiary address mismatch"))
	}
	return cost, nil
}

// VERSION_4_8_2_2 guards both FreezeBalanceV2 and suicide2. An
// out-of-time fault must cross all intervening CALL/CREATE frames.
func (s *vmExecutionState) checkSelfDestructed(addr []byte) error {
	if a := s.dirty[string(addr)]; a != nil && a.selfDestructed {
		passed, err := s.st.Properties.TVMSelfDestructChecks()
		if err != nil {
			return s.failInput("SELFDESTRUCT fork", err)
		}
		if passed {
			return tvm.ErrOutOfTime
		}
	}
	return nil
}

// TVMSelfDestruct returns the matured V2 amount for the extra internal transaction.
func (s *vmExecutionState) TVMSelfDestruct(owner, beneficiary []byte) (int64, error) {
	if s.provider != nil {
		return 0, s.failInput("SELFDESTRUCT", errors.New("not supported in read-only replay provider"))
	}
	restricted, err := s.flag("ALLOW_TVM_SELFDESTRUCT_RESTRICTION", false)
	if err != nil {
		return 0, s.failInput("SELFDESTRUCT", err)
	}
	a := s.load(owner)
	if a.balanceErr != nil {
		return 0, s.failInput("SELFDESTRUCT", a.balanceErr)
	}
	destroy := a.childMetadata != nil || !restricted || (s.ctx != nil && bytes.Equal(owner, s.root) && s.ctx.Contract.GetType() == core.Transaction_Contract_CreateSmartContract)
	if s.ctx != nil {
		s.blackHoleAddress = s.ctx.Block.BlackHoleAddress
	}
	withdrawn, err := s.suicideResources(owner, beneficiary, restricted, destroy)
	if err != nil {
		return 0, err
	}

	transferTokens, err := s.flag("ALLOW_TVM_TRANSFER_TRC10", s.config != nil && s.config.AllowTransferTrc10)
	if err != nil {
		return 0, s.failInput("SELFDESTRUCT", err)
	}
	self := bytes.Equal(owner, beneficiary)
	if self && destroy && transferTokens {
		if s.ctx == nil || len(s.ctx.Block.BlackHoleAddress) != 21 {
			return 0, s.failInput("SELFDESTRUCT", errors.New("missing genesis Blackhole address"))
		}
		beneficiary = s.ctx.Block.BlackHoleAddress
	}
	if !self || (destroy && transferTokens) {
		bal := a.balance
		if !bal.IsZero() {
			b := s.load(beneficiary)
			if b.balanceErr != nil {
				return 0, s.failInput("SELFDESTRUCT beneficiary", b.balanceErr)
			}
			b.balance.Add(&b.balance, &bal)
			b.balDirty = true
			b.exists = true
			a.balance.Clear()
			a.balDirty = true
		} else if !self {
			solidity059, err := s.flag("ALLOW_TVM_SOLIDITY_059", false)
			if err != nil {
				return 0, s.failInput("SELFDESTRUCT", err)
			}
			if solidity059 {
				b := s.load(beneficiary)
				if b.balanceErr != nil {
					return 0, s.failInput("SELFDESTRUCT beneficiary", b.balanceErr)
				}
				if !b.exists {
					// java-tron Program.suicide/suicide2 -> createAccountIfNotExist:
					// under ALLOW_TVM_SOLIDITY_059, SELFDESTRUCT materializes a missing
					// Normal beneficiary account even when the destroyed contract holds 0 TRX.
					b.exists = true
					b.balDirty = true
				}
			}
		}
		if transferTokens {
			if err := s.sweepTokens(owner, beneficiary, a, self); err != nil {
				return 0, err
			}
		}
	} else if destroy {
		if !a.balance.IsZero() {
			a.balance.Clear()
			a.balDirty = true
		}
	}

	a.selfDestructed = true
	if destroy {
		a.destroyChild = true
	}
	return withdrawn, nil
}

func (s *vmExecutionState) sweepTokens(owner, beneficiary []byte, a *vmAccount, self bool) error {
	// Sweep TRC10 AssetV2 balances in-memory so snapshots/reverts and subsequent
	// TOKENBALANCE/CALLTOKEN ops in the same transaction observe them immediately.
	if err := s.loadTokens(owner, a); err != nil {
		return s.failInput("SELFDESTRUCT tokens", err)
	}
	hasV2 := false
	for _, v := range a.tokens {
		if v > 0 {
			hasV2 = true
			break
		}
	}
	if hasV2 {
		b := s.load(beneficiary)
		if b.balanceErr != nil {
			return s.failInput("SELFDESTRUCT beneficiary", b.balanceErr)
		}
		if err := s.loadTokens(beneficiary, b); err != nil {
			return s.failInput("SELFDESTRUCT beneficiary tokens", err)
		}
		if !b.exists {
			b.exists = true
			b.balDirty = true
		}
		for id, v := range a.tokens {
			if v > 0 {
				b.tokens[id] += v
				b.tokensDirty = true
			}
		}
		clear(a.tokens)
		a.tokensDirty = true
	}
	if !self {
		a.sweptTo = bytes.Clone(beneficiary)
	}

	return nil
}

// Program.canSuicide[2] runs before reward settlement, even for a restricted
// self-beneficiary. A locked resource causes REVERT, not a native rejection.
func (s *vmExecutionState) suicideResources(owner, to []byte, restricted, destroy bool) (int64, error) {
	freeze, err := s.TVMStakingEnabled(tvm.FREEZE, 0)
	if err != nil {
		return 0, s.failInput("SELFDESTRUCT", err)
	}
	v2, err := s.TVMFreezeV2()
	if err != nil {
		return 0, err
	}
	vote, err := s.TVMVoteEnabled()
	if err != nil {
		return 0, err
	}
	if !freeze && !v2 && !vote {
		if restricted {
			return 0, s.checkSelfDestructed(to)
		}
		return 0, nil
	}
	a, err := s.voteAccount(owner)
	if err != nil {
		return 0, err
	}
	if a == nil {
		return 0, s.failInput("SELFDESTRUCT", db.ErrNotFound)
	}
	var now int64
	if v2 || (freeze && restricted) {
		now, err = s.st.Properties.LatestBlockHeaderTimestamp()
		if err != nil {
			return 0, s.failInput("SELFDESTRUCT", err)
		}
	}
	if freeze {
		if a.DelegatedFrozenBalanceForBandwidth != 0 || a.GetAccountResource().GetDelegatedFrozenBalanceForEnergy() != 0 {
			return 0, tvm.ErrSelfDestructLocked
		}
		if restricted {
			for _, f := range a.Frozen {
				if f.ExpireTime > now {
					return 0, tvm.ErrSelfDestructLocked
				}
			}
			if energyFrozen(a) > 0 && a.AccountResource.FrozenBalanceForEnergy.ExpireTime > now {
				return 0, tvm.ErrSelfDestructLocked
			}
		}
	}
	if v2 && (delegatedOutV2(a, 0) != 0 || delegatedOutV2(a, 1) != 0 || unfreezingV2Count(a, now) != 0) {
		return 0, tvm.ErrSelfDestructLocked
	}
	if restricted {
		if err := s.checkSelfDestructed(to); err != nil {
			return 0, err
		}
	}
	if bytes.Equal(owner, to) && !destroy {
		return 0, nil
	}
	optimize, err := s.optimizeVotePowerState()
	if err != nil {
		return 0, err
	}
	if vote {
		if err := s.withdrawRewardAndCancelVote(a, optimize); err != nil {
			return 0, err
		}
	}
	if !freeze && !v2 {
		return 0, nil
	}
	if bytes.Equal(owner, to) {
		if s.ctx == nil || len(s.ctx.Block.BlackHoleAddress) != 21 {
			if len(a.Frozen) == 0 && energyFrozen(a) == 0 && len(a.FrozenV2) == 0 && len(a.UnfrozenV2) == 0 {
				return 0, nil
			}
			return 0, s.failInput("SELFDESTRUCT", errors.New("missing genesis Blackhole address"))
		}
		to = s.ctx.Block.BlackHoleAddress
	}
	var weights [3]int64
	var credit, withdrawn int64
	if freeze {
		var net int64
		if len(a.Frozen) > 0 {
			net = a.Frozen[0].FrozenBalance
		}
		energy := energyFrozen(a)
		weights[0], weights[1] = -net/trxPrecision, -energy/trxPrecision
		credit = net + energy
		if optimize && (net > 0 || energy > 0) {
			a.OldTronPower = -1
		}
		if restricted {
			if len(a.Frozen) == 0 {
				a.Frozen = append(a.Frozen, &core.Account_Frozen{})
			} else {
				a.Frozen[0] = &core.Account_Frozen{}
			}
			ensureResource(a)
			a.AccountResource.FrozenBalanceForEnergy = &core.Account_Frozen{}
		}
	}
	var b *core.Account
	if v2 {
		b, err = s.voteAccount(to)
		if err != nil {
			return 0, err
		}
		if b == nil {
			b = NewVMNormalAccount(s.st, to)
			s.CreateAccount(to)
		}
		adjust, err := s.st.Properties.AllowTVMResourceOptimization()
		if err != nil {
			return 0, s.failInput("SELFDESTRUCT", err)
		}
		for _, f := range a.FrozenV2 {
			if f.Amount <= 0 || f.Type < 0 || f.Type > 2 {
				continue
			}
			if optimize {
				initializeOldTronPower(b)
				a.OldTronPower = -1
			}
			old := weightV2(b, f.Type)
			addFrozenV2(b, f.Type, f.Amount)
			if adjust {
				weights[f.Type] += weightV2(b, f.Type) - old - f.Amount/trxPrecision
			}
		}
		for _, u := range a.UnfrozenV2 {
			if u.UnfreezeAmount > 0 && u.UnfreezeExpireTime <= now {
				withdrawn += u.UnfreezeAmount
			}
		}
		a.FrozenV2 = nil
		a.UnfrozenV2 = nil
		for _, kind := range []core.ResourceCode{core.ResourceCode_BANDWIDTH, core.ResourceCode_ENERGY} {
			if err := s.transferUsage(a, b, kind, now); err != nil {
				return 0, s.failInput("SELFDESTRUCT usage", err)
			}
		}
	}
	credit += withdrawn
	if credit > 0 {
		s.AddBalance(to, uint256.NewInt(uint64(credit)))
	}
	s.stageResourceChange(a, b, nil, 0, weights[0])
	s.stakeOps = append(s.stakeOps, func(st *state.State) error {
		for i := 1; i < len(weights); i++ {
			if weights[i] != 0 {
				if err := addResourceWeight(st.Properties, core.ResourceCode(i), weights[i]); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return withdrawn, nil
}

func (s *vmExecutionState) transferUsage(a, b *core.Account, kind core.ResourceCode, now int64) error {
	meter, err := meterAt(s.st, kind, now)
	if err != nil {
		return err
	}
	w, err := meter.policy.Consume(delegationWindow(a, kind), 0, meter.slot)
	if err != nil {
		return err
	}
	if w.Usage > 0 {
		merged, err := meter.policy.Recall(delegationWindow(b, kind), w.Usage, w, meter.slot)
		if err != nil {
			return err
		}
		saveDelegationWindow(b, kind, merged)
	}
	w.Usage, w.RawSize, w.LastSlot = 0, 0, meter.slot
	saveDelegationWindow(a, kind, w)
	return nil
}

func (s *vmExecutionState) withdrawRewardAndCancelVote(a *core.Account, optimize bool) error {
	v, err := s.settleVotes(a)
	if err != nil {
		return s.failInput("SELFDESTRUCT rewards", err)
	}
	addr := a.Address
	if len(a.Votes) > 0 {
		if err := s.replaceVotes(a, &v, nil); err != nil {
			return err
		}
		if !optimize {
			a.OldTronPower = 0
			s.stageResourceChange(a, nil, nil, 0, 0)
		}
	}
	balance := s.GetBalance(addr)
	if !balance.IsUint64() || v.allowance < 0 || balance.Uint64() > uint64(math.MaxInt64-v.allowance) {
		return errors.New("SELFDESTRUCT: balance and allowance out of range")
	}
	if v.allowance > 0 {
		s.AddBalance(addr, uint256.NewInt(uint64(v.allowance)))
	}
	v.allowance = 0
	if s.ctx != nil {
		v.lastWithdraw = s.ctx.Block.Timestamp / 1000 * 1000
	}
	s.load(addr).voting = &v
	return nil
}
