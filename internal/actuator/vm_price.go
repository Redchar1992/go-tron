package actuator

import (
	"bytes"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

// One transaction, including child frames. Proposal and metadata reads are
// demand-driven. Only staged creation records belong to the revocable world;
// a missing input cannot be turned into a catchable CALL failure.
type vmExecutionState struct {
	*chainIDState
	ctx                *Context
	root               []byte
	metadata           *core.SmartContract
	fee                int64
	haveFee            bool
	compatible, london *bool
	adjustedMemory     *bool
	cancun             *bool
	blob               *bool
	osaka              *bool
	strictECDSA        *bool
	fixedSignatures    *bool
	shielded           *bool
	solidity059        *bool
	constantinople     *bool
	versions           map[string]int32
	inputErr           error
}

func (s *vmExecutionState) failInput(op string, err error) error {
	if s.err != nil {
		return s.err
	}
	if s.inputErr == nil {
		s.inputErr = fmt.Errorf("actuator: %s: %w", op, err)
	}
	return s.inputErr
}

// CommitteeConfig defaults these proposals off for a fresh local world.
// A checkpoint without the required point is not a fresh world.
func (s *vmExecutionState) proposal(slot **bool, key string) (bool, error) {
	if *slot == nil {
		on, err := s.flag(key, false)
		if err != nil {
			return false, err
		}
		*slot = &on
	}
	return **slot, nil
}

func (s *vmExecutionState) TVMShieldedTRC20(pc int) (bool, error) {
	on, err := s.proposal(&s.shielded, "ALLOW_SHIELDED_TRC20_TRANSACTION")
	if err != nil {
		return false, s.failInput(fmt.Sprintf("shielded TRC20 pc=%d", pc), err)
	}
	return on, nil
}

func (s *vmExecutionState) TVMLondon() (bool, error) {
	on, err := s.proposal(&s.london, "ALLOW_TVM_LONDON")
	if err != nil {
		return false, s.failInput("BASEFEE", err)
	}
	return on, nil
}

// OperationRegistry registers the two blob opcodes alongside Cancun, but
// guards them with a separate proposal. Cache it only for this transaction.
func (s *vmExecutionState) TVMBlob(op tvm.OpCode, pc int) (bool, error) {
	if s.inputErr != nil {
		return false, s.inputErr
	}
	on, err := s.proposal(&s.blob, "ALLOW_TVM_BLOB")
	if err != nil {
		name := "BLOBHASH"
		if op == tvm.BLOBBASEFEE {
			name = "BLOBBASEFEE"
		}
		return false, s.failInput(fmt.Sprintf("%s pc=%d", name, pc), err)
	}
	return on, nil
}

// CLZ and the Osaka precompiles share a transaction-local observation.
func (s *vmExecutionState) TVMCLZ(pc int) (bool, error) {
	if s.inputErr != nil {
		return false, s.inputErr
	}
	on, err := s.proposal(&s.osaka, "ALLOW_TVM_OSAKA")
	if err != nil {
		return false, s.failInput(fmt.Sprintf("CLZ pc=%d", pc), err)
	}
	return on, nil
}

func (s *vmExecutionState) TVMOsakaPrecompile(pc int) (bool, error) {
	if s.inputErr != nil {
		return false, s.inputErr
	}
	on, err := s.proposal(&s.osaka, "ALLOW_TVM_OSAKA")
	if err != nil {
		return false, s.failInput(fmt.Sprintf("Osaka precompile pc=%d", pc), err)
	}
	return on, nil
}

// Only the two signature-array precompiles use the #94 and #96 ABI rules.
func (s *vmExecutionState) TVMSignatureConfig(pc int, arrays bool, cfg tvm.VMConfig) (tvm.VMConfig, error) {
	if s.inputErr != nil {
		return cfg, s.inputErr
	}
	var err error
	if arrays {
		cfg.AllowOsaka, err = s.TVMOsakaPrecompile(pc)
		if err != nil {
			return cfg, err
		}
		cfg.AllowSelfdestructRestriction, err = s.proposal(&s.fixedSignatures, "ALLOW_TVM_SELFDESTRUCT_RESTRICTION")
		if err != nil {
			return cfg, s.failInput(fmt.Sprintf("signature array pc=%d", pc), err)
		}
	}
	if s.strictECDSA == nil {
		strict, err := s.st.Properties.AllowStrictECDSAValidation()
		if err != nil {
			return cfg, s.failInput(fmt.Sprintf("ECDSA pc=%d", pc), err)
		}
		s.strictECDSA = &strict
	}
	cfg.AllowStrictECDSAValidation = *s.strictECDSA
	return cfg, nil
}

// TVMCompatibleEVM lazily checks ALLOW_TVM_COMPATIBLE_EVM for 0x20003/0x20009
// precompiles and 63/64 energy forwarding (java-tron Program.getCallEnergy /
// getCreateEnergy and PrecompiledContracts). On live TRON mainnet and Nile this
// property is 0; if absent in a local/checkpoint world, falls back to preset.
func (s *vmExecutionState) TVMCompatibleEVM(preset bool) (bool, error) {
	if s.inputErr != nil {
		return false, s.inputErr
	}
	if s.st.DB.IsCheckpointView() {
		return preset, nil
	}
	if s.compatible == nil {
		v, ok, err := s.st.Properties.GetInt64([]byte(allowTVMCompatibleEVM))
		if err != nil {
			return false, s.failInput("ALLOW_TVM_COMPATIBLE_EVM", err)
		}
		if !ok {
			return preset, nil
		}
		if v != 0 && v != 1 {
			return false, s.failInput("ALLOW_TVM_COMPATIBLE_EVM", fmt.Errorf("invalid ALLOW_TVM_COMPATIBLE_EVM %d", v))
		}
		on := v == 1
		s.compatible = &on
	}
	return *s.compatible, nil
}

// TVMForward6364 mirrors java-tron Program.getCallEnergy / getCreateEnergy:
// the 63/64 cap applies only when ALLOW_TVM_COMPATIBLE_EVM == 1 AND the executing
// contract has version == 1 (or preset when property is absent in bare unit tests).
func (s *vmExecutionState) TVMForward6364(codeAddr []byte, preset bool) (bool, error) {
	if s.inputErr != nil {
		return false, s.inputErr
	}
	if s.st.DB.IsCheckpointView() {
		return preset, nil
	}
	on, err := s.TVMCompatibleEVM(preset)
	if err != nil || !on {
		return false, err
	}
	if s.compatible == nil {
		// Property was absent; preserve preset behavior for local unit tests.
		return preset, nil
	}
	ver, err := s.programVersion(codeAddr)
	if err != nil {
		return false, s.failInput("Forward6364 version", err)
	}
	return ver == 1, nil
}

func (s *vmExecutionState) TVMMCopy(pc int) (bool, error) {
	return s.cancunGate("MCOPY", pc)
}

func (s *vmExecutionState) TVMTransient(op tvm.OpCode, pc int) (bool, error) {
	if op == tvm.TSTORE {
		return s.cancunGate("TSTORE", pc)
	}
	return s.cancunGate("TLOAD", pc)
}

// MCOPY, TLOAD and TSTORE share one lazy observation across frames.
// An unavailable input is not a catchable child fault.
func (s *vmExecutionState) cancunGate(name string, pc int) (bool, error) {
	if s.inputErr != nil {
		return false, s.inputErr
	}
	on, err := s.proposal(&s.cancun, "ALLOW_TVM_CANCUN")
	if err != nil {
		return false, s.failInput(fmt.Sprintf("%s pc=%d", name, pc), err)
	}
	return on, nil
}

// The memory tier is a transaction-wide proposal, not a CPU deadline.
// The version preset applies only to a local world without the property.
// Neither a child REVERT nor a caught CALL fault can undo a missing input.
func (s *vmExecutionState) TVMAdjustedMemory(op tvm.OpCode, pc int, preset bool) (bool, error) {
	if s.inputErr != nil {
		return false, s.inputErr
	}
	if s.adjustedMemory == nil {
		on, err := s.flag("ALLOW_HIGHER_LIMIT_FOR_MAX_CPU_TIME_OF_ONE_TX", preset)
		if err != nil {
			return false, s.failInput(fmt.Sprintf("memory opcode=0x%02x pc=%d", op, pc), err)
		}
		s.adjustedMemory = &on
	}
	return *s.adjustedMemory, nil
}

func (s *vmExecutionState) TVMPrice(op tvm.OpCode, codeAddr []byte) (uint64, error) {
	name := "BASEFEE"
	if op == tvm.GASPRICE {
		name = "GASPRICE"
		version, err := s.programVersion(codeAddr)
		if err != nil {
			return 0, s.failInput(name, err)
		}
		if version != 1 {
			return 0, nil
		}
	}
	if !s.haveFee {
		return 0, s.failInput(name, errors.New("missing ENERGY_FEE"))
	}
	// DataWord(long) copies the eight bytes of the Java long into the low
	// end of a zero word. Do not run this through resource.EnergyPrice.
	return uint64(s.fee), nil
}

func (s *vmExecutionState) programVersion(addr []byte) (int32, error) {
	on, err := s.proposal(&s.compatible, allowTVMCompatibleEVM)
	if err != nil || !on {
		return 0, err
	}
	if a := s.dirty[string(addr)]; a != nil && a.childMetadata != nil {
		return a.childMetadata.Version, nil
	}
	if v, ok := s.versions[string(addr)]; ok {
		return v, nil
	}
	meta := s.metadata // already read for the top-level bill
	if !bytes.Equal(addr, s.root) {
		var known bool
		meta, known, err = contractMetadata(s.ctx, addr)
		if err != nil {
			return 0, fmt.Errorf("code %x: %w", addr, err)
		}
		if !known {
			meta = nil
		}
	}
	if meta == nil || !bytes.Equal(meta.ContractAddress, addr) {
		return 0, fmt.Errorf("missing or mismatched contract metadata for code %x", addr)
	}
	if s.versions == nil {
		s.versions = make(map[string]int32)
	}
	s.versions[string(addr)] = meta.Version
	return meta.Version, nil
}

// VMActuator sets or clears the top-level constructor version regardless of
// the transaction's requested value. meta is a private clone of the input.
func (s *vmExecutionState) prepareDeployment(meta *core.SmartContract) error {
	on, err := s.proposal(&s.compatible, allowTVMCompatibleEVM)
	if err != nil {
		return s.failInput("deployment version", err)
	}
	meta.Version = 0
	if on {
		meta.Version = 1
	}
	meta.ContractAddress = bytes.Clone(s.root)
	s.metadata = meta
	s.deployment = meta
	return nil
}

// Nested constructors inherit the current program version. Staging on the
// account makes the version visible to the constructor and later calls while
// ensuring failed deposits and parent reverts discard child metadata.
func (s *vmExecutionState) TVMCreateVersion(codeAddr, sender, child []byte, create2 bool) error {
	version, err := s.programVersion(codeAddr)
	if err != nil {
		return s.failInput("CREATE version", err)
	}
	meta := &core.SmartContract{ContractAddress: bytes.Clone(child), OriginAddress: bytes.Clone(sender), ConsumeUserResourcePercent: 100, Version: version}
	if create2 {
		meta.TrxHash = bytes.Clone(s.ctx.TxID)
	}
	s.load(child).childMetadata = meta
	return nil
}

func (s *vmExecutionState) SetCode(addr, code []byte) {
	s.vmStateDB.SetCode(addr, code)
	a := s.load(addr)
	if a.childMetadata != nil && tvm.VMConfigForVersion(s.ctx.Block.Version).AllowConstantinople {
		meta := proto.CloneOf(a.childMetadata)
		meta.CodeHash = crypto.Keccak256(code)
		a.childMetadata = meta
	}
}

// Snapshot the committee switches once per execution. Portable checkpoints
// record only observed inputs, so resolve their switches at the point of use.
func (s *vmExecutionState) configureOptimizations(cfg *tvm.VMConfig) error {
	if s.st.DB.IsCheckpointView() {
		return nil
	}
	p := s.st.Properties
	var err error
	if cfg.AllowTvmVotePowerOptimization, err = p.AllowTVMVotePowerOptimization(); err != nil {
		return err
	}
	if cfg.AllowOptimizeTvmStorage, err = p.AllowOptimizeTVMStorage(); err != nil {
		return err
	}
	if cfg.AllowOptimizeTvmStorageKey, err = p.AllowOptimizeTVMStorageKey(); err != nil {
		return err
	}
	if cfg.AllowTvmFreeze, err = s.flag("ALLOW_TVM_FREEZE", false); err != nil {
		return err
	}
	if cfg.AllowTvmVote, err = s.flag("ALLOW_TVM_VOTE", false); err != nil {
		return err
	}
	if cfg.AllowTvmFreezeV2, err = p.SupportUnfreezeDelay(); err != nil {
		return err
	}
	s.config = cfg
	return nil
}

func (s *vmStateDB) storageKeyProtection() (bool, error) {
	if s.config != nil {
		return s.config.AllowOptimizeTvmStorageKey, nil
	}
	return s.st.Properties.AllowOptimizeTVMStorageKey()
}

func (s *vmExecutionState) optimizeVotePowerState() (bool, error) {
	var enabled bool
	if s.config != nil {
		enabled = s.config.AllowTvmVotePowerOptimization
	} else {
		var err error
		enabled, err = s.st.Properties.AllowTVMVotePowerOptimization()
		if err != nil {
			return false, s.failInput("TIP-944", err)
		}
	}
	if !enabled {
		return false, nil
	}
	return s.newResourceModel()
}

func (s *vmExecutionState) newResourceModel() (bool, error) {
	on, err := s.flag("ALLOW_NEW_RESOURCE_MODEL", false)
	if err != nil {
		return false, s.failInput("TRON power", err)
	}
	return on, nil
}
