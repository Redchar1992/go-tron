package actuator

import (
	"fmt"

	"github.com/holiman/uint256"

	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

const defaultConstantCallEnergy uint64 = 50_000_000

// normalizeTronAddress converts a 20-byte EVM address into a 21-byte 0x41 TRON address.
func normalizeTronAddress(addr []byte) []byte {
	if len(addr) == 20 {
		out := make([]byte, 21)
		out[0] = 0x41
		copy(out[1:], addr)
		return out
	}
	return append([]byte(nil), addr...)
}

// ConstantCall executes a pure read-only TVM call (for JSON-RPC eth_call /
// TriggerConstantContract) against the current state without flushing or mutating storage.
func ConstantCall(st *state.State, blk BlockContext, from, to, data []byte, callValue int64) ([]byte, bool, error) {
	if st == nil {
		return nil, false, fmt.Errorf("actuator: state is nil")
	}
	toAddr := normalizeTronAddress(to)
	if len(toAddr) != 21 {
		return nil, false, fmt.Errorf("actuator: invalid target address length %d", len(to))
	}
	var fromAddr []byte
	if len(from) == 0 {
		fromAddr = make([]byte, 21)
		fromAddr[0] = 0x41
	} else {
		fromAddr = normalizeTronAddress(from)
	}

	sdb := newVMStateDB(st, nil)
	sdb.blackHoleAddress = blk.BlackHoleAddress
	code := sdb.GetCode(toAddr)
	if len(code) == 0 {
		return nil, false, nil
	}

	cfg := tvm.VMConfigForVersion(blk.Version)
	if shanghai, ok, err := st.Properties.GetInt64([]byte("ALLOW_TVM_SHANGHAI")); err == nil && ok {
		cfg.AllowShanghai = shanghai == 1
	}
	if ms, ok, err := st.Properties.GetInt64([]byte("ALLOW_MULTI_SIGN")); err == nil && ok {
		cfg.AllowMultiSign = ms == 1
	}
	energyFee, haveFee, _ := st.Properties.GetInt64([]byte("ENERGY_FEE"))

	ctx := &Context{
		State: st,
		Block: blk,
	}
	meta, known, err := contractMetadata(ctx, toAddr)
	if err != nil {
		return nil, false, err
	}
	if !known {
		meta = nil
	}
	world := &vmExecutionState{
		metadata:     meta,
		chainIDState: &chainIDState{vmStateDB: sdb, genesis: blk.GenesisID, istanbulPreset: cfg.AllowIstanbul},
		ctx:          ctx,
		fee:          energyFee,
		haveFee:      haveFee,
		root:         toAddr,
	}
	blockCtx := tvm.BlockContext{
		Number:    blk.Number,
		Timestamp: blk.Timestamp / 1000,
		Coinbase:  blk.Witness,
		Version:   blk.Version,
	}
	if err := world.configureOptimizations(&cfg); err != nil {
		return nil, false, err
	}
	evm := tvm.NewEVM(world, blockCtx, cfg)
	evm.SetPermissionReader(accountPermissions{st})

	if callValue < 0 {
		return nil, false, fmt.Errorf("actuator: negative callValue")
	}
	val := uint256.NewInt(uint64(callValue))
	if callValue > 0 {
		for _, addr := range [][]byte{fromAddr, toAddr} {
			if err := sdb.load(addr).balanceErr; err != nil {
				return nil, false, err
			}
		}
		if sdb.TVMSpendableBalance(fromAddr).Lt(val) {
			return nil, false, ErrInsufficientBalance
		}
		sdb.SubBalance(fromAddr, val)
		sdb.AddBalance(toAddr, val)
	}
	frame := &tvm.Contract{
		Self:     toAddr,
		CodeAddr: toAddr,
		Caller:   fromAddr,
		Origin:   fromAddr,
		Value:    val,
		Code:     code,
	}
	// Never flush sdb; this call is strictly read-only.
	res := evm.Execute(frame, data, defaultConstantCallEnergy)
	if world.inputErr != nil {
		return nil, false, world.inputErr
	}
	if world.err != nil {
		return nil, false, world.err
	}
	reverted := res.Reverted || res.Err != nil
	if res.Err != nil && !res.Reverted {
		return append([]byte(nil), res.Return...), true, res.Err
	}
	return append([]byte(nil), res.Return...), reverted, nil
}
