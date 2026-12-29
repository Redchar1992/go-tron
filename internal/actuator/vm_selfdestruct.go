package actuator

import (
	"bytes"
	"errors"

	"github.com/Redchar1992/go-tron/internal/db"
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

// TVMSelfDestruct implements java-tron Program.suicide / Program.suicide2
// (including TIP-650 / EIP-6780 ALLOW_TVM_SELFDESTRUCT_RESTRICTION):
//   - Always sweeps owner's TRX balance and TRC10 assets to a distinct beneficiary.
//   - Destroys the account, code, and metadata when created in the same transaction
//     (childMetadata != nil) or when ALLOW_TVM_SELFDESTRUCT_RESTRICTION is disabled.
//   - Under TIP-650 for pre-existing contracts, keeps account/code/storage intact
//     and only transfers balances (leaving self-beneficiary unchanged).
func (s *vmExecutionState) TVMSelfDestruct(owner, beneficiary []byte) error {
	if s.provider != nil {
		return s.failInput("SELFDESTRUCT", errors.New("not supported in read-only replay provider"))
	}
	restricted, err := s.flag("ALLOW_TVM_SELFDESTRUCT_RESTRICTION", false)
	if err != nil {
		return s.failInput("SELFDESTRUCT", err)
	}
	a := s.load(owner)
	if a.balanceErr != nil {
		return s.failInput("SELFDESTRUCT", a.balanceErr)
	}
	destroy := a.childMetadata != nil || !restricted

	if !bytes.Equal(owner, beneficiary) {
		bal := a.balance
		if !bal.IsZero() {
			b := s.load(beneficiary)
			if b.balanceErr != nil {
				return s.failInput("SELFDESTRUCT beneficiary", b.balanceErr)
			}
			b.balance.Add(&b.balance, &bal)
			b.balDirty = true
			b.exists = true
			a.balance.Clear()
			a.balDirty = true
		} else {
			solidity059, err := s.flag("ALLOW_TVM_SOLIDITY_059", false)
			if err != nil {
				return s.failInput("SELFDESTRUCT", err)
			}
			if solidity059 {
				b := s.load(beneficiary)
				if b.balanceErr != nil {
					return s.failInput("SELFDESTRUCT beneficiary", b.balanceErr)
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
		a.sweptTo = bytes.Clone(beneficiary)
	} else if destroy {
		if !a.balance.IsZero() {
			a.balance.Clear()
			a.balDirty = true
		}
	}

	if destroy {
		a.destroyChild = true
	}
	return nil
}
