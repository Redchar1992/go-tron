package tvm

import (
	"bytes"
	"errors"
	"math"

	"github.com/holiman/uint256"
)

// EVM is the cross-frame execution context: the account state, the block context, the
// config, and the current call depth. It runs the top-level message frame and the nested
// CALL/CREATE frames, sharing one journaled StateDB across them so a failed child frame
// rolls back exactly what it touched.
//
// This is the go-tron analog of java-tron's VM + Program wiring. M3.1 adds the call/create
// frames over the M3.0 single-frame interpreter.
type EVM struct {
	state StateDB
	block BlockContext
	cfg   VMConfig
	depth int
	// Program.nonce counts internal transactions across the entire call tree.
	// A child returns its nonce even on REVERT or fault, outside state snapshots.
	internalNonce uint64
	rootTxID      []byte                                      // 32-byte root transaction id, used in CREATE address derivation
	perm          AccountPermissionReader                     // account-permission source for validatemultisign (0x0a); may be nil
	energyFactor  func([]byte) uint64                         // nil disables TIP-491; supplied factors are the excess in basis points
	traceBase     func(depth, pc int, op OpCode, base uint64) // optional differential diagnostic; no receipt inputs
	logs          []*Log                                      // LOG0..LOG4 events, journaled to snapshots (reverted frames discard theirs)
}

// maxCallDepth is the TVM call-stack limit. TRON's MAX_DEPTH is 64 (NOT Ethereum's 1024);
// a frame at depth 64 cannot call deeper — the call fails and pushes 0.
const maxCallDepth = 64

// NewEVM builds an EVM over the given state and block context.
func NewEVM(state StateDB, block BlockContext, cfg VMConfig) *EVM {
	return &EVM{state: state, block: block, cfg: cfg}
}

// State returns the underlying account state.
func (evm *EVM) State() StateDB { return evm.state }

// SetRootTxID sets the 32-byte root transaction id used in CREATE address derivation.
func (evm *EVM) SetRootTxID(id []byte) { evm.rootTxID = id }

// SetPermissionReader wires the account-permission source the validatemultisign precompile
// (0x0a) reads. Left unset, 0x0a returns false.
func (evm *EVM) SetPermissionReader(p AccountPermissionReader) { evm.perm = p }

// SetEnergyFactor supplies the current-cycle penalty factor for each execution
// context (0..100000 basis points). The chain, not the header version or receipt,
// decides whether the feature is enabled and which factors apply.
func (evm *EVM) SetEnergyFactor(read func([]byte) uint64) { evm.energyFactor = read }

// SetBaseEnergyTracer observes each payable opcode before scaling or budget checks.
// Forwarded energy is not intrinsic opcode cost. A nil tracer (the node default) does nothing.
func (evm *EVM) SetBaseEnergyTracer(trace func(depth, pc int, op OpCode, base uint64)) {
	evm.traceBase = trace
}

// call/create energy constants (java-tron EnergyCost).
const (
	stipendCall = 2300  // free energy granted to a value-bearing child
	createData  = 200   // per-byte cost of deployed code
	vtCall      = 9000  // value-transfer surcharge
	newAcctCall = 25000 // surcharge to create a new callee account
	createGas   = 32000 // CREATE base
)

// callEnergyFor returns the energy to hand a child frame, lazily honoring
// ALLOW_TVM_COMPATIBLE_EVM + contractVersion==1 when supplied by StateDB.
func (evm *EVM) callEnergyFor(codeAddr []byte, requested, available uint64) (uint64, error) {
	cap6364 := evm.cfg.Forward6364
	if src, ok := evm.state.(interface {
		TVMForward6364(codeAddr []byte, preset bool) (bool, error)
	}); ok {
		var err error
		cap6364, err = src.TVMForward6364(codeAddr, evm.cfg.Forward6364)
		if err != nil {
			return 0, err
		}
	}
	if cap6364 {
		available -= available / 64
	}
	if requested < available {
		return requested, nil
	}
	return available, nil
}

// callKind distinguishes the CALL-family variants.
type callKind int

const (
	kindCall callKind = iota
	kindCallCode
	kindDelegate
	kindStatic
)

// doCall runs one CALL-family op. The op's base cost was charged by its gas function
// before exec; here we reserve the child budget from the meter, run the child frame
// against a state snapshot, refund unspent energy, and push success (1) or failure (0).
func (evm *EVM) doCall(in *interpreter, sc *scope, kind callKind, to []byte,
	value *uint256.Int, requested uint64, args []byte, outOff, outSize uint64) error {

	transfersValue := value != nil && !value.IsZero()
	if (kind == kindStatic || in.readOnly) && transfersValue {
		return ErrStaticStateChange
	}

	// OperationActions.exeCall expands the caller's output before entering
	// the child. callArgsMem already bounded and charged this range. Even a
	// fault with no returned bytes must leave it visible to MSIZE/RETURN.
	if outSize != 0 {
		sc.mem.resize(outOff + outSize)
	}

	available := in.meter.remaining()
	childGas, err := evm.callEnergyFor(sc.contract.CodeAddr, requested, available)
	if err != nil {
		return err
	}

	// Depth or insufficient balance: the call does not run; push 0, energy untouched.
	if evm.depth >= maxCallDepth ||
		(transfersValue && evm.state.GetBalance(sc.contract.Self).Lt(value)) {
		sc.returnData = nil
		return sc.stack.push(uint256.Int{})
	}

	in.meter.spend(childGas) // reserve (childGas <= available)
	budget := childGas
	if transfersValue {
		budget += stipendCall
	}

	snap := evm.state.Snapshot()
	logMark := len(evm.logs)

	child := &Contract{
		Origin: sc.contract.Origin,
		Input:  args,
		Value:  new(uint256.Int),
	}
	switch kind {
	case kindCall, kindStatic:
		child.Self, child.CodeAddr, child.Caller = to, to, sc.contract.Self
		if transfersValue {
			child.Value.Set(value)
		}
		child.Code = evm.state.GetCode(to)
	case kindCallCode:
		child.Self, child.CodeAddr, child.Caller = sc.contract.Self, to, sc.contract.Self
		if transfersValue {
			child.Value.Set(value)
		}
		child.Code = evm.state.GetCode(to)
	case kindDelegate:
		child.Self, child.CodeAddr, child.Caller = sc.contract.Self, to, sc.contract.Caller
		child.Value.Set(sc.contract.Value)
		child.Code = evm.state.GetCode(to)
	}

	// Value transfer is a real balance move only for CALL (CALLCODE is self->self).
	if kind == kindCall && transfersValue {
		evm.state.SubBalance(sc.contract.Self, value)
		evm.state.AddBalance(to, value)
	}

	// Precompiled contract: run natively instead of as bytecode.
	pcCfg := evm.cfg
	if string(to) == string(precompileAddr(0x20003)) || string(to) == string(precompileAddr(0x20009)) {
		if src, ok := evm.state.(interface {
			TVMCompatibleEVM(preset bool) (bool, error)
		}); ok {
			active, err := src.TVMCompatibleEVM(evm.cfg.Forward6364)
			if err != nil {
				evm.state.RevertToSnapshot(snap)
				evm.logs = evm.logs[:logMark]
				return err
			}
			pcCfg.Forward6364 = active
		}
	}
	pc := lookupPrecompile(to, pcCfg, evm.perm)
	if pc == nil {
		var err error
		pc, err = lookupResourcePrecompile(evm.state, to, child.Caller)
		if err != nil {
			evm.state.RevertToSnapshot(snap)
			evm.logs = evm.logs[:logMark]
			return err
		}
	}
	if pc == nil && !evm.cfg.AllowOsaka && string(to) == string(precompileAddr(0x0100)) {
		if src, ok := evm.state.(interface{ TVMP256Verify(int) (bool, error) }); ok {
			active, err := src.TVMP256Verify(sc.pc)
			if err != nil {
				evm.state.RevertToSnapshot(snap)
				evm.logs = evm.logs[:logMark]
				return err
			}
			if active {
				pc = p256Verify{}
			}
		}
	}
	if pc != nil {
		out, used, perr := runPrecompile(pc, child.Input, budget, evm.cfg)
		in.meter.restore(budget - used)
		if perr != nil {
			evm.state.RevertToSnapshot(snap)
			evm.logs = evm.logs[:logMark]
			sc.returnData = nil
			return sc.stack.push(uint256.Int{})
		}
		sc.returnData = out
		writeReturn(sc.mem, outOff, out, outSize)
		return sc.stack.push(*uint256.NewInt(1))
	}

	// Program.callToAddress emits a "call" even for an empty account.
	// Precompiles and calls rejected before dispatch emit no internal transaction.
	evm.internalNonce++
	res := &Result{}
	transient := transientFrame{parent: in.transient}
	if len(child.Code) > 0 {
		evm.depth++
		res = evm.run(child, budget, in.readOnly || kind == kindStatic, &transient)
		evm.depth--
	}
	in.penalty += res.EnergyPenalty // ProgramResult.merge includes reverted/faulted children's penalties
	in.mergeUsage(res.ContractUsage)

	in.meter.restore(budget - res.EnergyUsed)

	if res.Err != nil || res.Reverted {
		evm.state.RevertToSnapshot(snap)
		evm.logs = evm.logs[:logMark]
		if res.Err != nil {
			sc.returnData = nil
		} else {
			sc.returnData = res.Return
			writeReturn(sc.mem, outOff, res.Return, outSize)
		}
		return sc.stack.push(uint256.Int{})
	}
	transient.commit()
	sc.returnData = res.Return
	writeReturn(sc.mem, outOff, res.Return, outSize)
	return sc.stack.push(*uint256.NewInt(1))
}

// doCallToken executes CALLTOKEN (0xd0), mirroring java-tron OperationActions.callTokenAction
// + Program.callToAddress with TRC10 token transfer semantics.
func (evm *EVM) doCallToken(in *interpreter, sc *scope, to []byte,
	tokenValue, tokenID *uint256.Int, requested uint64, args []byte, outOff, outSize uint64) error {

	transfersValue := tokenValue != nil && !tokenValue.IsZero()
	if in.readOnly && transfersValue {
		return ErrStaticStateChange
	}

	if outSize != 0 {
		sc.mem.resize(outOff + outSize)
	}

	// Pre-AllowMultiSign: tokenId == 0 behaves as a normal TRX CALL.
	if !evm.cfg.AllowMultiSign && (tokenID == nil || tokenID.IsZero()) {
		return evm.doCall(in, sc, kindCall, to, tokenValue, requested, args, outOff, outSize)
	}

	available := in.meter.remaining()
	childGas, err := evm.callEnergyFor(sc.contract.CodeAddr, requested, available)
	if err != nil {
		return err
	}

	if evm.depth >= maxCallDepth {
		sc.returnData = nil
		return sc.stack.push(uint256.Int{})
	}

	// Program.callToAddress: endowment must fit in signed int64 (BigInteger.longValueExact).
	if !tokenValue.IsUint64() || tokenValue.Uint64() > math.MaxInt64 {
		if evm.cfg.AllowConstantinople {
			return ErrTransferFailed
		}
		return ErrInvalidTokenID
	}
	endowment := int64(tokenValue.Uint64())

	// Program.checkTokenId: under AllowMultiSign, CALLTOKEN requires tokenId in (1_000_000, MaxInt64].
	var tid int64
	if evm.cfg.AllowMultiSign {
		if tokenID == nil || !tokenID.IsUint64() || tokenID.Uint64() > math.MaxInt64 || tokenID.Uint64() <= minTokenID {
			if evm.cfg.AllowConstantinople {
				return ErrTransferFailed
			}
			return ErrInvalidTokenID
		}
		tid = int64(tokenID.Uint64())
	} else {
		tid = int64(tokenID.Uint64())
	}

	ts, hasTRC10 := evm.state.(trc10State)
	var senderBal int64
	if hasTRC10 {
		senderBal, err = ts.TVMTokenBalance(sc.contract.Self, tid)
		if err != nil {
			return err
		}
	}
	if senderBal < endowment {
		sc.returnData = nil
		return sc.stack.push(uint256.Int{})
	}

	in.meter.spend(childGas)
	budget := childGas
	if transfersValue {
		budget += stipendCall
	}

	snap := evm.state.Snapshot()
	logMark := len(evm.logs)

	if !bytes.Equal(sc.contract.Self, to) && endowment > 0 {
		if !hasTRC10 {
			evm.state.RevertToSnapshot(snap)
			evm.logs = evm.logs[:logMark]
			in.meter.restore(budget)
			if evm.cfg.AllowConstantinople {
				return ErrTransferFailed
			}
			return ErrInvalidTokenID
		}
		if err := ts.TVMTokenTransfer(sc.contract.Self, to, tid, endowment, evm.cfg.AllowSolidity059); err != nil {
			evm.state.RevertToSnapshot(snap)
			evm.logs = evm.logs[:logMark]
			in.meter.restore(budget)
			if errors.Is(err, ErrTransferFailed) && !evm.cfg.AllowConstantinople {
				return ErrInvalidTokenID
			}
			return err
		}
	}

	child := &Contract{
		Self:       to,
		CodeAddr:   to,
		Caller:     sc.contract.Self,
		Origin:     sc.contract.Origin,
		Value:      new(uint256.Int),
		TokenValue: tokenValue.Clone(),
		TokenID:    tokenID.Clone(),
		Input:      args,
		Code:       evm.state.GetCode(to),
	}

	// Precompiled contract lookup (matches OperationActions.exeCall).
	pcCfg := evm.cfg
	if string(to) == string(precompileAddr(0x20003)) || string(to) == string(precompileAddr(0x20009)) {
		if src, ok := evm.state.(interface {
			TVMCompatibleEVM(preset bool) (bool, error)
		}); ok {
			active, err := src.TVMCompatibleEVM(evm.cfg.Forward6364)
			if err != nil {
				evm.state.RevertToSnapshot(snap)
				evm.logs = evm.logs[:logMark]
				return err
			}
			pcCfg.Forward6364 = active
		}
	}
	pc := lookupPrecompile(to, pcCfg, evm.perm)
	if pc == nil {
		var err error
		pc, err = lookupResourcePrecompile(evm.state, to, child.Caller)
		if err != nil {
			evm.state.RevertToSnapshot(snap)
			evm.logs = evm.logs[:logMark]
			return err
		}
	}
	if pc == nil && !evm.cfg.AllowOsaka && string(to) == string(precompileAddr(0x0100)) {
		if src, ok := evm.state.(interface{ TVMP256Verify(int) (bool, error) }); ok {
			active, err := src.TVMP256Verify(sc.pc)
			if err != nil {
				evm.state.RevertToSnapshot(snap)
				evm.logs = evm.logs[:logMark]
				return err
			}
			if active {
				pc = p256Verify{}
			}
		}
	}
	if pc != nil {
		out, used, perr := runPrecompile(pc, child.Input, budget, evm.cfg)
		in.meter.restore(budget - used)
		if perr != nil {
			evm.state.RevertToSnapshot(snap)
			evm.logs = evm.logs[:logMark]
			sc.returnData = nil
			return sc.stack.push(uint256.Int{})
		}
		sc.returnData = out
		writeReturn(sc.mem, outOff, out, outSize)
		return sc.stack.push(*uint256.NewInt(1))
	}

	evm.internalNonce++
	res := &Result{}
	transient := transientFrame{parent: in.transient}
	if len(child.Code) > 0 {
		evm.depth++
		res = evm.run(child, budget, in.readOnly, &transient)
		evm.depth--
	}
	in.penalty += res.EnergyPenalty
	in.mergeUsage(res.ContractUsage)

	in.meter.restore(budget - res.EnergyUsed)

	if res.Err != nil || res.Reverted {
		evm.state.RevertToSnapshot(snap)
		evm.logs = evm.logs[:logMark]
		if res.Err != nil {
			sc.returnData = nil
		} else {
			sc.returnData = res.Return
			writeReturn(sc.mem, outOff, res.Return, outSize)
		}
		return sc.stack.push(uint256.Int{})
	}
	transient.commit()
	sc.returnData = res.Return
	writeReturn(sc.mem, outOff, res.Return, outSize)
	return sc.stack.push(*uint256.NewInt(1))
}

// doCreate runs CREATE/CREATE2: derive the new address, run the init code against a
// snapshot, charge code-deposit, and push the new address (or 0 on failure).
func (evm *EVM) doCreate(in *interpreter, sc *scope, value *uint256.Int, initCode, salt []byte, create2 bool) error {
	if in.readOnly {
		return ErrStaticStateChange
	}
	transfersValue := !value.IsZero()
	if evm.depth >= maxCallDepth ||
		(transfersValue && evm.state.GetBalance(sc.contract.Self).Lt(value)) {
		sc.returnData = nil
		return sc.stack.push(uint256.Int{})
	}

	var newAddr []byte
	if create2 {
		newAddr = create2Address(sc.contract.Self, salt, initCode)
	} else {
		newAddr = createAddress(evm.rootTxID, evm.internalNonce)
	}
	evm.internalNonce++ // both CREATE and CREATE2 emit a "create" before init code

	available := in.meter.remaining()
	childGas, err := evm.callEnergyFor(sc.contract.CodeAddr, available, available)
	if err != nil {
		return err
	}
	in.meter.spend(childGas)

	snap := evm.state.Snapshot()
	logMark := len(evm.logs)
	evm.state.CreateAccount(newAddr)
	// Program.createContractImpl inherits the version of the executing
	// program, not the block version or DELEGATECALL's storage owner.
	if src, ok := evm.state.(interface {
		TVMCreateVersion(codeAddr, sender, child []byte, create2 bool) error
	}); ok {
		if err := src.TVMCreateVersion(sc.contract.CodeAddr, sc.contract.Self, newAddr, create2); err != nil {
			evm.state.RevertToSnapshot(snap)
			return err
		}
	}
	if transfersValue {
		evm.state.SubBalance(sc.contract.Self, value)
		evm.state.AddBalance(newAddr, value)
	}

	child := &Contract{
		Self: newAddr, CodeAddr: newAddr, Caller: sc.contract.Self,
		Origin: sc.contract.Origin, Value: value, Code: initCode,
	}
	res := &Result{}
	transient := transientFrame{parent: in.transient}
	if len(initCode) != 0 {
		evm.depth++
		res = evm.run(child, childGas, false, &transient)
		evm.depth--
	}
	in.penalty += res.EnergyPenalty
	leftover := childGas - res.EnergyUsed

	if res.Err != nil || res.Reverted {
		evm.state.RevertToSnapshot(snap)
		evm.logs = evm.logs[:logMark]
		in.meter.restore(leftover)
		if res.Err != nil {
			sc.returnData = nil
		} else {
			sc.returnData = res.Return
		}
		return sc.stack.push(uint256.Int{})
	}

	deployCost := uint64(len(res.Return)) * createData
	if deployCost > leftover {
		// Not enough energy to store the returned code: creation fails, all child energy
		// consumed (no refund).
		evm.state.RevertToSnapshot(snap)
		evm.logs = evm.logs[:logMark]
		sc.returnData = nil
		return sc.stack.push(uint256.Int{})
	}
	transient.commit() // a failed code deposit also discards constructor writes
	in.mergeUsage(res.ContractUsage)
	in.meter.restore(leftover - deployCost)
	evm.state.SetCode(newAddr, res.Return)
	sc.returnData = nil
	return sc.stack.push(addrWord(newAddr))
}

// writeReturn copies up to outSize bytes of a child's return data into memory at outOff.
func writeReturn(mem *Memory, outOff uint64, data []byte, outSize uint64) {
	n := uint64(len(data))
	if n > outSize {
		n = outSize
	}
	if n > 0 {
		mem.set(outOff, data[:n])
	}
}

// Execute runs the top-level (transaction-entry) message frame.
func (evm *EVM) Execute(contract *Contract, input []byte, energyLimit uint64) *Result {
	evm.internalNonce = 0
	contract.Input = input
	if contract.CodeAddr == nil {
		contract.CodeAddr = contract.Self
	}
	// Never retain transient state on the EVM, even if the caller reuses it.
	return evm.run(contract, energyLimit, false, new(transientFrame))
}

// run builds an interpreter for a single frame and executes it.
func (evm *EVM) run(contract *Contract, energyLimit uint64, readOnly bool, transient *transientFrame) *Result {
	in := &interpreter{
		transient: transient,
		evm:       evm,
		cfg:       evm.cfg,
		block:     evm.block,
		meter:     newEnergyMeter(energyLimit),
		table:     opTable(),
		readOnly:  readOnly,
	}
	sc := &scope{contract: contract, stack: newStack(), mem: newMemory()}
	return in.runFrame(sc)
}
