package actuator

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/address"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// accountCreateActuator handles AccountCreateContract. The account-creation fee is a
// transaction-wide charge applied by node.Manager after all actuators succeed; keeping the
// account materialization here makes the fee debit and the new account part of one revoking
// session.
type accountCreateActuator struct{}

func (accountCreateActuator) unpack(ctx *Context) (*core.AccountCreateContract, error) {
	contract := new(core.AccountCreateContract)
	if ctx == nil || ctx.Contract == nil || ctx.Contract.GetParameter() == nil {
		return nil, errors.New("actuator: AccountCreateContract has no parameter")
	}
	if err := ctx.Contract.GetParameter().UnmarshalTo(contract); err != nil {
		return nil, fmt.Errorf("unpack AccountCreateContract: %w", err)
	}
	return contract, nil
}

func (a accountCreateActuator) Validate(ctx *Context) error {
	contract, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(contract.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid account-create owner address: %w", err)
	}
	if _, err := address.FromBytes(contract.GetAccountAddress()); err != nil {
		return fmt.Errorf("actuator: invalid account-create address: %w", err)
	}
	if bytes.Equal(contract.GetOwnerAddress(), contract.GetAccountAddress()) {
		return errors.New("actuator: account-create owner and account must differ")
	}
	if _, err := ctx.State.Accounts.Get(contract.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: account-create owner account missing: %w", err)
	}
	has, err := ctx.State.Accounts.Has(contract.GetAccountAddress())
	if err != nil {
		return err
	}
	if has {
		return errors.New("actuator: account-create target already exists")
	}
	return nil
}

func (a accountCreateActuator) Execute(ctx *Context) error {
	contract, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	now := ctx.Block.Timestamp
	return ctx.State.Accounts.Put(&core.Account{
		Address:                    append([]byte(nil), contract.GetAccountAddress()...),
		Type:                       contract.GetType(),
		CreateTime:                 now,
		LatestOprationTime:         now,
		AssetV2:                    make(map[string]int64),
		LatestAssetOperationTimeV2: make(map[string]int64),
	})
}

// accountUpdateActuator updates the owner's display name. Account-name uniqueness is not a
// protocol invariant on TRON; the account store therefore only needs to validate ownership and
// persist the new bytes in the same revoking session.
type accountUpdateActuator struct{}

func (accountUpdateActuator) unpack(ctx *Context) (*core.AccountUpdateContract, error) {
	contract := new(core.AccountUpdateContract)
	if ctx == nil || ctx.Contract == nil || ctx.Contract.GetParameter() == nil {
		return nil, errors.New("actuator: AccountUpdateContract has no parameter")
	}
	if err := ctx.Contract.GetParameter().UnmarshalTo(contract); err != nil {
		return nil, fmt.Errorf("unpack AccountUpdateContract: %w", err)
	}
	return contract, nil
}

func (a accountUpdateActuator) Validate(ctx *Context) error {
	contract, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(contract.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid account-update owner address: %w", err)
	}
	if len(contract.GetAccountName()) == 0 || len(contract.GetAccountName()) > 32 {
		return errors.New("actuator: account name must contain 1..32 bytes")
	}
	if _, err := ctx.State.Accounts.Get(contract.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: account-update owner account missing: %w", err)
	}
	return nil
}

func (a accountUpdateActuator) Execute(ctx *Context) error {
	contract, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	account, err := ctx.State.Accounts.Get(contract.GetOwnerAddress())
	if err != nil {
		return err
	}
	account.AccountName = append([]byte(nil), contract.GetAccountName()...)
	account.LatestOprationTime = ctx.Block.Timestamp
	return ctx.State.Accounts.Put(account)
}
