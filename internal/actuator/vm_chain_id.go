package actuator

import (
	"errors"
	"fmt"

	"github.com/holiman/uint256"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

// chainIDState belongs to one VM execution, including all child frames. Unlike
// account writes, a read failure must survive a child-frame revert.
type chainIDState struct {
	*vmStateDB
	genesis        [block.HashLen]byte
	istanbulPreset bool
	istanbul       *bool
	resolved       bool
	word           *uint256.Int
	err            error
}

// Both Istanbul instructions observe one proposal snapshot, including
// across nested frames. Do not compute the CHAINID word just to check it.
func (s *vmExecutionState) TVMIstanbul(op tvm.OpCode, pc int) (bool, error) {
	if s.inputErr != nil {
		return false, s.inputErr
	}
	if s.istanbul == nil {
		on, err := s.flag("ALLOW_TVM_ISTANBUL", s.istanbulPreset)
		if err != nil {
			name := "CHAINID"
			if op == tvm.SELFBALANCE {
				name = "SELFBALANCE"
			}
			return false, s.failInput(fmt.Sprintf("%s pc=%d", name, pc), err)
		}
		s.istanbul = &on
	}
	return *s.istanbul, nil
}

func (s *chainIDState) TVMChainID() (*uint256.Int, error) {
	if !s.resolved {
		s.word, s.err = s.resolveChainID()
		s.resolved = true
	}
	return s.word, s.err
}

// A local world without proposal rows has diagnostic presets. A checkpoint
// needs positive evidence for each used switch, including an explicit zero.
func (s *chainIDState) flag(key string, localDefault bool) (bool, error) {
	n, present, err := s.st.Properties.GetInt64([]byte(key))
	if err != nil {
		return false, fmt.Errorf("read %s: %w", key, err)
	}
	if !present {
		if s.st.DB.IsCheckpointView() {
			return false, fmt.Errorf("checkpoint: missing %s", key)
		}
		return localDefault, nil
	}
	if n != 0 && n != 1 {
		return false, fmt.Errorf("invalid %s %d", key, n)
	}
	return n == 1, nil
}

// Program.getChainId (v37) reads the full block-zero ID, not the P2P
// network version. Only the two proposal flags can select its low four bytes.
func (s *chainIDState) resolveChainID() (*uint256.Int, error) {
	if s.genesis == [block.HashLen]byte{} || block.NumberFromID(s.genesis[:]) != 0 {
		return nil, errors.New("missing or invalid verified genesis ID")
	}
	compatible, err := s.flag(allowTVMCompatibleEVM, false)
	if err != nil {
		return nil, err
	}
	optimized, err := s.flag("ALLOW_OPTIMIZED_RETURN_VALUE_OF_CHAIN_ID", false)
	if err != nil {
		return nil, err
	}
	id := s.genesis[:]
	if compatible || optimized {
		id = id[len(id)-4:]
	}
	return new(uint256.Int).SetBytes(id), nil
}
