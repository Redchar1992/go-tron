package actuator

import (
	"fmt"

	"github.com/Redchar1992/go-tron/internal/tvm"
)

const constantinopleProperty = "ALLOW_TVM_CONSTANTINOPLE"

// TVMShift is the historical gate for SHL/SHR/SAR.
func (s *vmExecutionState) TVMShift(op tvm.OpCode, pc int) (bool, error) {
	on, err := s.constantinopleForOpcode()
	if err != nil {
		return false, s.failInput(fmt.Sprintf("shift opcode=0x%02x pc=%d", op, pc), err)
	}
	return on, nil
}

// Only opcodes with an explicit native reader use this observation. Do not
// propagate it into the general TVM config or the rules for contract creation.
func (s *vmExecutionState) constantinopleForOpcode() (bool, error) {
	if s.inputErr != nil {
		return false, s.inputErr
	}
	if s.constantinople != nil {
		return *s.constantinople, nil
	}

	v, present, err := s.st.Properties.GetInt64([]byte(constantinopleProperty))
	switch {
	case err != nil:
		return false, fmt.Errorf("read %s: %w", constantinopleProperty, err)
	case !present && s.st.DB.IsCheckpointView():
		return false, fmt.Errorf("checkpoint: missing %s", constantinopleProperty)
	case !present && s.provider != nil:
		return false, fmt.Errorf("historical replay: missing %s", constantinopleProperty)
	case v != 0 && v != 1:
		return false, fmt.Errorf("invalid %s %d", constantinopleProperty, v)
	}

	// The initialized local ledger defaults off. Do not use the version
	// preset to decide activation for this native execution.
	on := v == 1
	s.constantinople = &on
	return on, nil
}
