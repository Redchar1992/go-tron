package tvm

import "errors"

var ErrSelfDestructLocked = errors.New("tvm: selfdestruct with locked resources")

// SELFDESTRUCT is priced before the stack operand is consumed. The state
// adapter owns eligibility, any side effects and finalization at tx end.
type selfDestructState interface {
	TVMSelfDestructCost(beneficiary []byte) (uint64, error)
	TVMSelfDestruct(owner, beneficiary []byte) (int64, error)
}

func gasSelfDestruct(in *interpreter, sc *scope) (uint64, error) {
	st, ok := in.evm.state.(selfDestructState)
	if !ok {
		return 0, ErrInvalidOpcode
	}
	return st.TVMSelfDestructCost(wordToAddr(sc.stack.peek(0)))
}

func opSelfDestruct(in *interpreter, sc *scope) error {
	if in.readOnly {
		return ErrStaticStateChange
	}
	word, _ := sc.stack.pop()
	withdrawn, err := in.evm.state.(selfDestructState).TVMSelfDestruct(sc.contract.Self, wordToAddr(&word))
	if err != nil {
		if errors.Is(err, ErrSelfDestructLocked) {
			sc.reverted = true
			sc.stop = true
			return nil
		}
		return err
	}
	in.evm.internalNonce++ // suicide
	if withdrawn > 0 {
		in.evm.internalNonce++
	}
	sc.stop = true
	return nil
}
