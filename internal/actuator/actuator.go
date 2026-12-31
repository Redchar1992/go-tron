// Package actuator implements native (non-VM) transaction executors, dispatched by
// Transaction.Contract.ContractType, mirroring java-tron's TransactionFactory registry.
//
// The block pipeline targets *root* equivalence (block id + txTrieRoot), while this package
// implements the high-frequency native transfer paths (TRX and TRC10) plus Stake/Vote and
// VM actuators. Manager applies transaction-wide fees before actuator execution,
// inside the same revoking session. Unregistered contract types are
// accepted as no-ops only by explicitly lenient diagnostic replay; strict node processing
// rejects them rather than silently claiming consensus coverage.
//
// CONSENSUS-CRITICAL (eventually): validate/execute/calcFee must become byte-identical
// to java-tron. Today it is deliberately partial; see per-actuator notes.
package actuator

import (
	"bytes"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// marshal serializes protobuf deterministically (used to derive the transaction id).
var marshal = proto.MarshalOptions{Deterministic: true}

// ErrInsufficientBalance is returned when an owner cannot cover a transfer amount.
var ErrInsufficientBalance = errors.New("actuator: insufficient balance")

// BlockContext carries the block-scoped values a VM transaction reads (number, timestamp,
// producing witness) plus the optional historical-state Provider for mid-chain replay
// (M3.5c; nil for genesis-contiguous replay). Native (non-VM) actuators ignore it.
type BlockContext struct {
	Number    int64
	Timestamp int64
	Witness   []byte // 21-byte producer (coinbase) address
	Version   int32  // block header version; selects the active TVM fork gates
	Provider  StateProvider
	GenesisID [32]byte // verified block zero, by value; zero means unavailable, not mainnet
	// An explicit repository null is different from unknown history (error).
	// Bound by the Manager to the executing block's parent, never the peer tip.
	AncestorID func(height int64) (id [32]byte, knownEmpty bool, err error)
	// Genesis witnesses cannot withdraw via TVM. Nil denotes an unavailable
	// list, distinct from an explicitly configured empty list.
	IsGenesisWitness func(addr []byte) bool
	BlackHoleAddress []byte // genesis inheritor for self-directed destruction
	// EnforceBlockRevert, when true (only under --warn-vm-mismatch live sync),
	// rolls back VM state writes when a sealed block recorded a definitive
	// non-SUCCESS VM result even if local execution succeeded, preventing prior
	// pool drift from cascading while still reporting Receipt.Result == "SUCCESS"
	// so mismatch warnings remain visible.
	EnforceBlockRevert bool
}

// Context carries the mutable state stores, the contract under execution, and the
// block/transaction scope a VM actuator needs. Receipt is populated by actuators that run
// the TVM (nil for native actuators).
type Context struct {
	State    *state.State
	Contract *core.Transaction_Contract
	Tx       *core.Transaction
	TxID     []byte // SHA-256(raw_data): the java-tron transaction id
	Block    BlockContext
	Receipt  *Receipt
	transfer *transferCheck // validated inputs, captured after transaction fees
	// TVM Stake 2.0 processors share the native implementation but differ
	// in the order of floating-point operations for the recall cap.
	fromVM bool
}

// Actuator validates and executes one contract type against state.
type Actuator interface {
	Validate(*Context) error
	Execute(*Context) error
}

// registry maps a ContractType to its actuator. Types absent from the registry are
// treated as no-ops (see package doc).
var registry = map[core.Transaction_Contract_ContractType]Actuator{
	core.Transaction_Contract_AccountCreateContract:           accountCreateActuator{},
	core.Transaction_Contract_AccountUpdateContract:           accountUpdateActuator{},
	core.Transaction_Contract_AccountPermissionUpdateContract: accountPermissionUpdateActuator{},
	core.Transaction_Contract_SetAccountIdContract:            setAccountIdActuator{},
	core.Transaction_Contract_TransferContract:                transferActuator{},
	core.Transaction_Contract_TransferAssetContract:           transferAssetActuator{},
	core.Transaction_Contract_AssetIssueContract:              assetIssueActuator{},
	core.Transaction_Contract_ParticipateAssetIssueContract:   participateAssetIssueActuator{},
	core.Transaction_Contract_UnfreezeAssetContract:           unfreezeAssetActuator{},
	core.Transaction_Contract_UpdateAssetContract:             updateAssetActuator{},
	core.Transaction_Contract_CreateSmartContract:             vmActuator{create: true},
	core.Transaction_Contract_TriggerSmartContract:            vmActuator{create: false},
	core.Transaction_Contract_UpdateSettingContract:           updateSettingActuator{},
	core.Transaction_Contract_UpdateEnergyLimitContract:       updateEnergyLimitActuator{},
	core.Transaction_Contract_ClearABIContract:                clearABIActuator{},
	core.Transaction_Contract_FreezeBalanceContract:           freezeBalanceActuator{},
	core.Transaction_Contract_UnfreezeBalanceContract:         unfreezeBalanceActuator{},
	core.Transaction_Contract_FreezeBalanceV2Contract:         freezeBalanceV2Actuator{},
	core.Transaction_Contract_UnfreezeBalanceV2Contract:       unfreezeBalanceV2Actuator{},
	core.Transaction_Contract_WithdrawExpireUnfreezeContract:  withdrawExpireUnfreezeActuator{},
	core.Transaction_Contract_CancelAllUnfreezeV2Contract:     cancelAllUnfreezeV2Actuator{},
	core.Transaction_Contract_DelegateResourceContract:        delegateResourceActuator{},
	core.Transaction_Contract_UnDelegateResourceContract:      unDelegateResourceActuator{},
	core.Transaction_Contract_WitnessCreateContract:           witnessCreateActuator{},
	core.Transaction_Contract_WitnessUpdateContract:           witnessUpdateActuator{},
	core.Transaction_Contract_VoteWitnessContract:             voteWitnessActuator{},
	core.Transaction_Contract_WithdrawBalanceContract:         withdrawBalanceActuator{},
	core.Transaction_Contract_UpdateBrokerageContract:         updateBrokerageActuator{},
	core.Transaction_Contract_ProposalCreateContract:          proposalCreateActuator{},
	core.Transaction_Contract_ProposalApproveContract:         proposalApproveActuator{},
	core.Transaction_Contract_ProposalDeleteContract:          proposalDeleteActuator{},
	core.Transaction_Contract_ExchangeCreateContract:          exchangeCreateActuator{},
	core.Transaction_Contract_ExchangeInjectContract:          exchangeInjectActuator{},
	core.Transaction_Contract_ExchangeWithdrawContract:        exchangeWithdrawActuator{},
	core.Transaction_Contract_ExchangeTransactionContract:     exchangeTransactionActuator{},
	core.Transaction_Contract_MarketSellAssetContract:         marketSellAssetActuator{},
	core.Transaction_Contract_MarketCancelOrderContract:       marketCancelOrderActuator{},
}

// ApplyResult is the outcome of applying one transaction: the count of unhandled
// (unregistered) contracts and the receipts produced by any VM actuators.
type ApplyResult struct {
	Unhandled int
	Receipts  []*Receipt
}

// TxID returns the java-tron transaction id: SHA-256 of the deterministically-serialized
// raw_data (getTransactionId — distinct from the whole-tx Merkle hash used for txTrieRoot).
func TxID(tx *core.Transaction) []byte {
	b, _ := marshal.Marshal(tx.GetRawData())
	return crypto.Sha256(b)
}

// TransactionOwner returns the fee-payer address encoded by the first contract in a
// transaction. Native and VM transactions all use an owner_address field; keeping the
// decoding here lets the node charge bandwidth once per transaction instead of once per
// contract. A nil address means the contract type is not yet fee-aware (replay mode may
// intentionally skip it).
func TransactionOwner(tx *core.Transaction) ([]byte, error) {
	if tx == nil || tx.GetRawData() == nil || len(tx.GetRawData().GetContract()) == 0 {
		return nil, nil
	}
	c := tx.GetRawData().GetContract()[0]
	if c == nil || c.GetParameter() == nil {
		return nil, fmt.Errorf("transaction owner: contract has no parameter")
	}
	var owner []byte
	switch c.GetType() {
	case core.Transaction_Contract_AccountCreateContract:
		v := new(core.AccountCreateContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_AccountUpdateContract:
		v := new(core.AccountUpdateContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_AccountPermissionUpdateContract:
		v := new(core.AccountPermissionUpdateContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_TransferContract:
		v := new(core.TransferContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_TransferAssetContract:
		v := new(core.TransferAssetContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_CreateSmartContract:
		v := new(core.CreateSmartContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_TriggerSmartContract:
		v := new(core.TriggerSmartContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_FreezeBalanceContract:
		v := new(core.FreezeBalanceContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_UnfreezeBalanceContract:
		v := new(core.UnfreezeBalanceContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_FreezeBalanceV2Contract:
		v := new(core.FreezeBalanceV2Contract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_UnfreezeBalanceV2Contract:
		v := new(core.UnfreezeBalanceV2Contract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_WithdrawExpireUnfreezeContract:
		v := new(core.WithdrawExpireUnfreezeContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_CancelAllUnfreezeV2Contract:
		v := new(core.CancelAllUnfreezeV2Contract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_DelegateResourceContract:
		v := new(core.DelegateResourceContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_UnDelegateResourceContract:
		v := new(core.UnDelegateResourceContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_VoteWitnessContract:
		v := new(core.VoteWitnessContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_WithdrawBalanceContract:
		v := new(core.WithdrawBalanceContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_UpdateSettingContract:
		v := new(core.UpdateSettingContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_UpdateEnergyLimitContract:
		v := new(core.UpdateEnergyLimitContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_ClearABIContract:
		v := new(core.ClearABIContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_UpdateBrokerageContract:
		v := new(core.UpdateBrokerageContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_WitnessCreateContract:
		v := new(core.WitnessCreateContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_WitnessUpdateContract:
		v := new(core.WitnessUpdateContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_SetAccountIdContract:
		v := new(core.SetAccountIdContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_AssetIssueContract:
		v := new(core.AssetIssueContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_ParticipateAssetIssueContract:
		v := new(core.ParticipateAssetIssueContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_UnfreezeAssetContract:
		v := new(core.UnfreezeAssetContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_UpdateAssetContract:
		v := new(core.UpdateAssetContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_ProposalCreateContract:
		v := new(core.ProposalCreateContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_ProposalApproveContract:
		v := new(core.ProposalApproveContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_ProposalDeleteContract:
		v := new(core.ProposalDeleteContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_VoteAssetContract:
		v := new(core.VoteAssetContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_ExchangeCreateContract:
		v := new(core.ExchangeCreateContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_ExchangeInjectContract:
		v := new(core.ExchangeInjectContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_ExchangeWithdrawContract:
		v := new(core.ExchangeWithdrawContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_ExchangeTransactionContract:
		v := new(core.ExchangeTransactionContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_MarketSellAssetContract:
		v := new(core.MarketSellAssetContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	case core.Transaction_Contract_MarketCancelOrderContract:
		v := new(core.MarketCancelOrderContract)
		if err := c.GetParameter().UnmarshalTo(v); err != nil {
			return nil, err
		}
		owner = v.GetOwnerAddress()
	default:
		return nil, nil
	}
	if len(owner) == 0 {
		return nil, fmt.Errorf("transaction owner: %v has empty owner address", c.GetType())
	}
	return append([]byte(nil), owner...), nil
}

// Apply runs every contract in a transaction against state: validate then execute, in
// order. Unregistered contract types are skipped (no-op) and reported via ApplyResult.
func Apply(st *state.State, tx *core.Transaction, blk BlockContext) (ApplyResult, error) {
	var out ApplyResult
	txID := TxID(tx)
	for i, c := range tx.GetRawData().GetContract() {
		act, ok := registry[c.GetType()]
		if !ok {
			out.Unhandled++
			continue
		}
		ctx := &Context{State: st, Contract: c, Tx: tx, TxID: txID, Block: blk}
		if err := act.Validate(ctx); err != nil {
			return out, fmt.Errorf("contract %d (%v) validate: %w", i, c.GetType(), err)
		}
		if err := act.Execute(ctx); err != nil {
			return out, fmt.Errorf("contract %d (%v) execute: %w", i, c.GetType(), err)
		}
		switch c.GetType() {
		case core.Transaction_Contract_TransferContract, core.Transaction_Contract_TransferAssetContract:
			if err := ctx.transfer.verify(st); err != nil {
				return out, fmt.Errorf("contract %d (%v) %w: %w", i, c.GetType(), ErrTransferPostState, err)
			}
		}
		if ctx.Receipt != nil {
			out.Receipts = append(out.Receipts, ctx.Receipt)
		}
	}
	return out, nil
}

// transferActuator handles TransferContract (TRX transfer). Transaction-wide fee and
// bandwidth accounting is owned by node.Manager so multi-contract transactions are charged
// once.
type transferActuator struct{}

func unpackTransfer(c *core.Transaction_Contract) (*core.TransferContract, error) {
	tc := new(core.TransferContract)
	if err := c.GetParameter().UnmarshalTo(tc); err != nil {
		return nil, fmt.Errorf("unpack TransferContract: %w", err)
	}
	return tc, validateTransferAddresses(c.GetType(), tc.OwnerAddress, tc.ToAddress)
}

func (transferActuator) Validate(ctx *Context) error {
	tc, err := unpackTransfer(ctx.Contract)
	if err != nil {
		return err
	}
	if tc.GetAmount() <= 0 {
		return fmt.Errorf("actuator: transfer amount must be positive, got %d", tc.GetAmount())
	}
	if bytes.Equal(tc.GetOwnerAddress(), tc.GetToAddress()) {
		return errors.New("actuator: cannot transfer to self")
	}
	owner, err := ctx.State.Accounts.Get(tc.GetOwnerAddress())
	if err != nil {
		return fmt.Errorf("actuator: owner account missing: %w", err)
	}
	to, err := nativeTransferRecipient(ctx.State, tc.GetToAddress())
	if err != nil {
		return err
	}
	if err := validateNativeTransferRecipient(ctx.State, to, true); err != nil {
		return err
	}
	if owner.GetBalance() < tc.GetAmount() {
		return ErrInsufficientBalance
	}
	if _, err := nativeTransferCredit("TRX", to.GetBalance(), tc.GetAmount()); err != nil {
		return err
	}
	ctx.transfer = &transferCheck{
		owner: tc.OwnerAddress, recipient: tc.ToAddress, amount: tc.Amount,
		ownerBefore: owner.Balance, recipientBefore: to.GetBalance(),
	}
	return nil
}

func (transferActuator) Execute(ctx *Context) error {
	tc, err := unpackTransfer(ctx.Contract)
	if err != nil {
		return err
	}
	owner, err := ctx.State.Accounts.Get(tc.GetOwnerAddress())
	if err != nil {
		return err
	}
	to, err := nativeTransferRecipient(ctx.State, tc.GetToAddress())
	if err != nil {
		return err
	}
	if to == nil {
		to, err = newNativeAccount(ctx, tc.GetToAddress(), core.AccountType_Normal)
		if err != nil {
			return err
		}
	}
	balance, err := nativeTransferCredit("TRX", to.GetBalance(), tc.GetAmount())
	if err != nil {
		return err
	}
	if owner.GetBalance() < tc.GetAmount() {
		return ErrInsufficientBalance
	}
	owner.Balance -= tc.GetAmount()
	to.Balance = balance
	if err := ctx.State.Accounts.Put(owner); err != nil {
		return err
	}
	return ctx.State.Accounts.Put(to)
}
