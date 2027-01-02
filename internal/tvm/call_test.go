package tvm

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/holiman/uint256"
)

// ---- bytecode assembly helpers ----

func cat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func push1(b byte) []byte   { return []byte{0x60, b} }
func push3(v uint32) []byte { return []byte{0x62, byte(v >> 16), byte(v >> 8), byte(v)} }

// push20 pushes a 20-byte address body (the callee address without its 0x41 prefix).
func push20(addr21 []byte) []byte { return append([]byte{0x73}, addr21[1:21]...) }

const (
	opMSTORE = 0x52
	opRETURN = 0xf3
	opSTOP   = 0x00
	opCALL   = 0xf1
	opPOP    = 0x50
)

// retMem returns bytecode that RETURNs memory[0:32].
func retMem() []byte { return cat(push1(32), push1(0), []byte{opRETURN}) }

// TestCallReturnsCalleeData: caller CALLs a callee that returns 42, copies the callee's
// output into its own out buffer, and returns it.
func TestCallReturnsCalleeData(t *testing.T) {
	s := NewMemStateDB()
	callee := addr(0x02)
	// callee: PUSH1 42; PUSH1 0; MSTORE; PUSH1 32; PUSH1 0; RETURN
	s.SetCode(callee, cat(push1(42), push1(0), []byte{opMSTORE}, retMem()))

	caller := addr(0x01)
	// CALL(gas, callee, value=0, in=(0,0), out=(0,32)); then RETURN mem[0:32].
	code := cat(
		push1(32), // outSize
		push1(0),  // outOff
		push1(0),  // inSize
		push1(0),  // inOff
		push1(0),  // value
		push20(callee),
		push3(100000), // gas
		[]byte{opCALL},
		[]byte{opPOP},
		retMem(),
	)
	s.SetCode(caller, code)
	r := runOn(s, caller, code, nil, 1_000_000)
	if r.Err != nil {
		t.Fatalf("err = %v", r.Err)
	}
	if lastByte(r.Return) != 42 {
		t.Fatalf("return = %x, want ...2a", r.Return)
	}
}

// TestCallValueTransfer moves TRX from caller to callee.
func TestCallValueTransfer(t *testing.T) {
	s := NewMemStateDB()
	caller := addr(0x01)
	callee := addr(0x02)
	s.SetCode(callee, []byte{opSTOP})
	s.SetCode(caller, nil)
	s.AddBalance(caller, uint256.NewInt(1000))

	code := cat(
		push1(0),   // outSize
		push1(0),   // outOff
		push1(0),   // inSize
		push1(0),   // inOff
		push1(100), // value
		push20(callee),
		push3(100000), // gas
		[]byte{opCALL, opSTOP},
	)
	s.SetCode(caller, code)
	r := runOn(s, caller, code, nil, 1_000_000)
	if r.Err != nil {
		t.Fatalf("err = %v", r.Err)
	}
	if got := s.GetBalance(callee).Uint64(); got != 100 {
		t.Fatalf("callee balance = %d, want 100", got)
	}
	if got := s.GetBalance(caller).Uint64(); got != 900 {
		t.Fatalf("caller balance = %d, want 900", got)
	}
}

// TestStaticCallWriteProtection: a callee that SSTOREs faults under STATICCALL; the call
// reports failure (0) and no storage is written.
func TestStaticCallWriteProtection(t *testing.T) {
	s := NewMemStateDB()
	caller := addr(0x01)
	callee := addr(0x02)
	// callee: PUSH1 1; PUSH1 0; SSTORE; STOP
	s.SetCode(callee, []byte{0x60, 1, 0x60, 0, 0x55, opSTOP})

	// STATICCALL(gas, callee, in=(0,0), out=(0,0)); store success at slot 0; RETURN it.
	code := cat(
		push1(0), // outSize
		push1(0), // outOff
		push1(0), // inSize
		push1(0), // inOff
		push20(callee),
		push3(100000), // gas
		[]byte{0xfa},  // STATICCALL
		push1(0), []byte{opMSTORE},
		retMem(),
	)
	s.SetCode(caller, code)
	r := runOn(s, caller, code, nil, 1_000_000)
	if r.Err != nil {
		t.Fatalf("err = %v", r.Err)
	}
	if lastByte(r.Return) != 0 {
		t.Fatalf("static call success = %x, want 0 (write rejected)", r.Return)
	}
	if _, present := s.GetStorage(callee, [32]byte{}); present {
		t.Fatal("callee storage must be unchanged after static-call rejection")
	}
}

// TestCallRevertRollsBack: a callee that writes storage then REVERTs has its write rolled
// back, and the CALL reports failure (0).
func TestCallRevertRollsBack(t *testing.T) {
	s := NewMemStateDB()
	caller := addr(0x01)
	callee := addr(0x02)
	// callee: PUSH1 99; PUSH1 0; SSTORE; PUSH1 0; PUSH1 0; REVERT
	s.SetCode(callee, []byte{0x60, 99, 0x60, 0, 0x55, 0x60, 0, 0x60, 0, 0xfd})

	code := cat(
		push1(0), push1(0), push1(0), push1(0), push1(0), // out/in/value
		push20(callee), push3(100000),
		[]byte{opCALL},
		push1(0), []byte{opMSTORE},
		retMem(),
	)
	s.SetCode(caller, code)
	r := runOn(s, caller, code, nil, 1_000_000)
	if r.Err != nil {
		t.Fatalf("err = %v", r.Err)
	}
	if lastByte(r.Return) != 0 {
		t.Fatalf("reverting call success = %x, want 0", r.Return)
	}
	if _, present := s.GetStorage(callee, [32]byte{}); present {
		t.Fatal("callee storage write must roll back on REVERT")
	}
}

// TestCreateDeploysCode: CREATE runs init code that returns a 1-byte runtime ([STOP]) and
// the new account ends up holding that code; the returned address is non-zero.
func TestCreateDeploysCode(t *testing.T) {
	s := NewMemStateDB()
	caller := addr(0x01)

	// init code: PUSH1 0; PUSH1 0; MSTORE8; PUSH1 1; PUSH1 0; RETURN  -> returns [0x00]
	initCode := []byte{0x60, 0, 0x60, 0, 0x53, 0x60, 1, 0x60, 0, opRETURN}
	// 32-byte word holding initCode right-aligned (last len bytes).
	var word [32]byte
	copy(word[32-len(initCode):], initCode)

	code := cat(
		append([]byte{0x7f}, word[:]...), // PUSH32 word
		push1(0), []byte{opMSTORE},       // mem[0:32] = word
		push1(byte(len(initCode))),    // inSize
		push1(byte(32-len(initCode))), // inOff (where initCode starts)
		push1(0),                      // value
		[]byte{0xf0},                  // CREATE
		push1(0), []byte{opMSTORE},    // store returned address word
		retMem(),
	)
	s.SetCode(caller, code)
	r := runOn(s, caller, code, nil, 1_000_000)
	if r.Err != nil {
		t.Fatalf("err = %v", r.Err)
	}
	// returned address word: last 20 bytes must be non-zero.
	if bytes.Equal(r.Return[12:32], make([]byte, 20)) {
		t.Fatalf("CREATE returned zero address: %x", r.Return)
	}
	// The new contract (createAddress(nil, nonce=0)) must hold the deployed runtime [0x00].
	newAddr := createAddress(nil, 0)
	if got := s.GetCode(newAddr); !bytes.Equal(got, []byte{0x00}) {
		t.Fatalf("deployed code = %x, want 00", got)
	}
}

// TestCallDepthGuard verifies the depth-64 limit at the doCall boundary (white-box).
func TestCallDepthGuard(t *testing.T) {
	s := NewMemStateDB()
	callee := addr(0x02)
	s.SetCode(callee, []byte{opSTOP}) // succeeds, returns nothing
	evm := NewEVM(s, BlockContext{}, VMConfig{})
	in := &interpreter{evm: evm, meter: newEnergyMeter(1_000_000), table: opTable()}
	sc := &scope{contract: &Contract{Self: addr(0x01)}, stack: newStack(), mem: newMemory()}

	evm.depth = maxCallDepth // at the limit: the call must not run
	if err := evm.doCall(in, sc, kindCall, callee, nil, 100000, nil, 0, 0); err != nil {
		t.Fatal(err)
	}
	top, _ := sc.stack.pop()
	if !top.IsZero() {
		t.Fatal("call at depth limit must push 0")
	}

	evm.depth = 0 // below the limit: the call runs and succeeds
	if err := evm.doCall(in, sc, kindCall, callee, nil, 100000, nil, 0, 0); err != nil {
		t.Fatal(err)
	}
	top, _ = sc.stack.pop()
	if top.IsZero() {
		t.Fatal("call below depth limit must push 1 (success)")
	}
}

// The Nile proxy deployed in block 73957217 initialized via DELEGATECALL.
// Its receiver implementation became part of the CREATE2 init code used by
// ddb244a4... in block 73957517. Using nonce zero changes both addresses.
func TestNileDelegateCreateAddress(t *testing.T) {
	decode := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	root := decode("4f88e91675e0f8c2dfeeda58b4f5a7a276f06cf829e79f504a9034c370cd0edf")
	proxy := decode("415cb6968a133215eef50245912bc158cc7c4d02fd")
	implementation := decode("419a633999cad0abef33b0209ee146e8b21d008953")
	want := decode("41523525cf3d36adbcd512fafc1f4ad772e38e9a91")
	s := NewMemStateDB()
	// CREATE(0,0,0), return the address to the proxy.
	s.SetCode(implementation, cat([]byte{0x5f, 0x5f, 0x5f, 0xf0, 0x5f, 0x52}, retMem()))
	code := cat(push1(32), []byte{0x5f, 0x5f, 0x5f}, push20(implementation), []byte{0x5a, 0xf4, 0x50}, retMem())
	evm := NewEVM(s, BlockContext{}, LatestVMConfig())
	evm.SetRootTxID(root)
	res := evm.Execute(&Contract{Self: proxy, Code: code, Value: new(uint256.Int)}, nil, 500000)
	if res.Err != nil || res.Reverted || len(res.Return) != 32 || !bytes.Equal(res.Return[11:], want) || !s.Exist(want) {
		t.Fatalf("CREATE returned %x, err=%v", res.Return, res.Err)
	}
	init := cat(decode("602c3d8160093d39f33d3d3d3d363d3d37363d73"), res.Return[12:], decode("5af43d3d93803e602a57fd5bf3"))
	salt := decode("191e2364244649a62b47ae041ffcdd00b3299730fbcc35bf44d4942dd5a86ec1")
	if got := create2Address(proxy, salt, init); !bytes.Equal(got, decode("4174b6ab33817561917ba12ce662f407fb238cca32")) {
		t.Fatalf("wrong refund receiver %x", got)
	}
}

func TestCreateNonceAfterRevertedChild(t *testing.T) {
	s := NewMemStateDB()
	evm := NewEVM(s, BlockContext{}, LatestVMConfig())
	call := func(to []byte, value byte) []byte {
		return cat([]byte{0x5f, 0x5f, 0x5f, 0x5f}, push1(value), push20(to), push3(100000), []byte{0xf1, 0x50})
	}
	// Child CALLs an empty account then reverts. Both calls count, but a
	// precompile and a rejected over-balance CALL consume no nonce.
	s.SetCode(addr(2), cat(call(addr(3), 0), []byte{0x5f, 0x5f, 0xfd}))
	code := cat(call(addr(2), 0), call(precompileAddr(2), 0), call(addr(3), 1),
		[]byte{0x5f, 0x5f, 0x5f, 0xf0, 0x5f, 0x52}, retMem())
	for _, root := range [][]byte{bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)} {
		evm.SetRootTxID(root)
		r := evm.Execute(&Contract{Self: addr(1), Code: code, Value: new(uint256.Int)}, nil, 500000)
		if r.Err != nil || r.Reverted || len(r.Return) != 32 || !bytes.Equal(r.Return[11:], createAddress(root, 2)) {
			t.Fatalf("CREATE after reverted CALL returned %x, err=%v", r.Return, r.Err)
		}
	}
}

// TestCallStipendRefundOnEarlyFailure verifies java-tron Program.callToAddress
// behavior (reproduced from Mainnet #89,313,636 tx 1041): value-bearing CALL,
// CALLCODE, and CALLTOKEN refund STIPEND_CALL (2300) when rejected early for
// insufficient balance or call-depth limit, so net energy matches a call into
// an empty account (vtCall - stipendCall = 6700).
func TestCallStipendRefundOnEarlyFailure(t *testing.T) {
	// CALL(gas=0, to=callee, value=100, 0, 0, 0, 0); POP; STOP
	buildValCall := func(op byte, to []byte, val byte) []byte {
		return cat(
			push1(0), push1(0), push1(0), push1(0),
			push1(val), push20(to), push1(0),
			[]byte{op, 0x50, opSTOP},
		)
	}
	caller := addr(0x11)
	callee := addr(0x22)

	for _, op := range []byte{byte(CALL), byte(CALLCODE)} {
		// Funded EOA call (value > 0, empty callee): charges vtCall (9000) and restores stipendCall (2300).
		sFunded := NewMemStateDB()
		sFunded.CreateAccount(caller)
		sFunded.CreateAccount(callee)
		sFunded.AddBalance(caller, uint256.NewInt(1000))
		code := buildValCall(op, callee, 100)
		sFunded.SetCode(caller, code)
		rFunded := runOn(sFunded, caller, code, nil, 100_000)
		if rFunded.Err != nil || rFunded.Reverted {
			t.Fatalf("op 0x%x funded failed: err=%v rev=%v", op, rFunded.Err, rFunded.Reverted)
		}

		// Insufficient-balance call (value > balance): must refund stipendCall (2300),
		// consuming the exact same energy as the funded empty-callee call.
		sEmpty := NewMemStateDB()
		sEmpty.CreateAccount(caller)
		sEmpty.CreateAccount(callee)
		sEmpty.SetCode(caller, code)
		rEmpty := runOn(sEmpty, caller, code, nil, 100_000)
		if rEmpty.Err != nil || rEmpty.Reverted {
			t.Fatalf("op 0x%x empty failed: err=%v rev=%v", op, rEmpty.Err, rEmpty.Reverted)
		}
		if rEmpty.EnergyUsed != rFunded.EnergyUsed {
			t.Fatalf("op 0x%x insufficient-balance energy = %d, want %d (diff=%d)",
				op, rEmpty.EnergyUsed, rFunded.EnergyUsed, int64(rEmpty.EnergyUsed)-int64(rFunded.EnergyUsed))
		}

		// Depth-limit call (evm.depth == maxCallDepth) with value > 0: must also refund stipendCall.
		sDepth := NewMemStateDB()
		sDepth.CreateAccount(caller)
		sDepth.CreateAccount(callee)
		sDepth.AddBalance(caller, uint256.NewInt(1000))
		evm := NewEVM(sDepth, BlockContext{}, LatestVMConfig())
		in := &interpreter{evm: evm, meter: newEnergyMeter(100_000), table: opTable()}
		// Simulate gasCall already charging 40 + 9000 = 9040.
		if err := in.meter.spend(40 + vtCall); err != nil {
			t.Fatal(err)
		}
		sc := &scope{contract: &Contract{Self: caller}, stack: newStack(), mem: newMemory()}
		evm.depth = maxCallDepth
		kind := kindCall
		if op == byte(CALLCODE) {
			kind = kindCallCode
		}
		if err := evm.doCall(in, sc, kind, callee, uint256.NewInt(100), 0, nil, 0, 0); err != nil {
			t.Fatal(err)
		}
		if got, want := in.meter.used, uint64(40+vtCall-stipendCall); got != want {
			t.Fatalf("op 0x%x depth-limit meter.used = %d, want %d", op, got, want)
		}
	}

	// CALLTOKEN insufficient TRC10 balance must also match funded empty-callee energy.
	const tokenID = 1005212
	codeTok := buildCallTokenCode(callee, 100, tokenID)
	sTokFunded := NewMemStateDB()
	sTokFunded.CreateAccount(caller)
	sTokFunded.CreateAccount(callee)
	sTokFunded.SetTokenBalance(caller, tokenID, 500)
	rTokFunded := NewEVM(sTokFunded, BlockContext{Number: 100, Timestamp: 1000}, LatestVMConfig()).Execute(
		&Contract{Self: caller, Caller: addr(0x01), Origin: addr(0x01), Value: new(uint256.Int), Code: codeTok}, nil, 100_000)
	if rTokFunded.Err != nil || rTokFunded.Reverted {
		t.Fatalf("CALLTOKEN funded failed: err=%v rev=%v", rTokFunded.Err, rTokFunded.Reverted)
	}
	sTokEmpty := NewMemStateDB()
	sTokEmpty.CreateAccount(caller)
	sTokEmpty.CreateAccount(callee)
	rTokEmpty := NewEVM(sTokEmpty, BlockContext{Number: 100, Timestamp: 1000}, LatestVMConfig()).Execute(
		&Contract{Self: caller, Caller: addr(0x01), Origin: addr(0x01), Value: new(uint256.Int), Code: codeTok}, nil, 100_000)
	if rTokEmpty.Err != nil || rTokEmpty.Reverted {
		t.Fatalf("CALLTOKEN empty failed: err=%v rev=%v", rTokEmpty.Err, rTokEmpty.Reverted)
	}
	if rTokEmpty.EnergyUsed != rTokFunded.EnergyUsed {
		t.Fatalf("CALLTOKEN insufficient-balance energy = %d, want %d (diff=%d)",
			rTokEmpty.EnergyUsed, rTokFunded.EnergyUsed, int64(rTokEmpty.EnergyUsed)-int64(rTokFunded.EnergyUsed))
	}
}

// TestMainnet89313636SweeperExactEnergy reproduces Mainnet block #89,313,636
// tx[505] (funded sweep SUCCESS, 9225 energy) followed by tx[789] (empty
// wallet REVERT via payable(dest).transfer(amount), 9203 energy).
func TestMainnet89313636SweeperExactEnergy(t *testing.T) {
	mustHex := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	owner := mustHex("4138989f4c5db19736b3d0d8aad195de33ea048207")
	proxy := mustHex("41729336d10bfc3da64e7d10ec95ba73f7877c3a2c")
	impl := mustHex("41420428d1310ebd554ee45ff2d54bbbd3ac3c2043")
	dest := mustHex("41c4e6591dcdb0c38cac33cad614f5e3016b21137d")

	proxyCode := mustHex("363d3d373d3d3d363d73420428d1310ebd554ee45ff2d54bbbd3ac3c20435af43d82803e903d91602b57fd5bf3")
	implCode := mustHex("60806040526004361061007f5760003560e01c8063966f197c1161004e578063966f197c146101aa578063f2881e21146101bd578063f2fde38b146101d0578063f7e290a41461020a57600080fd5b806319ab453c1461008b5780635175f878146100c7578063715018a61461012a5780638da5cb5b1461015957600080fd5b3661008657005b600080fd5b34801561009757600080fd5b50d380156100a457600080fd5b50d280156100b157600080fd5b506100c56100c0366004610c20565b610244565b005b3480156100d357600080fd5b50d380156100e057600080fd5b50d280156100ed57600080fd5b5061010c6100fc366004610c42565b630a2ebf0f60e31b949350505050565b6040516001600160e01b031990911681526020015b60405180910390f35b34801561013657600080fd5b50d3801561014357600080fd5b50d2801561015057600080fd5b506100c5610250565b34801561016557600080fd5b50d3801561017257600080fd5b50d2801561017f57600080fd5b506000546201000090046001600160a01b03166040516001600160a01b039091168152602001610121565b6100c56101b8366004610d50565b6102db565b6100c56101cb366004610d02565b6106b1565b3480156101dc57600080fd5b50d380156101e957600080fd5b50d280156101f657600080fd5b506100c5610205366004610c20565b610871565b34801561021657600080fd5b50d3801561022357600080fd5b50d2801561023057600080fd5b506100c561023f366004610d02565b610970565b61024d81610a19565b50565b6000546001600160a01b036201000090910416331461028a5760405162461bcd60e51b815260040161028190610e44565b60405180910390fd5b60008054604051620100009091046001600160a01b0316907f8be0079c531659141344cd1fd0a4f28419497f9722a3daafe3b4186f6b6457e0908390a36000805462010000600160b01b0319169055565b6000546001600160a01b036201000090910416331461030c5760405162461bcd60e51b815260040161028190610e44565b835185511461031a57600080fd5b835183511461032857600080fd5b815183511461033657600080fd5b805182511461034457600080fd5b60005b85518110156106a95784818151811061036257610362610ef7565b6020026020010151600014156104575785818151811061038457610384610ef7565b60200260200101516001600160a01b031663a9059cbb8583815181106103ac576103ac610ef7565b60200260200101518584815181106103c6576103c6610ef7565b60200260200101516040518363ffffffff1660e01b81526004016103ff9291906001600160a01b03929092168252602082015260400190565b602060405180830381600087803b15801561041957600080fd5b505af115801561042d573d6000803e3d6000fd5b505050506040513d601f19601f820116820180604052508101906104519190610e22565b50610697565b84818151811061046957610469610ef7565b6020026020010151600114156105535785818151811061048b5761048b610ef7565b60200260200101516001600160a01b031663b88d4fde308684815181106104b4576104b4610ef7565b60200260200101518585815181106104ce576104ce610ef7565b60209081029190910101516040516001600160e01b031960e086901b1681526001600160a01b0393841660048201529290911660248301526044820152608060648201526000608482015260a401600060405180830381600087803b15801561053657600080fd5b505af115801561054a573d6000803e3d6000fd5b50505050610697565b84818151811061056557610565610ef7565b60200260200101516003141561064f5783818151811061058757610587610ef7565b60200260200101516001600160a01b03166108fc8483815181106105ad576105ad610ef7565b60200260200101519081150290604051600060405180830381858888f193505050501580156105e0573d6000803e3d6000fd5b508281815181106105f3576105f3610ef7565b602002602001015184828151811061060d5761060d610ef7565b60200260200101516001600160a01b03167f1a646868f368f13a9903d85b6d3c7fc7366487cd50853fcaa912a82511f1c23160405160405180910390a3610697565b60405162461bcd60e51b815260206004820152601960248201527f556e737570706f7274656420636f6e74726163742074797065000000000000006044820152606401610281565b806106a181610ece565b915050610347565b505050505050565b6000546001600160a01b03620100009091041633146106e25760405162461bcd60e51b815260040161028190610e44565b836107705760405163a9059cbb60e01b81526001600160a01b0384811660048301526024820184905286169063a9059cbb906044015b602060405180830381600087803b15801561073257600080fd5b505af1158015610746573d6000803e3d6000fd5b505050506040513d601f19601f8201168201806040525081019061076a9190610e22565b5061086a565b83600114156107f557604051635c46a7ef60e11b81523060048201526001600160a01b03848116602483015260448201839052608060648301526000608483015286169063b88d4fde9060a4015b600060405180830381600087803b1580156107d857600080fd5b505af11580156107ec573d6000803e3d6000fd5b5050505061086a565b836003141561064f5760405182906001600160a01b038516907f1a646868f368f13a9903d85b6d3c7fc7366487cd50853fcaa912a82511f1c23190600090a36040516001600160a01b0384169083156108fc029084906000818181858888f1935050505015801561076a573d6000803e3d6000fd5b5050505050565b6000546001600160a01b03620100009091041633146108a25760405162461bcd60e51b815260040161028190610e44565b6001600160a01b0381166109075760405162461bcd60e51b815260206004820152602660248201527f4f776e61626c653a206e6577206f776e657220697320746865207a65726f206160448201526564647265737360d01b6064820152608401610281565b600080546040516001600160a01b03808516936201000090930416917f8be0079c531659141344cd1fd0a4f28419497f9722a3daafe3b4186f6b6457e091a3600080546001600160a01b03909216620100000262010000600160b01b0319909216919091179055565b6000546001600160a01b03620100009091041633146109a15760405162461bcd60e51b815260040161028190610e44565b836109db5760405163095ea7b360e01b81526001600160a01b0384811660048301526024820184905286169063095ea7b390604401610718565b836001141561064f5760405163095ea7b360e01b81526001600160a01b0384811660048301526024820183905286169063095ea7b3906044016107be565b600054610100900460ff1680610a32575060005460ff16155b610a955760405162461bcd60e51b815260206004820152602e60248201527f496e697469616c697a61626c653a20636f6e747261637420697320616c72656160448201526d191e481a5b9a5d1a585b1a5e995960921b6064820152608401610281565b600054610100900460ff16158015610ab7576000805461ffff19166101011790555b6000805462010000600160b01b031916620100006001600160a01b0385169081029190911782556040519091907f8be0079c531659141344cd1fd0a4f28419497f9722a3daafe3b4186f6b6457e0908290a38015610b1b576000805461ff00191690555b5050565b600081356001600160a81b0381168114610b3857600080fd5b6001600160a01b031692915050565b600082601f830112610b5857600080fd5b81356020610b6d610b6883610eaa565b610e79565b80838252828201915082860187848660051b8901011115610b8d57600080fd5b60005b85811015610bb357610ba182610b1f565b84529284019290840190600101610b90565b5090979650505050505050565b600082601f830112610bd157600080fd5b81356020610be1610b6883610eaa565b80838252828201915082860187848660051b8901011115610c0157600080fd5b60005b85811015610bb357813584529284019290840190600101610c04565b600060208284031215610c3257600080fd5b610c3b82610b1f565b9392505050565b60008060008060808587031215610c5857600080fd5b610c6185610b1f565b93506020610c70818701610b1f565b935060408601359250606086013567ffffffffffffffff80821115610c9457600080fd5b818801915088601f830112610ca857600080fd5b813581811115610cba57610cba610f0d565b610ccc601f8201601f19168501610e79565b91508082528984828501011115610ce257600080fd5b808484018584013760008482840101525080935050505092959194509250565b600080600080600060a08688031215610d1a57600080fd5b610d2386610b1f565b945060208601359350610d3860408701610b1f565b94979396509394606081013594506080013592915050565b600080600080600060a08688031215610d6857600080fd5b853567ffffffffffffffff80821115610d8057600080fd5b610d8c89838a01610b47565b96506020880135915080821115610da257600080fd5b610dae89838a01610bc0565b95506040880135915080821115610dc457600080fd5b610dd089838a01610b47565b94506060880135915080821115610de657600080fd5b610df289838a01610bc0565b93506080880135915080821115610e0857600080fd5b50610e1588828901610bc0565b9150509295509295909350565b600060208284031215610e3457600080fd5b81518015158114610c3b57600080fd5b6020808252818101527f4f776e61626c653a2063616c6c6572206973206e6f7420746865206f776e6572604082015260600190565b604051601f8201601f1916810167ffffffffffffffff81118282101715610ea257610ea2610f0d565b604052919050565b600067ffffffffffffffff821115610ec457610ec4610f0d565b5060051b60200190565b6000600019821415610ef057634e487b7160e01b600052601160045260246000fd5b5060010190565b634e487b7160e01b600052603260045260246000fd5b634e487b7160e01b600052604160045260246000fdfea26474726f6e58221220d6b6ed6283d8101a93c566ce9dcee55424af244facf257278ddd0243c094d95864736f6c63430008060033")
	input := mustHex("f2881e21000000000000000000000000000000000000000000000000000000000000dead0000000000000000000000000000000000000000000000000000000000000003000000000000000000000000c4e6591dcdb0c38cac33cad614f5e3016b21137d00000000000000000000000000000000000000000000000000000000062484b10000000000000000000000000000000000000000000000000000000000000000")

	st := NewMemStateDB()
	st.CreateAccount(owner)
	st.CreateAccount(proxy)
	st.CreateAccount(impl)
	st.CreateAccount(dest)
	st.SetCode(proxy, proxyCode)
	st.SetCode(impl, implCode)
	st.AddBalance(proxy, uint256.NewInt(103056561))
	var slot0 [32]byte
	slot0[31] = 0x01
	copy(slot0[10:30], owner[1:])
	st.SetStorage(proxy, [32]byte{}, slot0)

	cfg := VMConfigForVersion(39)
	evm1 := NewEVM(st, BlockContext{Number: 89313636, Timestamp: 1798616049, Version: 39}, cfg)
	r1 := evm1.Execute(&Contract{Self: proxy, CodeAddr: proxy, Caller: owner, Origin: owner, Value: new(uint256.Int), Code: proxyCode}, input, 50000)
	if r1.Err != nil || r1.Reverted || r1.EnergyUsed != 9225 {
		t.Fatalf("tx[505] (funded) = err:%v rev:%v energy:%d, want SUCCESS energy 9225", r1.Err, r1.Reverted, r1.EnergyUsed)
	}

	evm2 := NewEVM(st, BlockContext{Number: 89313636, Timestamp: 1798616049, Version: 39}, cfg)
	r2 := evm2.Execute(&Contract{Self: proxy, CodeAddr: proxy, Caller: owner, Origin: owner, Value: new(uint256.Int), Code: proxyCode}, input, 50000)
	if r2.Err != nil || !r2.Reverted || r2.EnergyUsed != 9203 {
		t.Fatalf("tx[789] (empty) = err:%v rev:%v energy:%d, want REVERT energy 9203", r2.Err, r2.Reverted, r2.EnergyUsed)
	}
}
