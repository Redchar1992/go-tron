package tvm

import (
	"errors"
	"testing"

	"github.com/holiman/uint256"
)

func pushBytes(b []byte) []byte {
	op := byte(PUSH1) + byte(len(b)-1)
	out := make([]byte, 0, 1+len(b))
	out = append(out, op)
	out = append(out, b...)
	return out
}

func pushUint64(v uint64) []byte {
	w := uint256.NewInt(v)
	b := w.Bytes()
	if len(b) == 0 {
		b = []byte{0}
	}
	return pushBytes(b)
}

func testAddr(last byte) []byte {
	a := make([]byte, 21)
	a[0] = 0x41
	a[20] = last
	return a
}

// buildCallTokenCode builds bytecode that executes CALLTOKEN(gas, to, tokenVal, tokenID, 0, 0, 0, 64)
// and returns [success (32B), returnData[0..64) (64B)].
func buildCallTokenCode(to []byte, tokenVal, tokenID uint64) []byte {
	var code []byte
	// Stack bottom-to-top pushed in reverse of pop order:
	// outSize, outOff, inSize, inOff, tokenId, tokenVal, to, gas -> CALLTOKEN
	code = append(code, pushUint64(64)...)     // outSize
	code = append(code, pushUint64(32)...)     // outOff
	code = append(code, pushUint64(0)...)      // inSize
	code = append(code, pushUint64(0)...)      // inOff
	code = append(code, pushUint64(tokenID)...)
	code = append(code, pushUint64(tokenVal)...)
	code = append(code, pushBytes(to[1:])...)  // 20-byte body
	code = append(code, pushUint64(100000)...) // gas
	code = append(code, byte(CALLTOKEN))
	// Store success flag at mem[0..32), return mem[0..96)
	code = append(code, byte(PUSH1), 0x00, byte(MSTORE))
	code = append(code, byte(PUSH1), 96, byte(PUSH1), 0x00, byte(RETURN))
	return code
}

func TestCallTokenAndTokenBalance(t *testing.T) {
	const tokenID = 1005212

	caller := testAddr(0x21)
	sender := testAddr(0x22)
	eoa := testAddr(0x23)
	callee := testAddr(0x24)

	// Callee reads CALLTOKENVALUE, CALLTOKENID, and TOKENBALANCE(self, tokenID)
	// and returns [tokenValue (32B), tokenID (32B)].
	// Also checks TOKENBALANCE stack order: push address FIRST, tokenId SECOND (top).
	var calleeCode []byte
	calleeCode = append(calleeCode, byte(CALLTOKENVALUE), byte(PUSH1), 0x00, byte(MSTORE))
	calleeCode = append(calleeCode, byte(CALLTOKENID), byte(PUSH1), 0x20, byte(MSTORE))
	// Verify TOKENBALANCE(callee, tokenID) == 777 by storing it in slot 0:
	calleeCode = append(calleeCode, byte(ADDRESS))             // second on stack: address
	calleeCode = append(calleeCode, pushUint64(tokenID)...)    // top of stack: tokenId
	calleeCode = append(calleeCode, byte(TOKENBALANCE))
	calleeCode = append(calleeCode, byte(PUSH1), 0x00, byte(SSTORE))
	calleeCode = append(calleeCode, byte(PUSH1), 64, byte(PUSH1), 0x00, byte(RETURN))

	st := NewMemStateDB()
	st.CreateAccount(sender)
	st.SetTokenBalance(sender, tokenID, 1000)
	st.CreateAccount(callee)
	st.SetCode(callee, calleeCode)

	evm := NewEVM(st, BlockContext{Number: 100, Timestamp: 1000}, LatestVMConfig())

	// 1) CALLTOKEN to contract callee
	res := evm.Execute(&Contract{
		Self: sender, Caller: caller, Origin: caller,
		Value: new(uint256.Int), Code: buildCallTokenCode(callee, 777, tokenID),
	}, nil, 500_000)
	if res.Err != nil || res.Reverted {
		t.Fatalf("CALLTOKEN to contract failed: err=%v reverted=%v", res.Err, res.Reverted)
	}
	if len(res.Return) != 96 {
		t.Fatalf("return len = %d, want 96", len(res.Return))
	}
	var okW, valW, idW uint256.Int
	okW.SetBytes(res.Return[0:32])
	valW.SetBytes(res.Return[32:64])
	idW.SetBytes(res.Return[64:96])
	if okW.Uint64() != 1 || valW.Uint64() != 777 || idW.Uint64() != tokenID {
		t.Fatalf("unexpected CALLTOKEN return: ok=%d val=%d id=%d", okW.Uint64(), valW.Uint64(), idW.Uint64())
	}
	gotSender, _ := st.TVMTokenBalance(sender, tokenID)
	gotCallee, _ := st.TVMTokenBalance(callee, tokenID)
	if gotSender != 223 || gotCallee != 777 {
		t.Fatalf("balances after CALLTOKEN = (sender=%d, callee=%d), want (223, 777)", gotSender, gotCallee)
	}
	slot0, present := st.GetStorage(callee, [32]byte{})
	if !present || new(uint256.Int).SetBytes(slot0[:]).Uint64() != 777 {
		t.Fatalf("TOKENBALANCE stored in slot 0 = %x (present=%v), want 777", slot0, present)
	}

	// 2) CALLTOKEN to brand-new EOA creates the account under AllowSolidity059
	resEOA := evm.Execute(&Contract{
		Self: sender, Caller: caller, Origin: caller,
		Value: new(uint256.Int), Code: buildCallTokenCode(eoa, 123, tokenID),
	}, nil, 500_000)
	if resEOA.Err != nil || resEOA.Reverted {
		t.Fatalf("CALLTOKEN to new EOA failed: err=%v reverted=%v", resEOA.Err, resEOA.Reverted)
	}
	if !st.Exist(eoa) {
		t.Fatalf("new EOA was not created by CALLTOKEN")
	}
	gotEOA, _ := st.TVMTokenBalance(eoa, tokenID)
	if gotEOA != 123 {
		t.Fatalf("EOA TRC10 balance = %d, want 123", gotEOA)
	}
}

func TestCallTokenRevertInsufficientAndInvalidID(t *testing.T) {
	const tokenID = 1005212
	caller := testAddr(0x21)
	sender := testAddr(0x22)
	reverter := testAddr(0x25)

	st := NewMemStateDB()
	st.CreateAccount(sender)
	st.SetTokenBalance(sender, tokenID, 500)
	st.CreateAccount(reverter)
	st.SetCode(reverter, []byte{byte(PUSH1), 0, byte(PUSH1), 0, byte(REVERT)})

	evm := NewEVM(st, BlockContext{Number: 100, Timestamp: 1000}, LatestVMConfig())

	// Child REVERT rolls back TRC10 transfer and pushes 0.
	res := evm.Execute(&Contract{
		Self: sender, Caller: caller, Origin: caller,
		Value: new(uint256.Int), Code: buildCallTokenCode(reverter, 200, tokenID),
	}, nil, 500_000)
	if res.Err != nil || res.Reverted {
		t.Fatalf("outer should succeed when child reverts: err=%v reverted=%v", res.Err, res.Reverted)
	}
	var okW uint256.Int
	okW.SetBytes(res.Return[0:32])
	if okW.Uint64() != 0 {
		t.Fatalf("child revert ok flag = %d, want 0", okW.Uint64())
	}
	balS, _ := st.TVMTokenBalance(sender, tokenID)
	balR, _ := st.TVMTokenBalance(reverter, tokenID)
	if balS != 500 || balR != 0 {
		t.Fatalf("revert did not roll back TRC10 transfer: sender=%d reverter=%d", balS, balR)
	}

	// Insufficient TRC10 balance pushes 0 without faulting.
	resIns := evm.Execute(&Contract{
		Self: sender, Caller: caller, Origin: caller,
		Value: new(uint256.Int), Code: buildCallTokenCode(reverter, 9999, tokenID),
	}, nil, 500_000)
	if resIns.Err != nil || resIns.Reverted {
		t.Fatalf("insufficient balance should push 0, got err=%v rev=%v", resIns.Err, resIns.Reverted)
	}
	okW.SetBytes(resIns.Return[0:32])
	if okW.Uint64() != 0 {
		t.Fatalf("insufficient balance ok flag = %d, want 0", okW.Uint64())
	}

	// Invalid tokenId (<= 1_000_000) under AllowConstantinople -> ErrTransferFailed without spending all energy.
	resBad := evm.Execute(&Contract{
		Self: sender, Caller: caller, Origin: caller,
		Value: new(uint256.Int), Code: buildCallTokenCode(reverter, 10, 999_999),
	}, nil, 500_000)
	if !errors.Is(resBad.Err, ErrTransferFailed) {
		t.Fatalf("invalid tokenId err = %v, want ErrTransferFailed", resBad.Err)
	}
	if resBad.EnergyUsed >= 500_000 {
		t.Fatalf("ErrTransferFailed should preserve remaining energy, used=%d limit=500000", resBad.EnergyUsed)
	}

	// Gate off -> ErrInvalidOpcode.
	preCfg := VMConfig{}
	preEVM := NewEVM(st, BlockContext{Number: 1, Timestamp: 1000}, preCfg)
	resPre := preEVM.Execute(&Contract{
		Self: sender, Caller: caller, Origin: caller,
		Value: new(uint256.Int), Code: buildCallTokenCode(reverter, 10, tokenID),
	}, nil, 500_000)
	if !errors.Is(resPre.Err, ErrInvalidOpcode) {
		t.Fatalf("pre-TransferTrc10 CALLTOKEN err = %v, want ErrInvalidOpcode", resPre.Err)
	}
}
