package actuator

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Use the Solidity059 proposal only for ISCONTRACT here. This does not change
// any other feature that uses the older VM configuration preset.
func (s *vmExecutionState) TVMSolidity059(pc int) (bool, error) {
	if s.inputErr != nil {
		return false, s.inputErr
	}
	on, err := s.proposal(&s.solidity059, "ALLOW_TVM_SOLIDITY_059")
	if err != nil {
		return false, s.failInput(fmt.Sprintf("ISCONTRACT pc=%d", pc), err)
	}
	return on, nil
}

func (s *vmExecutionState) TVMIsContract(addr []byte, pc int) (bool, error) {
	if s.inputErr != nil {
		return false, s.inputErr
	}
	meta, err := s.isContractRecord(addr)
	if err == nil && meta != nil && !bytes.Equal(meta.GetContractAddress(), addr) {
		err = errors.New("contract metadata address mismatch")
	}
	if err != nil {
		return false, s.failInput(fmt.Sprintf("ISCONTRACT pc=%d contract=%x", pc, addr), err)
	}
	return meta != nil, nil
}

// Program.isContract uses the current repository's contract record, not its
// account or runtime code. Consult the revocable creation layer first and
// never cache existence across a frame rollback.
func (s *vmExecutionState) isContractRecord(addr []byte) (*core.SmartContract, error) {
	if a := s.dirty[string(addr)]; a != nil && a.childMetadata != nil {
		return a.childMetadata, nil
	}
	if bytes.Equal(addr, s.root) && s.ctx.Contract.GetType() == core.Transaction_Contract_CreateSmartContract {
		if s.metadata == nil {
			return nil, errors.New("missing staged deployment metadata")
		}
		return s.metadata, nil
	}
	meta, err := s.st.Contracts.GetMetadata(addr)
	if !errors.Is(err, db.ErrNotFound) {
		return meta, err
	}
	// The strict checkpoint reader returns ErrNotFound only for proven
	// absence. An uncaptured read or decode error was propagated above.
	if s.st.DB.IsCheckpointView() || s.provider == nil {
		return nil, nil
	}
	// A partial replay overlay alone cannot certify absence in its parent.
	// A provider may supply a positive record, even with version == 0.
	if p, ok := s.provider.(ContractMetadataProvider); ok {
		if m, found := p.ContractMetadata(addr); found && m != nil {
			return m, nil
		}
	}
	return nil, errors.New("missing historical contract metadata evidence")
}
