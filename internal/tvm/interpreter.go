package tvm

import (
	"errors"

	"github.com/holiman/uint256"
)

var (
	// ErrInvalidOpcode is returned when the interpreter meets a byte that is not a
	// defined (M3.0-supported) operation.
	ErrInvalidOpcode = errors.New("tvm: invalid opcode")
	errMissingPrice  = errors.New("tvm: missing ENERGY_FEE source")
	// ErrBadJumpDest is returned when JUMP/JUMPI targets a non-JUMPDEST position.
	ErrBadJumpDest = errors.New("tvm: bad jump destination")
	// ErrMemoryOverflow is returned when an access would exceed the 3 MB memory limit.
	ErrMemoryOverflow = errors.New("tvm: memory overflow")
	// ErrGasUintOverflow is returned when a memory offset/size does not fit in uint64.
	ErrGasUintOverflow = errors.New("tvm: gas uint64 overflow")
	// ErrStaticStateChange is returned when a state-mutating op runs in a STATICCALL.
	ErrStaticStateChange = errors.New("tvm: state change in static context")
	// ErrReturnDataOutOfBounds is returned when RETURNDATACOPY reads past the buffer.
	ErrReturnDataOutOfBounds = errors.New("tvm: return data out of bounds")
	// ErrTransferFailed mirrors java-tron Program.TransferException (under
	// ALLOW_TVM_CONSTANTINOPLE): halts the frame without consuming remaining energy.
	ErrTransferFailed = errors.New("tvm: transfer failed")
	// ErrInvalidTokenID is returned when a TRC10 opcode receives an invalid token ID
	// and consumes all remaining energy (java-tron BytecodeExecutionException).
	ErrInvalidTokenID = errors.New("tvm: invalid token id")
	// ErrOutOfTime mirrors java-tron Program.OutOfTimeException for sealed blocks
	// whose transaction receipt recorded ContractRet == OUT_OF_TIME.
	ErrOutOfTime = errors.New("tvm: out of time")
)

// memLimit is java-tron's 3 MB cap on a single execution's memory (EnergyCost MEM_LIMIT).
const memLimit = 3 * 1024 * 1024

// VMConfig holds the hardfork/feature toggles. M3.0 only needs the memory-load/store
// SPECIAL_TIER surcharge, which current mainnet applies (getMloadCost2 path); later
// sub-milestones (M3.4) wire the full gate set. Default zero value = current mainnet.
type VMConfig struct {
	// LegacyMemCost, when true, uses the original MLOAD/MSTORE cost (no SPECIAL_TIER
	// surcharge) — the pre-allowHigherLimitForMaxCpuTimeOfOneTx behavior.
	LegacyMemCost bool
	// Forward6364, when true, caps the energy passed to a child CALL/CREATE at 63/64 of
	// the available energy (java-tron's allowTvmCompatibleEvm && contractVersion==1 path).
	// Off = original TRON behavior: the child may receive all available energy.
	Forward6364 bool

	// Hardfork/TIP gates (java-tron VMConfig.allowTvm*). An opcode introduced by a fork
	// faults as an invalid opcode until its gate is enabled. Activation on a real network
	// is committee-proposal driven; the node maps proposal state -> these flags.
	AllowTransferTrc10           bool // CALLTOKEN, TOKENBALANCE, CALLTOKENVALUE, CALLTOKENID
	AllowMultiSign               bool // proposal #20 (VERSION_3_5): ADDRESS/ORIGIN return last 20 bytes
	AllowConstantinople          bool // SHL, SHR, SAR, CREATE2, EXTCODEHASH
	AllowSolidity059             bool // precompile preset; native ISCONTRACT uses a separate state reader
	AllowIstanbul                bool // CHAINID, SELFBALANCE
	AllowLondon                  bool // BASEFEE diagnostic preset; native execution reads the proposal
	AllowShanghai                bool // PUSH0 (proposal parameter 76)
	AllowOsaka                   bool // #96 ModExp, signature ABI and P256VERIFY. CLZ uses a native reader.
	AllowSelfdestructRestriction bool // #94 fixed 65-byte signature slots
	AllowStrictECDSAValidation   bool // #100 reject recovery to infinity in signature precompiles

	// AllowShieldedTRC20Transaction gates the shielded-TRC-20 precompiles (0x1000001..4).
	// Proposal #39 is independent of block version. Until activated these
	// addresses are ordinary account calls.
	AllowShieldedTRC20Transaction bool

	// Staking / voting TVM opcode gates (0xd5..0xdf, see staking_ops.go). Each is a
	// chain-parameter proposal, off by default and on a from-genesis chain (so the opcode
	// faults as invalid, matching java-tron). Not version-derivable, so VMConfigForVersion
	// leaves them false. A ledger-backed VM reads the executing state's gates.
	AllowTvmVotePowerOptimization bool // #103, TIP-944
	AllowOptimizeTvmStorage       bool // #99
	AllowOptimizeTvmStorageKey    bool // #102
	AllowTvmFreeze                bool // #52, min VERSION_4_2: FREEZE, UNFREEZE, FREEZEEXPIRETIME
	AllowTvmVote                  bool // #59, min VERSION_4_3: VOTEWITNESS, WITHDRAWREWARD
	AllowTvmFreezeV2              bool // Stake2.0 (supportUnfreezeDelay): FREEZEBALANCEV2..UNDELEGATERESOURCE
}

// interpreter executes a single contract frame within an EVM.
type interpreter struct {
	evm       *EVM
	cfg       VMConfig
	block     BlockContext
	meter     *energyMeter
	table     *[256]*operation
	dests     []bool // valid JUMPDEST bitmap for the current code
	readOnly  bool   // STATICCALL context: state-mutating ops fault
	transient *transientFrame
	penalty   uint64
	usage     map[string]uint64 // successful children only; discarded on revert/fault
}

// scope is the mutable per-frame execution state.
type scope struct {
	contract   *Contract
	stack      *Stack
	mem        *Memory
	pc         int
	stop       bool
	ret        []byte
	reverted   bool
	returnData []byte // last nested call's RETURN/REVERT payload (RETURNDATASIZE/COPY)
}

// Optional native inputs for ISCONTRACT, not a block-version preset or a
// requirement for other StateDB implementations or instructions.
type isContractSource interface {
	TVMSolidity059(pc int) (bool, error)
	TVMIsContract(addr []byte, pc int) (bool, error)
}

type extCodeHashSource interface {
	TVMExtCodeHashEnabled(pc int) (bool, error)
	TVMExtCodeHash(addr []byte, pc int) ([32]byte, error)
}

// Consult transaction-local proposals only for the executed instruction.
// Standalone worlds retain their config and injected word. Never modify
// the shared operation table or enable unrelated version-dependent costs.
func (in *interpreter) checkGate(op OpCode, o *operation, pc int) error {
	if op >= FREEZE && op <= UNDELEGATERESOURCE {
		if src, ok := in.evm.state.(interface {
			TVMStakingEnabled(OpCode, int) (bool, error)
		}); ok {
			enabled, err := src.TVMStakingEnabled(op, pc)
			if err != nil {
				return err
			}
			if !enabled {
				return ErrInvalidOpcode
			}
			return nil
		}
	}
	if op == EXTCODEHASH {
		if src, ok := in.evm.state.(extCodeHashSource); ok {
			active, err := src.TVMExtCodeHashEnabled(pc)
			if err != nil {
				return err
			}
			if !active {
				return ErrInvalidOpcode
			}
			return nil
		}
	}
	if op == SHL || op == SHR || op == SAR {
		if src, ok := in.evm.state.(interface {
			TVMShift(OpCode, int) (bool, error)
		}); ok {
			active, err := src.TVMShift(op, pc)
			if err != nil {
				return err
			}
			if !active {
				return ErrInvalidOpcode
			}
			return nil
		}
		// Standalone diagnostic worlds still use the supplied preset below.
	}
	if op == ISCONTRACT {
		if src, ok := in.evm.state.(isContractSource); ok {
			active, err := src.TVMSolidity059(pc)
			if err != nil {
				return err
			}
			if active {
				return nil
			}
		}
		return ErrInvalidOpcode
	}
	if op == CLZ {
		if src, ok := in.evm.state.(interface{ TVMCLZ(int) (bool, error) }); ok {
			active, err := src.TVMCLZ(pc)
			if err != nil {
				return err
			}
			if active {
				return nil
			}
		}
		return ErrInvalidOpcode
	}
	if op == BLOBHASH || op == BLOBBASEFEE {
		source, ok := in.evm.state.(interface {
			TVMBlob(OpCode, int) (bool, error)
		})
		if !ok {
			return ErrInvalidOpcode
		}
		active, err := source.TVMBlob(op, pc)
		if err != nil {
			return err
		}
		if !active {
			return ErrInvalidOpcode
		}
		return nil
	}
	if op == MCOPY || op == TLOAD || op == TSTORE {
		var active bool
		var err error
		if op == MCOPY {
			if src, ok := in.evm.state.(interface{ TVMMCopy(int) (bool, error) }); ok {
				active, err = src.TVMMCopy(pc)
			}
		} else if src, ok := in.evm.state.(interface {
			TVMTransient(OpCode, int) (bool, error)
		}); ok {
			active, err = src.TVMTransient(op, pc)
		}
		if err != nil {
			return err
		}
		if !active {
			return ErrInvalidOpcode
		}
		return nil
	}
	if op == BASEFEE {
		if source, ok := in.evm.state.(priceSource); ok {
			active, err := source.TVMLondon()
			if err != nil {
				return err
			}
			if !active {
				return ErrInvalidOpcode
			}
			return nil
		}
	}
	if op == CHAINID || op == SELFBALANCE {
		if src, ok := in.evm.state.(interface {
			TVMIstanbul(OpCode, int) (bool, error)
		}); ok {
			active, err := src.TVMIstanbul(op, pc)
			if err != nil {
				return err
			}
			if !active {
				return ErrInvalidOpcode
			}
			if op == SELFBALANCE {
				return nil // no genesis or chain-ID formatting inputs
			}
		}
	}
	if op == CHAINID {
		if src, ok := in.evm.state.(interface{ TVMChainID() (*uint256.Int, error) }); ok {
			word, err := src.TVMChainID()
			if err != nil {
				return err
			}
			if word == nil {
				return ErrInvalidOpcode
			}
			in.block.ChainID = word
			return nil
		}
	}
	if !o.enabled(in.cfg) {
		return ErrInvalidOpcode
	}
	return nil
}

// runFrame executes a single frame to completion and returns its result. REVERT is
// reported via Result.Reverted (not Err); a VM exception sets Err and consumes all
// energy (java-tron semantics), except REVERT which refunds the remainder.
func (in *interpreter) runFrame(sc *scope) *Result {
	in.dests = analyzeJumpDests(sc.contract.Code)
	var factor, ownUsage uint64
	if in.evm.energyFactor != nil {
		// java-tron Program.getContextAddress, not the bytecode owner. In
		// particular DELEGATECALL/CALLCODE retain their caller's factor.
		factor = in.evm.energyFactor(sc.contract.Self)
	}

	for !sc.stop && sc.pc < len(sc.contract.Code) {
		op := OpCode(sc.contract.Code[sc.pc])
		o := in.table[op]
		if o == nil {
			return in.fail(sc, ErrInvalidOpcode)
		}
		if o.enabled != nil {
			if err := in.checkGate(op, o, sc.pc); err != nil {
				return in.fail(sc, err)
			}
		}
		if sc.stack.Len() < o.pop {
			return in.fail(sc, ErrStackUnderflow)
		}
		if sc.stack.Len()-o.pop+o.push > MaxStack {
			return in.fail(sc, ErrStackOverflow)
		}
		cost, err := o.gas(in, sc)
		if err != nil {
			return in.fail(sc, err)
		}
		if in.evm.traceBase != nil {
			in.evm.traceBase(in.evm.depth, sc.pc, op, cost)
		}
		if err := in.chargeOpcode(cost, factor); err != nil {
			return in.fail(sc, err)
		}
		if in.evm.energyFactor != nil {
			ownUsage += cost
		}
		if err := o.exec(in, sc); err != nil {
			return in.fail(sc, err)
		}
		if !o.jumps && !o.halts {
			sc.pc++
		}
	}
	// Normal end (STOP / RETURN / REVERT / running off the code end). REVERT does not
	// burn the remaining energy; it is reported via Reverted.
	res := &Result{Return: sc.ret, Reverted: sc.reverted, EnergyUsed: in.meter.used, EnergyPenalty: in.penalty, FaultPC: -1}
	if in.evm.energyFactor != nil && !sc.reverted {
		in.addUsage(string(sc.contract.Self), ownUsage)
		res.ContractUsage = in.usage
	}
	return res
}

// fail builds a Result for a VM exception: all energy is consumed, except
// ErrTransferFailed (java-tron VM.java:93 TransferException) which preserves
// remaining energy.
func (in *interpreter) fail(sc *scope, err error) *Result {
	used := in.meter.limit
	if errors.Is(err, ErrTransferFailed) {
		used = in.meter.used
	}
	return &Result{
		EnergyUsed:    used,
		EnergyPenalty: in.penalty,
		Err:           err,
		FaultPC:       sc.pc,
		FaultOp:       byte(sc.contract.Code[sc.pc]),
	}
}

// ---- energy / memory cost helpers ----

// memCostWords is java-tron's f(w) = MEMORY*w + w^2/512 (integer division).
func memCostWords(words uint64) uint64 { return 3*words + words*words/512 }

// memExpandCost returns the energy to grow memory so it covers newByteSize, charging the
// f(new)-f(old) delta. Returns ErrMemoryOverflow past the 3 MB limit.
func memExpandCost(mem *Memory, newByteSize uint64) (uint64, error) {
	if newByteSize == 0 {
		return 0, nil
	}
	if newByteSize > memLimit {
		return 0, ErrMemoryOverflow
	}
	newSize := wordsForBytes(newByteSize) * 32
	old := uint64(mem.Len())
	if newSize <= old {
		return 0, nil
	}
	return memCostWords(newSize/32) - memCostWords(old/32), nil
}

// toUint64 converts a 256-bit word to uint64, erroring if it does not fit (used for
// memory offsets/sizes, where an out-of-range value is a hard fault).
func toUint64(v *uint256.Int) (uint64, error) {
	if !v.IsUint64() {
		return 0, ErrGasUintOverflow
	}
	return v.Uint64(), nil
}

// uint256From boxes a constant as a 256-bit word (for memAccessSize calls).
func uint256From(n uint64) *uint256.Int { return new(uint256.Int).SetUint64(n) }

// clampU64 returns v as uint64, or MaxUint64 if it does not fit — used for data-copy
// source offsets, where an out-of-range offset simply means "read past the end" (the
// copy zero-fills), not a fault.
func clampU64(v uint256.Int) uint64 {
	if v.IsUint64() {
		return v.Uint64()
	}
	return ^uint64(0)
}

// memAccessSize returns offset+size as uint64, erroring on overflow. A zero size yields 0
// (no expansion), matching java-tron memNeeded.
func memAccessSize(offset, size *uint256.Int) (uint64, error) {
	if size.IsZero() {
		return 0, nil
	}
	off, err := toUint64(offset)
	if err != nil {
		return 0, err
	}
	sz, err := toUint64(size)
	if err != nil {
		return 0, err
	}
	end := off + sz
	if end < off { // uint64 wrap
		return 0, ErrGasUintOverflow
	}
	return end, nil
}

// analyzeJumpDests returns a bitmap of valid JUMPDEST positions: bytes equal to JUMPDEST
// (0x5b) that are not inside PUSH immediate data.
func analyzeJumpDests(code []byte) []bool {
	dests := make([]bool, len(code))
	for pc := 0; pc < len(code); pc++ {
		op := OpCode(code[pc])
		if n, ok := op.pushBytes(); ok {
			pc += n // skip immediate bytes
			continue
		}
		if op == JUMPDEST {
			dests[pc] = true
		}
	}
	return dests
}
