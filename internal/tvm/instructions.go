package tvm

import (
	"sync"

	"github.com/holiman/uint256"

	"github.com/Redchar1992/go-tron/internal/crypto"
)

// Energy tiers (java-tron EnergyCost). These are the whole cost of a fixed-cost op.
const (
	gasZero    = 0
	gasSpecial = 1
	gasBase    = 2
	gasVeryLow = 3
	gasLow     = 5
	gasMid     = 8
	gasHigh    = 10
)

// operation is one entry in the jump table: its executor, its energy-cost function, and
// its stack effect. halts ends the frame; jumps means exec sets pc itself. enabled (when
// non-nil) gates the op on a hardfork flag — a disabled op faults as an invalid opcode.
type operation struct {
	exec    func(in *interpreter, sc *scope) error
	gas     func(in *interpreter, sc *scope) (uint64, error)
	pop     int
	push    int
	halts   bool
	jumps   bool
	enabled func(VMConfig) bool
}

// constGas returns a cost function for a fixed-cost op.
func constGas(c uint64) func(*interpreter, *scope) (uint64, error) {
	return func(*interpreter, *scope) (uint64, error) { return c, nil }
}

var (
	builtTable     *[256]*operation
	buildTableOnce sync.Once
)

// opTable builds the jump table once and caches it (concurrency-safe).
func opTable() *[256]*operation {
	buildTableOnce.Do(buildTable)
	return builtTable
}

func buildTable() {
	t := new([256]*operation)
	reg := func(op OpCode, e func(*interpreter, *scope) error, g func(*interpreter, *scope) (uint64, error), pop, push int) {
		t[op] = &operation{exec: e, gas: g, pop: pop, push: push}
	}

	// 0x00 — stop & arithmetic.
	t[STOP] = &operation{exec: opStop, gas: constGas(gasZero), halts: true}
	reg(ADD, opAdd, constGas(gasVeryLow), 2, 1)
	reg(MUL, opMul, constGas(gasLow), 2, 1)
	reg(SUB, opSub, constGas(gasVeryLow), 2, 1)
	reg(DIV, opDiv, constGas(gasLow), 2, 1)
	reg(SDIV, opSdiv, constGas(gasLow), 2, 1)
	reg(MOD, opMod, constGas(gasLow), 2, 1)
	reg(SMOD, opSmod, constGas(gasLow), 2, 1)
	reg(ADDMOD, opAddmod, constGas(gasMid), 3, 1)
	reg(MULMOD, opMulmod, constGas(gasMid), 3, 1)
	reg(EXP, opExp, gasExp, 2, 1)
	reg(SIGNEXTEND, opSignextend, constGas(gasLow), 2, 1)

	// 0x10 — comparison & bitwise.
	reg(LT, opLt, constGas(gasVeryLow), 2, 1)
	reg(GT, opGt, constGas(gasVeryLow), 2, 1)
	reg(SLT, opSlt, constGas(gasVeryLow), 2, 1)
	reg(SGT, opSgt, constGas(gasVeryLow), 2, 1)
	reg(EQ, opEq, constGas(gasVeryLow), 2, 1)
	reg(ISZERO, opIszero, constGas(gasVeryLow), 1, 1)
	reg(AND, opAnd, constGas(gasVeryLow), 2, 1)
	reg(OR, opOr, constGas(gasVeryLow), 2, 1)
	reg(XOR, opXor, constGas(gasVeryLow), 2, 1)
	reg(NOT, opNot, constGas(gasVeryLow), 1, 1)
	reg(BYTE, opByte, constGas(gasVeryLow), 2, 1)
	reg(SHL, opShl, constGas(gasVeryLow), 2, 1)
	reg(SHR, opShr, constGas(gasVeryLow), 2, 1)
	reg(SAR, opSar, constGas(gasVeryLow), 2, 1)
	reg(CLZ, opClz, constGas(gasLow), 1, 1)

	// 0x20 — KECCAK256.
	reg(KECCAK256, opKeccak256, gasKeccak256, 2, 1)

	// 0x30 — environment (context-free subset).
	reg(ADDRESS, opAddress, constGas(gasBase), 0, 1)
	reg(ORIGIN, opOrigin, constGas(gasBase), 0, 1)
	reg(CALLER, opCaller, constGas(gasBase), 0, 1)
	reg(CALLVALUE, opCallvalue, constGas(gasBase), 0, 1)
	reg(CALLDATALOAD, opCalldataload, constGas(gasVeryLow), 1, 1)
	reg(CALLDATASIZE, opCalldatasize, constGas(gasBase), 0, 1)
	reg(CALLDATACOPY, opCalldatacopy, gasCopy, 3, 0)
	reg(CODESIZE, opCodesize, constGas(gasBase), 0, 1)
	reg(CODECOPY, opCodecopy, gasCopy, 3, 0)
	reg(GASPRICE, opEnergyPrice, constGas(gasBase), 0, 1)
	reg(RETURNDATASIZE, opReturndatasize, constGas(gasBase), 0, 1)
	reg(RETURNDATACOPY, opReturndatacopy, gasReturndatacopy, 3, 0)

	// account access (cross-contract state).
	reg(BALANCE, opBalance, constGas(20), 1, 1)
	reg(EXTCODESIZE, opExtcodesize, constGas(20), 1, 1)
	reg(EXTCODEHASH, opExtcodehash, constGas(400), 1, 1)
	reg(EXTCODECOPY, opExtcodecopy, gasExtcodecopy, 4, 0)
	reg(SELFBALANCE, opSelfbalance, constGas(gasLow), 0, 1)

	// 0x40 — block context.
	reg(BLOCKHASH, opBlockHash, constGas(20), 1, 1)
	reg(COINBASE, opCoinbase, constGas(gasBase), 0, 1)
	reg(TIMESTAMP, opTimestamp, constGas(gasBase), 0, 1)
	reg(NUMBER, opNumber, constGas(gasBase), 0, 1)
	reg(DIFFICULTY, opZeroWord, constGas(gasBase), 0, 1) // TRON: always 0
	reg(GASLIMIT, opZeroWord, constGas(gasBase), 0, 1)   // TRON: always 0
	reg(CHAINID, opChainid, constGas(gasBase), 0, 1)
	reg(BASEFEE, opEnergyPrice, constGas(gasBase), 0, 1)
	reg(BLOBHASH, opBlobhash, constGas(gasVeryLow), 1, 1)
	reg(BLOBBASEFEE, opZeroWord, constGas(gasBase), 0, 1)

	// 0x50 — stack, memory, storage, flow.
	reg(POP, opPop, constGas(gasBase), 1, 0)
	reg(MLOAD, opMload, gasMload, 1, 1)
	reg(MSTORE, opMstore, gasMstore, 2, 0)
	reg(MSTORE8, opMstore8, gasMstore8, 2, 0)
	reg(SLOAD, opSload, constGas(gasSLOAD), 1, 1)
	reg(SSTORE, opSstore, gasSstore, 2, 0)
	t[JUMP] = &operation{exec: opJump, gas: constGas(gasMid), pop: 1, jumps: true}
	t[JUMPI] = &operation{exec: opJumpi, gas: constGas(gasHigh), pop: 2, jumps: true}
	reg(PC, opPc, constGas(gasBase), 0, 1)
	reg(MSIZE, opMsize, constGas(gasBase), 0, 1)
	reg(GAS, opGas, constGas(gasBase), 0, 1)
	reg(JUMPDEST, opJumpdest, constGas(gasSpecial), 0, 0)
	reg(TLOAD, opTload, constGas(100), 1, 1)
	reg(TSTORE, opTstore, constGas(100), 2, 0)
	reg(MCOPY, opMcopy, gasMcopy, 3, 0)
	reg(PUSH0, opZeroWord, constGas(gasBase), 0, 1)

	// 0x60–0x7f — PUSH1..PUSH32.
	for n := 0; n <= 31; n++ {
		op := OpCode(int(PUSH1) + n)
		size := n + 1
		t[op] = &operation{exec: makePush(size), gas: constGas(gasVeryLow), pop: 0, push: 1}
	}
	// 0x80–0x8f — DUP1..DUP16.
	for n := 1; n <= 16; n++ {
		op := OpCode(int(DUP1) + n - 1)
		t[op] = &operation{exec: makeDup(n), gas: constGas(gasVeryLow), pop: n, push: n + 1}
	}
	// 0x90–0x9f — SWAP1..SWAP16.
	for n := 1; n <= 16; n++ {
		op := OpCode(int(SWAP1) + n - 1)
		t[op] = &operation{exec: makeSwap(n), gas: constGas(gasVeryLow), pop: n + 1, push: n + 1}
	}

	// 0xd0 — TRON token (TRC10) ops.
	t[CALLTOKEN] = &operation{exec: opCalltoken, gas: gasCalltoken, pop: 8, push: 1}
	reg(TOKENBALANCE, opTokenbalance, constGas(20), 2, 1)
	reg(CALLTOKENVALUE, opCalltokenvalue, constGas(gasBase), 0, 1)
	reg(CALLTOKENID, opCalltokenid, constGas(gasBase), 0, 1)
	reg(ISCONTRACT, opIscontract, constGas(20), 1, 1) // v37 EnergyCost.getBalanceCost

	// 0xf0 — call frames, create, halts.
	t[CREATE] = &operation{exec: opCreate, gas: gasCreate, pop: 3, push: 1}
	t[CREATE2] = &operation{exec: opCreate2, gas: gasCreate2, pop: 4, push: 1}
	t[CALL] = &operation{exec: opCall, gas: gasCall, pop: 7, push: 1}
	t[CALLCODE] = &operation{exec: opCallcode, gas: gasCallcode, pop: 7, push: 1}
	t[DELEGATECALL] = &operation{exec: opDelegatecall, gas: gasCallNoValue, pop: 6, push: 1}
	t[STATICCALL] = &operation{exec: opStaticcall, gas: gasCallNoValue, pop: 6, push: 1}
	t[RETURN] = &operation{exec: opReturn, gas: gasReturn, pop: 2, halts: true}
	t[REVERT] = &operation{exec: opRevert, gas: gasReturn, pop: 2, halts: true}
	t[INVALID] = &operation{exec: opInvalid, gas: constGas(gasZero)}
	t[SELFDESTRUCT] = &operation{exec: opSelfDestruct, gas: gasSelfDestruct, pop: 1, halts: true}

	// 0xa0..0xa4 — LOG0..LOG4: pop offset+size and n topics (2+n), push nothing (see logs.go).
	for n := 0; n <= 4; n++ {
		t[LOG0+OpCode(n)] = &operation{exec: opLog(n), gas: gasLog(n), pop: 2 + n, push: 0}
	}

	// Hardfork/TIP gates: each opcode below faults as invalid until its flag is set.
	gate := func(op OpCode, fn func(VMConfig) bool) { t[op].enabled = fn }
	constantinople := func(c VMConfig) bool { return c.AllowConstantinople }
	gate(PUSH0, func(c VMConfig) bool { return c.AllowShanghai })
	noPreset := func(VMConfig) bool { return false } // require a native proposal reader
	gate(CLZ, noPreset)
	gate(BLOBHASH, noPreset)
	gate(BLOBBASEFEE, noPreset)
	gate(TLOAD, noPreset)
	gate(TSTORE, noPreset)
	gate(MCOPY, noPreset)
	gate(SHL, constantinople)
	gate(SHR, constantinople)
	gate(SAR, constantinople)
	gate(CREATE2, constantinople)
	gate(EXTCODEHASH, constantinople)
	gate(ISCONTRACT, noPreset)
	gate(CHAINID, func(c VMConfig) bool { return c.AllowIstanbul })
	gate(BASEFEE, func(c VMConfig) bool { return c.AllowLondon })
	gate(SELFBALANCE, func(c VMConfig) bool { return c.AllowIstanbul })
	transferTrc10 := func(c VMConfig) bool { return c.AllowTransferTrc10 }
	gate(CALLTOKEN, transferTrc10)
	gate(TOKENBALANCE, transferTrc10)
	gate(CALLTOKENVALUE, transferTrc10)
	gate(CALLTOKENID, transferTrc10)

	// Match the proposal gates and stack arities in OperationRegistry.
	// Keep the remaining unsupported operations on the deferred path.
	regStaking := func(op OpCode, pop, push int, fn func(VMConfig) bool) {
		t[op] = &operation{exec: opStakingDeferred, gas: constGas(gasZero), pop: pop, push: push, enabled: fn}
	}
	tvmFreeze := func(c VMConfig) bool { return c.AllowTvmFreeze }
	regStaking(FREEZE, 3, 1, tvmFreeze)
	regStaking(UNFREEZE, 2, 1, tvmFreeze)
	regStaking(FREEZEEXPIRETIME, 2, 1, tvmFreeze)
	tvmVote := func(c VMConfig) bool { return c.AllowTvmVote }
	t[VOTEWITNESS] = &operation{exec: opVoteWitness, gas: gasVoteWitness, pop: 4, push: 1, enabled: tvmVote}
	t[WITHDRAWREWARD] = &operation{exec: opWithdrawReward, gas: constGas(20000), pop: 0, push: 1, enabled: tvmVote}
	tvmFreezeV2 := func(c VMConfig) bool { return c.AllowTvmFreezeV2 }
	t[FREEZEBALANCEV2] = &operation{exec: opFreezeBalanceV2, gas: constGas(10000), pop: 2, push: 1, enabled: tvmFreezeV2}
	t[UNFREEZEBALANCEV2] = &operation{exec: opUnfreezeBalanceV2, gas: constGas(10000), pop: 2, push: 1, enabled: tvmFreezeV2}
	t[CANCELALLUNFREEZEV2] = &operation{exec: opCancelAllUnfreezeV2, gas: constGas(10000), pop: 0, push: 1, enabled: tvmFreezeV2}
	t[WITHDRAWEXPIREUNFREEZE] = &operation{exec: opWithdrawExpireUnfreeze, gas: constGas(10000), pop: 0, push: 1, enabled: tvmFreezeV2}
	t[DELEGATERESOURCE] = &operation{exec: opDelegateResource, gas: constGas(10000), pop: 3, push: 1, enabled: tvmFreezeV2}
	t[UNDELEGATERESOURCE] = &operation{exec: opUnDelegateResource, gas: constGas(10000), pop: 3, push: 1, enabled: tvmFreezeV2}

	builtTable = t
}

const gasSLOAD = 50

// ---- arithmetic ----

func opStop(in *interpreter, sc *scope) error { sc.stop = true; return nil }

func opAdd(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	y.Add(&x, y)
	return nil
}

func opMul(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	y.Mul(&x, y)
	return nil
}

func opSub(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	y.Sub(&x, y)
	return nil
}

func opDiv(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	y.Div(&x, y)
	return nil
}

func opSdiv(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	y.SDiv(&x, y)
	return nil
}

func opMod(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	y.Mod(&x, y)
	return nil
}

func opSmod(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	y.SMod(&x, y)
	return nil
}

func opAddmod(in *interpreter, sc *scope) error {
	a, _ := sc.stack.pop()
	b, _ := sc.stack.pop()
	m := sc.stack.peek(0)
	m.AddMod(&a, &b, m)
	return nil
}

func opMulmod(in *interpreter, sc *scope) error {
	a, _ := sc.stack.pop()
	b, _ := sc.stack.pop()
	m := sc.stack.peek(0)
	m.MulMod(&a, &b, m)
	return nil
}

func opExp(in *interpreter, sc *scope) error {
	base, _ := sc.stack.pop()
	exp := sc.stack.peek(0)
	exp.Exp(&base, exp)
	return nil
}

func opSignextend(in *interpreter, sc *scope) error {
	back, _ := sc.stack.pop()
	num := sc.stack.peek(0)
	num.ExtendSign(num, &back)
	return nil
}

// ---- comparison & bitwise ----

func setBool(z *uint256.Int, b bool) {
	if b {
		z.SetUint64(1)
	} else {
		z.Clear()
	}
}

func opLt(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	setBool(y, x.Lt(y))
	return nil
}

func opGt(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	setBool(y, x.Gt(y))
	return nil
}

func opSlt(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	setBool(y, x.Slt(y))
	return nil
}

func opSgt(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	setBool(y, x.Sgt(y))
	return nil
}

func opEq(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	setBool(y, x.Eq(y))
	return nil
}

func opIszero(in *interpreter, sc *scope) error {
	x := sc.stack.peek(0)
	setBool(x, x.IsZero())
	return nil
}

func opAnd(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	y.And(&x, y)
	return nil
}

func opOr(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	y.Or(&x, y)
	return nil
}

func opXor(in *interpreter, sc *scope) error {
	x, _ := sc.stack.pop()
	y := sc.stack.peek(0)
	y.Xor(&x, y)
	return nil
}

func opNot(in *interpreter, sc *scope) error {
	x := sc.stack.peek(0)
	x.Not(x)
	return nil
}

func opByte(in *interpreter, sc *scope) error {
	idx, _ := sc.stack.pop()
	val := sc.stack.peek(0)
	val.Byte(&idx)
	return nil
}

// shiftAmount returns min(shift, 256) as uint, so shifts >= 256 collapse correctly.
func shiftAmount(shift *uint256.Int) uint {
	if shift.LtUint64(256) {
		return uint(shift.Uint64())
	}
	return 256
}

func opShl(in *interpreter, sc *scope) error {
	shift, _ := sc.stack.pop()
	value := sc.stack.peek(0)
	value.Lsh(value, shiftAmount(&shift))
	return nil
}

func opShr(in *interpreter, sc *scope) error {
	shift, _ := sc.stack.pop()
	value := sc.stack.peek(0)
	value.Rsh(value, shiftAmount(&shift))
	return nil
}

func opSar(in *interpreter, sc *scope) error {
	shift, _ := sc.stack.pop()
	value := sc.stack.peek(0)
	value.SRsh(value, shiftAmount(&shift))
	return nil
}

func opClz(_ *interpreter, sc *scope) error {
	word := sc.stack.peek(0)
	// The unsigned bit length of zero is 0, so CLZ(0) is 256.
	word.SetUint64(uint64(256 - word.BitLen()))
	return nil
}

// ---- KECCAK256 ----

func opKeccak256(in *interpreter, sc *scope) error {
	offset, _ := sc.stack.pop()
	size := sc.stack.peek(0)
	data := sc.mem.get(offset.Uint64(), size.Uint64())
	size.SetBytes(crypto.Keccak256(data))
	return nil
}

// ---- environment ----

func opAddress(in *interpreter, sc *scope) error {
	if in.cfg.AllowMultiSign {
		return sc.stack.push(addrWord20(sc.contract.Self))
	}
	return sc.stack.push(addrWord(sc.contract.Self))
}

func opOrigin(in *interpreter, sc *scope) error {
	if in.cfg.AllowMultiSign {
		return sc.stack.push(addrWord20(sc.contract.Origin))
	}
	return sc.stack.push(addrWord(sc.contract.Origin))
}

func opCaller(in *interpreter, sc *scope) error {
	// OperationActions.callerAction always truncates the 21-byte 0x41 TRON
	// address to its 20-byte EVM body (DataWord.getLast20Bytes()).
	return sc.stack.push(addrWord20(sc.contract.Caller))
}

func opCallvalue(in *interpreter, sc *scope) error {
	v := new(uint256.Int)
	if sc.contract.Value != nil {
		v.Set(sc.contract.Value)
	}
	return sc.stack.push(*v)
}

func opCalldataload(in *interpreter, sc *scope) error {
	off := sc.stack.peek(0)
	var buf [32]byte
	if off.IsUint64() {
		copyDataAt(buf[:], sc.contract.Input, off.Uint64(), 32)
	}
	off.SetBytes(buf[:])
	return nil
}

func opCalldatasize(in *interpreter, sc *scope) error {
	var w uint256.Int
	w.SetUint64(uint64(len(sc.contract.Input)))
	return sc.stack.push(w)
}

func opCodesize(in *interpreter, sc *scope) error {
	var w uint256.Int
	w.SetUint64(uint64(len(sc.contract.Code)))
	return sc.stack.push(w)
}

func opCalldatacopy(in *interpreter, sc *scope) error {
	memOff, _ := sc.stack.pop()
	dataOff, _ := sc.stack.pop()
	length, _ := sc.stack.pop()
	out := make([]byte, length.Uint64())
	copyDataAt(out, sc.contract.Input, clampU64(dataOff), length.Uint64())
	sc.mem.set(memOff.Uint64(), out)
	return nil
}

func opCodecopy(in *interpreter, sc *scope) error {
	memOff, _ := sc.stack.pop()
	codeOff, _ := sc.stack.pop()
	length, _ := sc.stack.pop()
	out := make([]byte, length.Uint64())
	copyDataAt(out, sc.contract.Code, clampU64(codeOff), length.Uint64())
	sc.mem.set(memOff.Uint64(), out)
	return nil
}

// Optional execution-world hooks, not changes to the shared StateDB interface.
// CALLCODE/DELEGATECALL run the destination's program in the caller's storage.
type priceSource interface {
	TVMLondon() (bool, error)
	TVMPrice(op OpCode, codeAddr []byte) (uint64, error)
}

func opEnergyPrice(in *interpreter, sc *scope) error {
	op := OpCode(sc.contract.Code[sc.pc])
	source, ok := in.evm.state.(priceSource)
	if !ok {
		if op == GASPRICE {
			return opZeroWord(in, sc) // standalone diagnostic world: no compatibility proposal
		}
		return errMissingPrice
	}
	price, err := source.TVMPrice(op, sc.contract.CodeAddr)
	if err != nil {
		return err
	}
	var w uint256.Int
	w.SetUint64(price)
	return sc.stack.push(w)
}

func opReturndatasize(in *interpreter, sc *scope) error {
	var w uint256.Int
	w.SetUint64(uint64(len(sc.returnData)))
	return sc.stack.push(w)
}

func opCoinbase(in *interpreter, sc *scope) error {
	return sc.stack.push(addrWord(in.block.Coinbase))
}

func opTimestamp(in *interpreter, sc *scope) error {
	var w uint256.Int
	w.SetUint64(uint64(in.block.Timestamp))
	return sc.stack.push(w)
}

func opNumber(in *interpreter, sc *scope) error {
	var w uint256.Int
	w.SetUint64(uint64(in.block.Number))
	return sc.stack.push(w)
}

func opZeroWord(in *interpreter, sc *scope) error {
	return sc.stack.push(uint256.Int{})
}

// v37 blobHashAction consumes the entire index and pushes zero. Replace
// the checked top slot in place; no index conversion or blob lookup.
func opBlobhash(_ *interpreter, sc *scope) error {
	sc.stack.peek(0).Clear()
	return nil
}

func opChainid(in *interpreter, sc *scope) error {
	var w uint256.Int
	if in.block.ChainID != nil {
		w.Set(in.block.ChainID)
	}
	return sc.stack.push(w)
}

// ---- stack / memory / storage / flow ----

func opPop(in *interpreter, sc *scope) error {
	_, err := sc.stack.pop()
	return err
}

func opMload(in *interpreter, sc *scope) error {
	off := sc.stack.peek(0)
	b := sc.mem.get(off.Uint64(), 32)
	off.SetBytes(b)
	return nil
}

func opMstore(in *interpreter, sc *scope) error {
	off, _ := sc.stack.pop()
	val, _ := sc.stack.pop()
	sc.mem.set32(off.Uint64(), val.Bytes32())
	return nil
}

func opMstore8(in *interpreter, sc *scope) error {
	off, _ := sc.stack.pop()
	val, _ := sc.stack.pop()
	sc.mem.set(off.Uint64(), []byte{byte(val.Uint64())})
	return nil
}

func opMcopy(_ *interpreter, sc *scope) error {
	dst, _ := sc.stack.pop()
	src, _ := sc.stack.pop()
	length, _ := sc.stack.pop()
	if length.IsZero() {
		return nil // offsets need not fit in uint64
	}
	// gasMcopy checked both ranges before charging. Grow once, then use
	// Go's overlap-safe copy (equivalent to reading a snapshot first).
	d, s, n := dst.Uint64(), src.Uint64(), length.Uint64()
	sc.mem.resize(max(d, s) + n)
	copy(sc.mem.store[d:d+n], sc.mem.store[s:s+n])
	return nil
}

func opSload(in *interpreter, sc *scope) error {
	slot := sc.stack.peek(0)
	v, _ := in.evm.state.GetStorage(sc.contract.Self, slot.Bytes32())
	slot.SetBytes(v[:])
	return nil
}

func opSstore(in *interpreter, sc *scope) error {
	if in.readOnly {
		return ErrStaticStateChange
	}
	slot, _ := sc.stack.pop()
	val, _ := sc.stack.pop()
	in.evm.state.SetStorage(sc.contract.Self, slot.Bytes32(), val.Bytes32())
	return nil
}

func opJump(in *interpreter, sc *scope) error {
	dest, _ := sc.stack.pop()
	return jumpTo(in, sc, &dest)
}

func opJumpi(in *interpreter, sc *scope) error {
	dest, _ := sc.stack.pop()
	cond, _ := sc.stack.pop()
	if cond.IsZero() {
		sc.pc++ // fall through
		return nil
	}
	return jumpTo(in, sc, &dest)
}

func jumpTo(in *interpreter, sc *scope, dest *uint256.Int) error {
	if !dest.IsUint64() {
		return ErrBadJumpDest
	}
	d := dest.Uint64()
	if d >= uint64(len(sc.contract.Code)) || !in.dests[d] {
		return ErrBadJumpDest
	}
	sc.pc = int(d)
	return nil
}

func opPc(in *interpreter, sc *scope) error {
	var w uint256.Int
	w.SetUint64(uint64(sc.pc))
	return sc.stack.push(w)
}

func opMsize(in *interpreter, sc *scope) error {
	var w uint256.Int
	w.SetUint64(uint64(sc.mem.Len()))
	return sc.stack.push(w)
}

func opGas(in *interpreter, sc *scope) error {
	var w uint256.Int
	w.SetUint64(in.meter.remaining())
	return sc.stack.push(w)
}

func opJumpdest(in *interpreter, sc *scope) error { return nil }

func makePush(size int) func(*interpreter, *scope) error {
	return func(in *interpreter, sc *scope) error {
		code := sc.contract.Code
		start := sc.pc + 1
		var buf [32]byte
		for i := 0; i < size; i++ {
			if start+i < len(code) {
				buf[32-size+i] = code[start+i]
			}
		}
		var w uint256.Int
		w.SetBytes(buf[:])
		sc.pc += size // immediate bytes; the loop adds the final +1
		return sc.stack.push(w)
	}
}

func makeDup(n int) func(*interpreter, *scope) error {
	return func(in *interpreter, sc *scope) error { return sc.stack.dup(n) }
}

func makeSwap(n int) func(*interpreter, *scope) error {
	return func(in *interpreter, sc *scope) error { return sc.stack.swap(n) }
}

func opReturn(in *interpreter, sc *scope) error {
	off, _ := sc.stack.pop()
	size, _ := sc.stack.pop()
	sc.ret = sc.mem.get(off.Uint64(), size.Uint64())
	sc.stop = true
	return nil
}

func opRevert(in *interpreter, sc *scope) error {
	off, _ := sc.stack.pop()
	size, _ := sc.stack.pop()
	sc.ret = sc.mem.get(off.Uint64(), size.Uint64())
	sc.reverted = true
	sc.stop = true
	return nil
}

func opInvalid(in *interpreter, sc *scope) error { return ErrInvalidOpcode }

// ---- account access (M3.1: cross-contract state) ----

func opBalance(in *interpreter, sc *scope) error {
	a := sc.stack.peek(0)
	a.Set(in.evm.state.GetBalance(wordToAddr(a)))
	return nil
}

func opSelfbalance(in *interpreter, sc *scope) error {
	if src, ok := in.evm.state.(interface {
		TVMSelfBalance([]byte, int) (*uint256.Int, error)
	}); ok {
		balance, err := src.TVMSelfBalance(sc.contract.Self, sc.pc)
		if err != nil {
			return err
		}
		return sc.stack.push(*balance)
	}
	return sc.stack.push(*in.evm.state.GetBalance(sc.contract.Self))
}

func opExtcodesize(in *interpreter, sc *scope) error {
	a := sc.stack.peek(0)
	a.SetUint64(uint64(in.evm.state.GetCodeSize(wordToAddr(a))))
	return nil
}

func opExtcodehash(in *interpreter, sc *scope) error {
	a := sc.stack.peek(0)
	addr := wordToAddr(a)
	if src, ok := in.evm.state.(extCodeHashSource); ok {
		h, err := src.TVMExtCodeHash(addr, sc.pc)
		if err != nil {
			return err
		}
		a.SetBytes(h[:])
		return nil
	}
	if !in.evm.state.Exist(addr) {
		a.Clear()
		return nil
	}
	h := in.evm.state.GetCodeHash(addr)
	a.SetBytes(h[:])
	return nil
}

func opExtcodecopy(in *interpreter, sc *scope) error {
	addr, _ := sc.stack.pop()
	memOff, _ := sc.stack.pop()
	codeOff, _ := sc.stack.pop()
	length, _ := sc.stack.pop()
	code := in.evm.state.GetCode(wordToAddr(&addr))
	out := make([]byte, length.Uint64())
	copyDataAt(out, code, clampU64(codeOff), length.Uint64())
	sc.mem.set(memOff.Uint64(), out)
	return nil
}

func opIscontract(in *interpreter, sc *scope) error {
	src, ok := in.evm.state.(isContractSource)
	if !ok {
		return ErrInvalidOpcode
	}
	a := sc.stack.peek(0)
	present, err := src.TVMIsContract(wordToAddr(a), sc.pc)
	if err != nil {
		return err
	}
	setBool(a, present)
	return nil
}

// ---- return data ----

func opReturndatacopy(in *interpreter, sc *scope) error {
	memOff, _ := sc.stack.pop()
	dataOff, _ := sc.stack.pop()
	length, _ := sc.stack.pop()
	end, err := memAccessSize(&dataOff, &length)
	if err != nil {
		return err
	}
	if end > uint64(len(sc.returnData)) {
		return ErrReturnDataOutOfBounds
	}
	out := make([]byte, length.Uint64())
	copyDataAt(out, sc.returnData, dataOff.Uint64(), length.Uint64())
	sc.mem.set(memOff.Uint64(), out)
	return nil
}

// ---- TRC10 token operations (0xd0..0xd3) ----

const minTokenID = 1_000_000

func opCalltokenvalue(in *interpreter, sc *scope) error {
	if sc.contract.TokenValue != nil {
		return sc.stack.push(*sc.contract.TokenValue)
	}
	return sc.stack.push(uint256.Int{})
}

func opCalltokenid(in *interpreter, sc *scope) error {
	if sc.contract.TokenID != nil {
		return sc.stack.push(*sc.contract.TokenID)
	}
	return sc.stack.push(uint256.Int{})
}

func opTokenbalance(in *interpreter, sc *scope) error {
	// java-tron OperationActions.tokenBalanceAction: pops tokenId first (top),
	// then address second.
	tokenIDW, _ := sc.stack.pop()
	addrW := sc.stack.peek(0)
	var tokenID int64
	if in.cfg.AllowMultiSign {
		// java-tron Program.checkTokenIdInTokenBalance:
		// signed 256-bit value must fit in int64, and must be > MIN_TOKEN_ID (1_000_000).
		if tokenIDW[3]&(1<<63) != 0 {
			// Two's-complement negative word: fits in signed int64 only if high 193 bits are all 1.
			if tokenIDW[3] != ^uint64(0) || tokenIDW[2] != ^uint64(0) || tokenIDW[1] != ^uint64(0) || tokenIDW[0] < (1<<63) {
				if in.cfg.AllowConstantinople {
					return ErrTransferFailed
				}
				return ErrInvalidTokenID
			}
			return ErrInvalidTokenID
		}
		if !tokenIDW.IsUint64() || tokenIDW.Uint64() > (1<<63-1) {
			if in.cfg.AllowConstantinople {
				return ErrTransferFailed
			}
			return ErrInvalidTokenID
		}
		tokenID = int64(tokenIDW.Uint64())
		if tokenID <= minTokenID {
			return ErrInvalidTokenID
		}
	} else {
		tokenID = int64(tokenIDW.Uint64())
	}
	if ts, ok := in.evm.state.(trc10State); ok {
		bal, err := ts.TVMTokenBalance(wordToAddr(addrW), tokenID)
		if err != nil {
			return err
		}
		if bal < 0 {
			bal = 0
		}
		addrW.SetUint64(uint64(bal))
		return nil
	}
	addrW.Clear()
	return nil
}

func opCalltoken(in *interpreter, sc *scope) error {
	gasW, _ := sc.stack.pop()
	addrW, _ := sc.stack.pop()
	tokenValue, _ := sc.stack.pop()
	tokenID, _ := sc.stack.pop()
	inOff, _ := sc.stack.pop()
	inSize, _ := sc.stack.pop()
	outOff, _ := sc.stack.pop()
	outSize, _ := sc.stack.pop()
	args := sc.mem.get(inOff.Uint64(), inSize.Uint64())
	return in.evm.doCallToken(in, sc, wordToAddr(&addrW), &tokenValue, &tokenID, clampU64(gasW), args, outOff.Uint64(), outSize.Uint64())
}

// ---- CALL family ----

func opCall(in *interpreter, sc *scope) error {
	gasW, _ := sc.stack.pop()
	addrW, _ := sc.stack.pop()
	value, _ := sc.stack.pop()
	inOff, _ := sc.stack.pop()
	inSize, _ := sc.stack.pop()
	outOff, _ := sc.stack.pop()
	outSize, _ := sc.stack.pop()
	args := sc.mem.get(inOff.Uint64(), inSize.Uint64())
	return in.evm.doCall(in, sc, kindCall, wordToAddr(&addrW), &value, clampU64(gasW), args, outOff.Uint64(), outSize.Uint64())
}

func opCallcode(in *interpreter, sc *scope) error {
	gasW, _ := sc.stack.pop()
	addrW, _ := sc.stack.pop()
	value, _ := sc.stack.pop()
	inOff, _ := sc.stack.pop()
	inSize, _ := sc.stack.pop()
	outOff, _ := sc.stack.pop()
	outSize, _ := sc.stack.pop()
	args := sc.mem.get(inOff.Uint64(), inSize.Uint64())
	return in.evm.doCall(in, sc, kindCallCode, wordToAddr(&addrW), &value, clampU64(gasW), args, outOff.Uint64(), outSize.Uint64())
}

func opDelegatecall(in *interpreter, sc *scope) error {
	gasW, _ := sc.stack.pop()
	addrW, _ := sc.stack.pop()
	inOff, _ := sc.stack.pop()
	inSize, _ := sc.stack.pop()
	outOff, _ := sc.stack.pop()
	outSize, _ := sc.stack.pop()
	args := sc.mem.get(inOff.Uint64(), inSize.Uint64())
	return in.evm.doCall(in, sc, kindDelegate, wordToAddr(&addrW), nil, clampU64(gasW), args, outOff.Uint64(), outSize.Uint64())
}

func opStaticcall(in *interpreter, sc *scope) error {
	gasW, _ := sc.stack.pop()
	addrW, _ := sc.stack.pop()
	inOff, _ := sc.stack.pop()
	inSize, _ := sc.stack.pop()
	outOff, _ := sc.stack.pop()
	outSize, _ := sc.stack.pop()
	args := sc.mem.get(inOff.Uint64(), inSize.Uint64())
	return in.evm.doCall(in, sc, kindStatic, wordToAddr(&addrW), nil, clampU64(gasW), args, outOff.Uint64(), outSize.Uint64())
}

// ---- CREATE ----

func opCreate(in *interpreter, sc *scope) error {
	value, _ := sc.stack.pop()
	inOff, _ := sc.stack.pop()
	inSize, _ := sc.stack.pop()
	initCode := sc.mem.get(inOff.Uint64(), inSize.Uint64())
	return in.evm.doCreate(in, sc, &value, initCode, nil, false)
}

func opCreate2(in *interpreter, sc *scope) error {
	value, _ := sc.stack.pop()
	inOff, _ := sc.stack.pop()
	inSize, _ := sc.stack.pop()
	salt, _ := sc.stack.pop()
	initCode := sc.mem.get(inOff.Uint64(), inSize.Uint64())
	saltB := salt.Bytes32()
	return in.evm.doCreate(in, sc, &value, initCode, saltB[:], true)
}

// copyDataAt copies into dst (already sized) `length` bytes of src starting at srcOff,
// zero-filling past the end of src — the EVM CALLDATACOPY/CODECOPY/CALLDATALOAD rule.
func copyDataAt(dst, src []byte, srcOff, length uint64) {
	for i := uint64(0); i < length && i < uint64(len(dst)); i++ {
		j := srcOff + i
		if j >= srcOff && j < uint64(len(src)) { // j>=srcOff guards uint64 wrap
			dst[i] = src[j]
		}
	}
}
