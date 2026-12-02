package tvm

import (
	"bytes"
	"errors"
)

// ErrInvalidCode is java-tron's post-London InvalidCodeException. This is a
// code-deposit failure after execution, not an INVALID opcode in the constructor.
var ErrInvalidCode = errors.New("tvm: deployed runtime begins with 0xef")

// legacyDeploymentCode is ProgramPrecompile.getCode before Constantinople.
// It skips PUSH payloads and preserves EVERYTHING after the first RETURN;STOP,
// including constructor arguments. No marker means one zero word, not nil.
func legacyDeploymentCode(init []byte) []byte {
	for pc := 0; pc < len(init); pc++ {
		op := OpCode(init[pc])
		if op == RETURN && pc+1 < len(init) && OpCode(init[pc+1]) == STOP {
			return bytes.Clone(init[pc+2:])
		}
		if op >= PUSH1 && op <= PUSH32 {
			pc += int(op-PUSH1) + 1
		}
	}
	return make([]byte, 32)
}

// ExecuteCreate executes a top-level CreateSmartContract. The caller owns the
// account/value snapshot and must roll it back on REVERT or error. The legacy
// VM exposes its precompiled code even during construction. Deposit costs the
// length RETURNED, not the length STORED, and is not a TIP-491 opcode charge.
func (evm *EVM) ExecuteCreate(frame *Contract, limit uint64) *Result {
	if !evm.cfg.AllowConstantinople {
		evm.state.SetCode(frame.Self, legacyDeploymentCode(frame.Code))
	}
	res := evm.Execute(frame, nil, limit)
	if res.Reverted || res.Err != nil {
		return res
	}
	invalid := len(res.Return) > 0 && evm.cfg.AllowLondon && res.Return[0] == 0xef
	if invalid || uint64(len(res.Return)) > (limit-res.EnergyUsed)/createData {
		if invalid {
			res.Err = ErrInvalidCode
		} else {
			res.Err = ErrOutOfEnergy
		}
		res.EnergyUsed = limit
		res.ContractUsage = nil // failed creation is discarded together with the new context
		return res
	}
	res.EnergyUsed += uint64(len(res.Return)) * createData
	if evm.cfg.AllowConstantinople {
		evm.state.SetCode(frame.Self, res.Return)
	}
	return res
}
