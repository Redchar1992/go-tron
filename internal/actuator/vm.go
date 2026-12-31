package actuator

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/holiman/uint256"
	"google.golang.org/protobuf/proto"

	gotroncrypto "github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

// Receipt is the outcome of a VM-executed transaction: the energy split (M3.3 Bill) plus
// the execution result. M3.5b threads these into the differential fixtures; for now they
// let the pipeline (and tests) observe what the VM did.
type Receipt struct {
	// TxID identifies the transaction that produced this receipt. It lets an offline
	// mainnet fixture match receipts by identity instead of relying on positional order.
	TxID            []byte
	EnergyLimit     int64 // total pre-execution budget, including allowed deployer stake
	BaseEnergy      int64 // TVM execution cost before a dynamic penalty or any billing split
	Energy          resource.Receipt
	Origin          []byte // deployment owner or the metadata actually used for the energy split
	ContractAddress []byte // 21-byte 0x41 address (deployed addr for CreateSmartContract)
	Return          []byte
	Result          string // normalized SUCCESS/REVERT/fault result
	FaultPC         int
	FaultOp         byte
	Reverted        bool
	VMError         string
	Logs            []*tvm.Log // LOG0..LOG4 events; empty when the top-level frame reverted
	// StorageWrites is the net address -> slot -> value delta that survived the top-level
	// execution. Reverted frames disappear before this is collected.
	StorageWrites  map[string]map[string]string
	StorageChanges []StorageChange // ordered net changes, including transaction-local preimages
}

// vmActuator executes CreateSmartContract (create=true) and TriggerSmartContract on the
// TVM. It is the M3.5a bridge wiring the finished internal/tvm engine into the actuator
// pipeline: build a StateDB over the node stores, run the EVM, apply the energy bill, and
// flush on success.
//
// M3.5a deliberately simplifies the parts that need historical resource state or dynamic
// properties (all deferred to later M3.5 slices, and marked below):
//   - staked-energy derivation is wired (M3.5d, see energy.go) and now reads the network
//     globals from the PropertyStore (total energy weight / current limit). On a
//     from-genesis chain TOTAL_ENERGY_WEIGHT is still 0 (freeze actuators that grow it are a
//     later milestone), so the derivation evaluates to 0 and the caller burns ALL consumed
//     energy as TRX at the configured price — origin-pays / free-energy splitting activates
//     automatically once the weight becomes positive;
//   - deployment metadata is persisted alongside runtime code, so trigger calls can split
//     energy between caller and contract origin; older code-only stores explicitly fall back
//     to caller-only billing;
//   - validation is minimal (unpack only).
type vmActuator struct{ create bool }

func (a vmActuator) Validate(ctx *Context) error {
	if a.create {
		csc := new(core.CreateSmartContract)
		if err := ctx.Contract.GetParameter().UnmarshalTo(csc); err != nil {
			return fmt.Errorf("unpack CreateSmartContract: %w", err)
		}
		if csc.GetNewContract() == nil {
			return fmt.Errorf("actuator: CreateSmartContract has no new_contract")
		}
		if len(csc.GetOwnerAddress()) == 0 {
			return fmt.Errorf("actuator: CreateSmartContract missing owner")
		}
		return nil
	}
	tsc := new(core.TriggerSmartContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(tsc); err != nil {
		return fmt.Errorf("unpack TriggerSmartContract: %w", err)
	}
	if len(tsc.GetContractAddress()) == 0 {
		return fmt.Errorf("actuator: TriggerSmartContract missing contract address")
	}
	return nil
}

func (a vmActuator) Execute(ctx *Context) error {
	sdb := newVMStateDB(ctx.State, ctx.Block.Provider)
	sdb.blackHoleAddress = ctx.Block.BlackHoleAddress

	var owner, contractAddr, code, input []byte
	var callValue, callTokenValue, tokenID, consumeUserPercent, originEnergyLimit int64
	var origin []byte
	var versionMetadata, deployedMetadata *core.SmartContract

	if a.create {
		csc := new(core.CreateSmartContract)
		if err := ctx.Contract.GetParameter().UnmarshalTo(csc); err != nil {
			return fmt.Errorf("unpack CreateSmartContract: %w", err)
		}
		sc := csc.GetNewContract()
		owner = csc.GetOwnerAddress()
		contractAddr = tvm.CreateContractAddress(owner, ctx.TxID)
		code = sc.GetBytecode()
		callValue = sc.GetCallValue()
		callTokenValue = csc.GetCallTokenValue()
		tokenID = csc.GetTokenId()
		consumeUserPercent = sc.GetConsumeUserResourcePercent()
		originEnergyLimit = sc.GetOriginEnergyLimit()
		origin = append([]byte(nil), owner...)
		deployedMetadata = proto.Clone(sc).(*core.SmartContract)
	} else {
		tsc := new(core.TriggerSmartContract)
		if err := ctx.Contract.GetParameter().UnmarshalTo(tsc); err != nil {
			return fmt.Errorf("unpack TriggerSmartContract: %w", err)
		}
		owner = tsc.GetOwnerAddress()
		contractAddr = tsc.GetContractAddress()
		code = sdb.GetCode(contractAddr)
		input = tsc.GetData()
		callValue = tsc.GetCallValue()
		callTokenValue = tsc.GetCallTokenValue()
		tokenID = tsc.GetTokenId()
		metadata, versionKnown, err := contractMetadata(ctx, contractAddr)
		if err != nil {
			return err
		}
		if versionKnown {
			versionMetadata = metadata
		}
		if metadata != nil {
			consumeUserPercent = metadata.GetConsumeUserResourcePercent()
			originEnergyLimit = metadata.GetOriginEnergyLimit()
			origin = append([]byte(nil), metadata.GetOriginAddress()...)
		}
		// ContractCapsule clamps the stored caller percentage when reading it.
		consumeUserPercent = min(max(consumeUserPercent, 0), 100)
	}

	// Derive the caller's currently-available staked energy from stored account state
	// (see energy.go). The network globals come from the PropertyStore; the freeze
	// actuators (freeze.go) grow TOTAL_ENERGY_WEIGHT and per-account stakes, so on a chain
	// that has seen FreezeBalanceContract(ENERGY) this is non-zero and the caller pays from
	// stake before burning TRX. Resource "now" is LATEST_BLOCK_HEADER_TIMESTAMP — the
	// PREVIOUS block's timestamp during processing (java-tron getLatestBlockHeaderTimestamp
	// semantics; see PropertyStore) — not this block's header time.
	props, err := energyDynamicPropsFromState(ctx.State)
	if err != nil {
		return fmt.Errorf("actuator: read energy properties: %w", err)
	}
	nowMs, err := ctx.State.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return fmt.Errorf("actuator: read header timestamp: %w", err)
	}
	// Energy price is the dynamic ENERGY_FEE. Any positive proposal rate applies;
	// unset/nonpositive falls back to 100. The historical price is seeded
	// per replay height (M3.5e §4.1) so a real block's burn matches its era's price.
	// Preserve presence for opcodes. The resource budget and bill below still
	// receive precisely the old raw value (zero when locally unset).
	energyFee, haveFee, err := ctx.State.Properties.GetInt64([]byte("ENERGY_FEE"))
	if err != nil {
		return fmt.Errorf("actuator: read energy fee: %w", err)
	}
	callerAcct, err := energyPayer(ctx.State, owner)
	if err != nil {
		return fmt.Errorf("actuator: caller energy account: %w", err)
	}
	callerStake := stakedEnergyInput(callerAcct, nowMs, props)
	callerEnergy, callerGlobal, err := props.window.VMStake(callerStake)
	if err != nil {
		return fmt.Errorf("actuator: caller energy: %w", err)
	}
	samePayer := a.create || len(origin) == 0 || bytes.Equal(origin, owner)
	fixed := resource.FixedEnergyRatio(ctx.Block.Number)
	var originEnergy int64
	var originAcct *core.Account
	if !samePayer {
		originAcct, err = energyPayer(ctx.State, origin)
		if err != nil {
			return fmt.Errorf("actuator: origin energy account: %w", err)
		}
		if originAcct == nil && tvm.VMConfigForVersion(ctx.Block.Version).AllowConstantinople {
			// A missing creator after Constantinople is explicitly caller-only.
			samePayer, fixed = true, true
		} else if !fixed || consumeUserPercent < 100 {
			originEnergy, _, err = props.window.VMStake(stakedEnergyInput(originAcct, nowMs, props))
			if err != nil {
				return fmt.Errorf("actuator: origin energy: %w", err)
			}
		}
	}
	pricing := resource.EnergyBudget{Fixed: fixed, SamePayer: samePayer, Balance: int64(sdb.TVMSpendableBalance(owner).Uint64()),
		CallValue: callValue, FeeLimit: ctx.Tx.GetRawData().GetFeeLimit(), Price: energyFee,
		CallerLeft: callerEnergy, CallerGlobal: callerGlobal, CallerFrozenSun: callerStake.FrozenBalanceForEnergy,
		OriginLeft: originEnergy, Percent: consumeUserPercent, RawOriginLimit: originEnergyLimit}
	energyLimit, err := pricing.Limit()
	if err != nil {
		return fmt.Errorf("actuator: VM energy budget: %w", err)
	}
	var budget uint64
	if energyLimit > 0 {
		budget = uint64(energyLimit)
	}

	blockCtx := tvm.BlockContext{
		Number:    ctx.Block.Number,
		Timestamp: ctx.Block.Timestamp / 1000, // ProgramInvokeFactory.java: block header ms -> VM seconds
		Coinbase:  ctx.Block.Witness,
		Version:   ctx.Block.Version,
	}
	value := uint256.NewInt(uint64(callValue))

	// Proposal parameter 76 controls PUSH0. An explicit zero overrides the version
	// preset. A checkpoint fails on a missing native property; only a local
	// world with no stored switch falls back to its diagnostic preset.
	cfg := tvm.VMConfigForVersion(blockCtx.Version)
	shanghai, ok, err := ctx.State.Properties.GetInt64([]byte("ALLOW_TVM_SHANGHAI"))
	if err != nil {
		return fmt.Errorf("actuator: Shanghai switch: %w", err)
	}
	if ok {
		if shanghai != 0 && shanghai != 1 {
			return fmt.Errorf("actuator: invalid ALLOW_TVM_SHANGHAI %d", shanghai)
		}
		cfg.AllowShanghai = shanghai == 1
	}
	if !ctx.State.DB.IsCheckpointView() {
		if trc10, trc10OK, err := ctx.State.Properties.GetInt64([]byte("ALLOW_TVM_TRANSFER_TRC10")); err != nil {
			return fmt.Errorf("actuator: AllowTvmTransferTrc10 switch: %w", err)
		} else if trc10OK {
			if trc10 != 0 && trc10 != 1 {
				return fmt.Errorf("actuator: invalid ALLOW_TVM_TRANSFER_TRC10 %d", trc10)
			}
			cfg.AllowTransferTrc10 = trc10 == 1
		}
		if ms, msOK, err := ctx.State.Properties.GetInt64([]byte("ALLOW_MULTI_SIGN")); err != nil {
			return fmt.Errorf("actuator: AllowMultiSign switch: %w", err)
		} else if msOK {
			if ms != 0 && ms != 1 {
				return fmt.Errorf("actuator: invalid ALLOW_MULTI_SIGN %d", ms)
			}
			cfg.AllowMultiSign = ms == 1
		}
	}
	if !cfg.AllowTransferTrc10 {
		callTokenValue = 0
		tokenID = 0
	} else {
		if callTokenValue < 0 {
			return fmt.Errorf("actuator: tokenValue must be >= 0, got %d", callTokenValue)
		}
		if cfg.AllowMultiSign {
			if tokenID != 0 && tokenID <= 1_000_000 {
				return fmt.Errorf("actuator: tokenId must be > 1000000, got %d", tokenID)
			}
			if callTokenValue > 0 && tokenID == 0 {
				return fmt.Errorf("actuator: invalid arguments with tokenValue = %d, tokenId = 0", callTokenValue)
			}
		}
	}

	// Snapshot before any state mutation so a revert/fault restores the pre-call state
	// (including TRX/TRC10 value transfers). The energy burn is applied AFTER the revert
	// so it still costs the caller even on a reverted execution (java-tron semantics).
	snap := sdb.Snapshot()
	if a.create {
		sdb.CreateAccount(contractAddr)
	}
	if callValue > 0 {
		ownerBal := sdb.TVMSpendableBalance(owner)
		if ownerBal.Lt(value) {
			return fmt.Errorf("actuator: %w: callValue %d exceeds balance %s", ErrInsufficientBalance, callValue, ownerBal)
		}
		sdb.SubBalance(owner, value)
		sdb.AddBalance(contractAddr, value)
	}
	if callTokenValue > 0 {
		ownerTokenBal, err := sdb.TVMTokenBalance(owner, tokenID)
		if err != nil {
			return err
		}
		if ownerTokenBal < callTokenValue {
			return fmt.Errorf("actuator: insufficient asset \"%d\": %d < %d", tokenID, ownerTokenBal, callTokenValue)
		}
		if err := sdb.TVMTokenTransfer(owner, contractAddr, tokenID, callTokenValue, cfg.AllowSolidity059); err != nil {
			return fmt.Errorf("actuator: transfer TRC10 token %d: %w", tokenID, err)
		}
	}
	// A native read set need not contain unrelated proposal rows. Only
	// executed instructions or contract creation require them here.
	world := &vmExecutionState{
		chainIDState: &chainIDState{vmStateDB: sdb, genesis: ctx.Block.GenesisID, istanbulPreset: cfg.AllowIstanbul},
		ctx:          ctx, fee: energyFee, haveFee: haveFee,
		root: contractAddr, metadata: versionMetadata,
	}
	if a.create {
		if err := world.prepareDeployment(deployedMetadata); err != nil {
			return err
		}
	}
	if err := world.configureOptimizations(&cfg); err != nil {
		return err
	}
	evm := tvm.NewEVM(world, blockCtx, cfg)
	evm.SetRootTxID(ctx.TxID)
	params, err := ctx.State.Properties.DynamicEnergy()
	if err != nil {
		return fmt.Errorf("actuator: dynamic energy parameters: %w", err)
	}
	var meter *resource.CycleMeter
	if params != nil {
		meter, err = resource.NewCycleMeter(*params, func(addr []byte) (resource.ContractEnergyState, error) {
			s, err := ctx.State.Contracts.GetEnergyState(addr)
			if errors.Is(err, db.ErrNotFound) {
				if ctx.Block.Provider != nil && !(a.create && bytes.Equal(addr, contractAddr)) {
					return s, fmt.Errorf("actuator: missing historical dynamic energy state for %x", addr)
				}
				return resource.ContractEnergyState{}, nil // new local context
			}
			return s, err
		})
		if err != nil {
			return err
		}
		evm.SetEnergyFactor(meter.Factor)
	}
	evm.SetPermissionReader(accountPermissions{ctx.State}) // validatemultisign (0x0a) state source
	frame := &tvm.Contract{
		Self:       contractAddr,
		CodeAddr:   contractAddr,
		Caller:     owner,
		Origin:     owner,
		Value:      value,
		TokenValue: uint256.NewInt(uint64(callTokenValue)),
		TokenID:    uint256.NewInt(uint64(tokenID)),
		Code:       code,
	}
	// VMActuator reserves the caller and creator limits before the first
	// instruction. Staged Stake 2.0 reads and writes share this DB overlay.
	nowSlot := callerStake.NowSlot
	var callerReserve, originReserve *resource.EnergyReservation
	var optimize bool
	reserving := props.window.Stake2 && fixed && (a.create || len(code) != 0)
	if reserving {
		optimize, err = ctx.State.Properties.AllowTVMResourceOptimization()
		if err != nil {
			return err
		}
		ctx.State.DB.BuildSession()
		defer func() {
			if reserving {
				ctx.State.DB.Revoke()
			}
		}()
		callerAmount, originAmount := pricing.Reservations(energyLimit)
		callerReserve, err = props.reserve(ctx.State, callerAcct, callerAmount, nowSlot)
		if err != nil {
			return fmt.Errorf("actuator: reserve caller energy: %w", err)
		}
		if !samePayer {
			originReserve, err = props.reserve(ctx.State, originAcct, originAmount, nowSlot)
			if err != nil {
				return fmt.Errorf("actuator: reserve origin energy: %w", err)
			}
		}
	}
	var res *tvm.Result
	// java-tron VMActuator.java:180-191 & 681: OUT_OF_TIME is a non-deterministic
	// producer CPU-wall-clock timeout recorded in the sealed block's receipt.
	// Verifying fullnodes honor it by reverting all VM state mutations and
	// charging the full energy limit (program.spendAllEnergy()).
	sealedOutOfTime := false
	if !ctx.State.DB.IsCheckpointView() {
		if rets := ctx.Tx.GetRet(); len(rets) > 0 && rets[0].GetContractRet() == core.Transaction_Result_OUT_OF_TIME {
			sealedOutOfTime = true
		}
	}
	if sealedOutOfTime {
		res = &tvm.Result{
			EnergyUsed: budget,
			Err:        tvm.ErrOutOfTime,
			FaultPC:    -1,
		}
	} else if a.create {
		res = evm.ExecuteCreate(frame, budget)
	} else {
		res = evm.Execute(frame, input, budget)
	}
	// A missing input is not a chargeable VM fault, even if an inner CALL
	// caught the failure and the outer frame returned successfully.
	if world.inputErr != nil {
		return world.inputErr
	}
	if world.err != nil {
		return fmt.Errorf("actuator: CHAINID: %w", world.err)
	}
	if res.EnergyPenalty > res.EnergyUsed {
		return fmt.Errorf("actuator: dynamic penalty exceeds total energy")
	}
	reverted := res.Err != nil || res.Reverted
	rollbackState := reverted
	if !rollbackState && ctx.Block.EnforceBlockRevert {
		if rets := ctx.Tx.GetRet(); len(rets) > 0 {
			ret := rets[0].GetContractRet()
			if ret != core.Transaction_Result_SUCCESS &&
				ret != core.Transaction_Result_DEFAULT &&
				ret != core.Transaction_Result_UNKNOWN {
				rollbackState = true
			}
		}
	}
	if meter != nil && !rollbackState {
		if err := meter.Commit(res.ContractUsage, ctx.State.Contracts.PutEnergyState); err != nil {
			return fmt.Errorf("actuator: dynamic energy state: %w", err)
		}
	}
	if rollbackState {
		sdb.RevertToSnapshot(snap)
		if reserving {
			ctx.State.DB.Revoke()
			reserving = false
			callerReserve, originReserve = nil, nil
		}
	}

	bill := resource.Bill{
		EnergyUsed:         int64(res.EnergyUsed),
		CallerEnergy:       callerEnergy,
		OriginEnergy:       originEnergy,
		CallerIsOrigin:     samePayer,
		ConsumeUserPercent: consumeUserPercent,
		OriginEnergyLimit:  pricing.OriginBillLimit(),
		EnergyPrice:        energyFee,
	}.Compute()
	bill.EnergyPenaltyTotal = int64(res.EnergyPenalty)
	if bill.EnergyFee > 0 {
		fee := uint256.NewInt(uint64(bill.EnergyFee))
		if cur := sdb.TVMSpendableBalance(owner); cur.Lt(fee) {
			sdb.SubBalance(owner, cur)
		} else {
			sdb.SubBalance(owner, fee)
		}
	}

	if err := sdb.Flush(); err != nil {
		return fmt.Errorf("actuator: vm state flush: %w", err)
	}
	if !rollbackState && deployedMetadata != nil && !sdb.load(contractAddr).destroyChild {
		deployedMetadata.OriginAddress = append([]byte(nil), owner...)
		deployedMetadata.ContractAddress = append([]byte(nil), contractAddr...)
		deployedMetadata.Bytecode = append([]byte(nil), code...)
		// RepositoryImpl.saveCode updates metadata only under Constantinople.
		if tvm.VMConfigForVersion(ctx.Block.Version).AllowConstantinople {
			deployedMetadata.CodeHash = gotroncrypto.Keccak256(res.Return)
		}
		// VMActuator.create() leaves trx_hash unset on top-level CreateSmartContract;
		// only in-VM CREATE2 sets trx_hash (Program.java:854, vm_price.go).
		if err := ctx.State.Contracts.PutMetadata(deployedMetadata); err != nil {
			return fmt.Errorf("actuator: contract metadata flush: %w", err)
		}
	}

	// Remove the temporary charge only after staged recalls have merged their
	// windows. Settle each distinct payer once, including a zero stake share.
	if !samePayer {
		if err := props.settleEnergy(ctx.State, origin, originReserve, bill.OriginEnergyUsage, bill.EnergyUsageTotal, nowSlot, nowMs, optimize); err != nil {
			return fmt.Errorf("actuator: origin energy usage write-back: %w", err)
		}
	}
	if err := props.settleEnergy(ctx.State, owner, callerReserve, bill.EnergyUsage, bill.EnergyUsageTotal, nowSlot, nowMs, optimize); err != nil {
		return fmt.Errorf("actuator: energy usage write-back: %w", err)
	}
	if reserving {
		reserving = false
		if _, err := ctx.State.DB.Commit(); err != nil {
			return fmt.Errorf("actuator: commit VM energy: %w", err)
		}
	}

	// Harvest event logs only on a non-reverted top-level frame; a reverted tx emits none
	// (nested-frame reverts already discarded theirs inside the EVM).
	var logs []*tvm.Log
	if !rollbackState {
		logs = evm.Logs()
	}
	writes, changes := sdb.storageDelta()
	ctx.Receipt = &Receipt{
		TxID:            append([]byte(nil), ctx.TxID...),
		EnergyLimit:     energyLimit,
		BaseEnergy:      int64(res.EnergyUsed - res.EnergyPenalty),
		Energy:          bill,
		Origin:          bytes.Clone(origin),
		ContractAddress: contractAddr,
		Return:          res.Return,
		Result:          vmResultKind(res),
		FaultPC:         res.FaultPC,
		FaultOp:         res.FaultOp,
		Reverted:        reverted,
		VMError:         errString(res.Err),
		Logs:            logs,
		StorageWrites:   writes,
		StorageChanges:  changes,
	}
	return nil
}

// A complete stored capsule proves version zero. A legacy replay.PreContract
// supplies billing fields only; a Go zero synthesized from it does not.
func contractMetadata(ctx *Context, addr []byte) (meta *core.SmartContract, versionKnown bool, err error) {
	metadata, err := ctx.State.Contracts.GetMetadata(addr)
	if err == nil {
		return metadata, true, nil
	}
	if !errors.Is(err, db.ErrNotFound) {
		return nil, false, fmt.Errorf("actuator: read contract metadata: %w", err)
	}
	if provider, ok := ctx.Block.Provider.(ContractMetadataProvider); ok {
		if metadata, ok := provider.ContractMetadata(addr); ok {
			return metadata, metadata.GetVersion() != 0, nil
		}
	}
	// Older chain databases and pre-state fixtures may carry code/storage without the
	// deployment record. Preserve the explicit caller-only billing fallback in that case.
	return nil, false, nil
}

// vmResultKind is the receipt-side normalization shared by the differential sign-off. Keep
// this mapping aligned with vmoracle.resultKind: java-tron exposes a coarse contract result
// while the raw VM error remains available in VMError for diagnostics.
func vmResultKind(res *tvm.Result) string {
	if res.Reverted {
		return "REVERT"
	}
	switch {
	case res.Err == nil:
		return "SUCCESS"
	case errors.Is(res.Err, tvm.ErrOutOfEnergy):
		return "OUT_OF_ENERGY"
	case errors.Is(res.Err, tvm.ErrOutOfTime):
		return "OUT_OF_TIME"
	case errors.Is(res.Err, tvm.ErrInvalidCode):
		return "INVALID_CODE"
	case errors.Is(res.Err, tvm.ErrInvalidOpcode):
		return "ILLEGAL_OPERATION"
	case (res.FaultOp == byte(tvm.MCOPY) || res.FaultOp == byte(tvm.VOTEWITNESS)) && errors.Is(res.Err, tvm.ErrMemoryOverflow):
		// RuntimeImpl maps memoryOverflow to OUT_OF_MEMORY.
		return "OUT_OF_MEMORY"
	case errors.Is(res.Err, tvm.ErrBadJumpDest):
		return "BAD_JUMP_DESTINATION"
	case errors.Is(res.Err, tvm.ErrStackUnderflow):
		return "STACK_TOO_SMALL"
	case errors.Is(res.Err, tvm.ErrStackOverflow):
		return "STACK_TOO_LARGE"
	case errors.Is(res.Err, tvm.ErrStaticStateChange):
		return "STATE_CHANGE_IN_STATIC"
	case errors.Is(res.Err, tvm.ErrTransferFailed):
		return "TRANSFER_FAILED"
	default:
		return "FAULT"
	}
}

// StorageWritesCopy returns a detached JSON-friendly copy of the receipt's storage delta.
// Callers can safely retain it after the receipt is discarded by the block pipeline.
func (r *Receipt) StorageWritesCopy() map[string]map[string]string {
	if r == nil || r.StorageWrites == nil {
		return nil
	}
	out := make(map[string]map[string]string, len(r.StorageWrites))
	for addr, slots := range r.StorageWrites {
		copySlots := make(map[string]string, len(slots))
		for slot, value := range slots {
			copySlots[slot] = value
		}
		out[addr] = copySlots
	}
	return out
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
