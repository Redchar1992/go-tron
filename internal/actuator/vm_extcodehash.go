package actuator

import (
	"bytes"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func (s *vmExecutionState) TVMExtCodeHashEnabled(pc int) (bool, error) {
	on, err := s.constantinopleForOpcode()
	if err != nil {
		return false, s.failInput(fmt.Sprintf("EXTCODEHASH pc=%d", pc), err)
	}
	return on, nil
}

func (s *vmExecutionState) TVMExtCodeHash(addr []byte, pc int) ([32]byte, error) {
	if s.inputErr != nil {
		return [32]byte{}, s.inputErr
	}
	word, err := s.extCodeHashAt(addr)
	if err != nil {
		return [32]byte{}, s.failInput(fmt.Sprintf("EXTCODEHASH pc=%d address=%x", pc, addr), err)
	}
	return word, nil
}

// Follow Program.getCodeHashAt's account -> contract -> optional code
// lookup order. Do not use the legacy code-inferred Exist/GetCodeHash path.
func (s *vmExecutionState) extCodeHashAt(addr []byte) ([32]byte, error) {
	var word [32]byte
	account, err := s.extCodeHashAccount(addr)
	if err != nil || !account {
		return word, err
	}
	meta, err := s.extCodeHashRecord(addr)
	if err != nil {
		return word, err
	}
	if meta == nil {
		copy(word[:], crypto.Keccak256(nil))
		return word, nil
	}
	if !bytes.Equal(meta.GetContractAddress(), addr) {
		return word, errors.New("contract metadata address mismatch")
	}
	hash := meta.GetCodeHash()
	if n := len(hash); n > 0 {
		if n > len(word) {
			return word, fmt.Errorf("contract code_hash length %d exceeds 32 bytes", n)
		}
		// DataWord pads on the left. A nonempty all-zero field is stored.
		copy(word[len(word)-n:], hash)
		return word, nil
	}

	key := string(addr)
	a := s.dirty[key]
	childCreation := a != nil && a.childMetadata != nil
	rootCreation := bytes.Equal(addr, s.root) && s.ctx.Contract.GetType() == core.Transaction_Contract_CreateSmartContract
	code, err := s.extCodeHashCode(addr)
	if err != nil {
		return word, err
	}
	// ByteUtil.isNullOrZeroArray tests length, not byte contents.
	if len(code) == 0 {
		protected, err := s.storageKeyProtection()
		if err != nil {
			return word, err
		}
		if protected {
			copy(word[:], crypto.Keccak256(nil))
			return word, nil
		}
	}
	if s.st.DB.IsCheckpointView() && (childCreation || rootCreation) {
		return word, errors.New("checkpoint: EXTCODEHASH ABI refresh of a staged deployment is not supported")
	}

	updated := proto.CloneOf(meta)
	updated.CodeHash = crypto.Keccak256(code)
	if childCreation {
		a.childMetadata = updated
	} else {
		if s.codeHashUpdates == nil {
			s.codeHashUpdates = make(map[string]*core.SmartContract)
		}
		s.codeHashUpdates[key] = updated
	}
	copy(word[:], updated.CodeHash)
	return word, nil
}

func (s *vmExecutionState) extCodeHashAccount(addr []byte) (bool, error) {
	acct, err := s.st.Accounts.Get(addr)
	if err == nil {
		if !bytes.Equal(acct.GetAddress(), addr) {
			return false, errors.New("account address mismatch")
		}
		return true, nil
	}
	if !errors.Is(err, db.ErrNotFound) {
		return false, fmt.Errorf("account point: %w", err)
	}
	if s.provider != nil && !s.st.DB.IsCheckpointView() {
		return false, errors.New("missing historical account point")
	}
	// A working creation or transfer can materialize an account that
	// was proved absent in the backing view. Code alone cannot do that.
	a := s.dirty[string(addr)]
	return a != nil && a.balDirty, nil
}

func (s *vmExecutionState) extCodeHashRecord(addr []byte) (*core.SmartContract, error) {
	key := string(addr)
	if a := s.dirty[key]; a != nil && a.childMetadata != nil {
		return a.childMetadata, nil
	}
	if m := s.codeHashUpdates[key]; m != nil {
		return m, nil
	}
	if bytes.Equal(addr, s.root) && s.ctx.Contract.GetType() == core.Transaction_Contract_CreateSmartContract {
		if s.metadata == nil {
			return nil, errors.New("missing staged deployment metadata")
		}
		return s.metadata, nil
	}
	meta, err := s.st.Contracts.GetMetadata(addr)
	if err == nil {
		return meta, nil
	}
	if !errors.Is(err, db.ErrNotFound) {
		return nil, fmt.Errorf("contract point: %w", err)
	}
	if s.provider != nil && !s.st.DB.IsCheckpointView() {
		// The replay provider's billing projection does not attest the
		// complete capsule or its code_hash field.
		return nil, errors.New("missing historical contract capsule")
	}
	return nil, nil
}

func (s *vmExecutionState) extCodeHashCode(addr []byte) ([]byte, error) {
	if a := s.dirty[string(addr)]; a != nil && a.codeDirty {
		return a.code, nil
	}
	code, err := s.st.Contracts.GetCode(addr)
	if err == nil {
		return code, nil
	}
	if !errors.Is(err, db.ErrNotFound) {
		return nil, fmt.Errorf("code point: %w", err)
	}
	if s.provider != nil {
		return nil, errors.New("missing historical code point")
	}
	return nil, nil
}
