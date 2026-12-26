package actuator

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/db"
)

// For a live beneficiary EnergyCost.getSuicideCost3 is 5000. Earlier
// schedules charge zero in this case. Creating a beneficiary requires
// additional state and must not be mistaken for a transfer to a live one.
func (s *vmExecutionState) TVMSelfDestructCost(beneficiary []byte) (uint64, error) {
	target, err := s.st.Accounts.Get(beneficiary)
	if err != nil {
		return 0, s.failInput("SELFDESTRUCT beneficiary", err)
	}
	if !bytes.Equal(target.GetAddress(), beneficiary) {
		return 0, s.failInput("SELFDESTRUCT", errors.New("beneficiary address mismatch"))
	}
	restricted, err := s.flag("ALLOW_TVM_SELFDESTRUCT_RESTRICTION", false)
	if err != nil {
		return 0, s.failInput("SELFDESTRUCT", err)
	}
	if restricted {
		return 5000, nil
	}
	return 0, nil
}

// A nested constructor can call other contracts and destroy itself in
// the same transaction. Program.suicide2 delegates this case to suicide.
// Require proven absence in the parent so there are no inherited assets,
// votes, allowances or frozen balances. Unsupported cases abort execution
// instead of turning missing implementation into a billable child fault.
func (s *vmExecutionState) TVMSelfDestruct(owner, beneficiary []byte) error {
	a := s.load(owner)
	if s.provider != nil || a.childMetadata == nil || bytes.Equal(owner, beneficiary) || !a.balance.IsZero() || a.balanceErr != nil {
		return s.failInput("SELFDESTRUCT", errors.New("requires an empty nested creation and distinct live beneficiary"))
	}
	if _, err := s.st.Accounts.Get(owner); !errors.Is(err, db.ErrNotFound) {
		return s.failInput("SELFDESTRUCT", fmt.Errorf("no proof of absent parent account: %v", err))
	}
	if _, err := s.st.Contracts.GetCode(owner); !errors.Is(err, db.ErrNotFound) {
		return s.failInput("SELFDESTRUCT", fmt.Errorf("no proof of absent parent code: %v", err))
	}
	if _, err := s.st.Contracts.GetMetadata(owner); !errors.Is(err, db.ErrNotFound) {
		return s.failInput("SELFDESTRUCT", fmt.Errorf("no proof of absent parent metadata: %v", err))
	}
	a.destroyChild = true
	return nil
}
