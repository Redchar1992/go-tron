package actuator

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/address"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// accountCreateActuator handles AccountCreateContract. Manager debits the
// transaction-wide creation fee in the same revoking session.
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
	account, err := newNativeAccount(ctx, contract.GetAccountAddress(), contract.GetType())
	if err != nil {
		return err
	}
	return ctx.State.Accounts.Put(account)
}

// newNativeAccount mirrors both v37 AccountCapsule creation constructors.
// Manager advances the dynamic clock only after the block's transactions.
// Creation is not an operation by the new account. Never call this to fill
// missing fields on an existing recipient.
func newNativeAccount(ctx *Context, addr []byte, kind core.AccountType) (*core.Account, error) {
	p := ctx.State.Properties
	multi, err := nativeAccountFlag(p, "ALLOW_MULTI_SIGN")
	if err != nil {
		return nil, err
	}
	now, err := p.LatestBlockHeaderTimestamp()
	if err != nil {
		return nil, err
	}
	if now < 0 {
		return nil, fmt.Errorf("actuator: invalid LATEST_BLOCK_HEADER_TIMESTAMP %d", now)
	}
	account := &core.Account{Address: bytes.Clone(addr), Type: kind, CreateTime: now}
	if !multi {
		return account, nil
	}
	// Copy the historical bitmap verbatim, including bits unknown to this binary.
	ops, err := p.DefaultActiveOperations()
	if err != nil {
		return nil, err
	}
	account.OwnerPermission = defaultOwnerPermission(bytes.Clone(addr))
	account.ActivePermission = []*core.Permission{{
		Type: core.Permission_Active, Id: 2, PermissionName: "active", Threshold: 1,
		Operations: bytes.Clone(ops), Keys: []*core.Key{{Address: bytes.Clone(addr), Weight: 1}},
	}}
	return account, nil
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
	// java-tron TransactionUtil.validAccountName allows 1..200 bytes.
	if len(contract.GetAccountName()) == 0 || len(contract.GetAccountName()) > 200 {
		return errors.New("actuator: account name must contain 1..200 bytes")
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

// accountPermissionUpdateActuator applies the multi-signature permission layout. The
// transaction-wide update fee is charged by node.Manager after this actuator succeeds,
// keeping the permission mutation and fee debit in one revoking session.
type accountPermissionUpdateActuator struct{}

func (accountPermissionUpdateActuator) unpack(ctx *Context) (*core.AccountPermissionUpdateContract, error) {
	contract := new(core.AccountPermissionUpdateContract)
	if ctx == nil || ctx.Contract == nil || ctx.Contract.GetParameter() == nil {
		return nil, errors.New("actuator: AccountPermissionUpdateContract has no parameter")
	}
	if err := ctx.Contract.GetParameter().UnmarshalTo(contract); err != nil {
		return nil, fmt.Errorf("unpack AccountPermissionUpdateContract: %w", err)
	}
	return contract, nil
}

func (a accountPermissionUpdateActuator) Validate(ctx *Context) error {
	contract, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if ctx == nil || ctx.State == nil {
		return errors.New("actuator: permission update has no state")
	}
	allow, err := ctx.State.Properties.AllowMultiSign()
	if err != nil {
		return err
	}
	if !allow {
		return errors.New("actuator: account permission update is disabled")
	}
	if _, err := address.FromBytes(contract.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid permission-update owner address: %w", err)
	}
	account, err := ctx.State.Accounts.Get(contract.GetOwnerAddress())
	if err != nil {
		return fmt.Errorf("actuator: permission-update owner account missing: %w", err)
	}
	if contract.GetOwner() == nil {
		return errors.New("actuator: owner permission is required")
	}
	if len(contract.GetActives()) == 0 || len(contract.GetActives()) > 8 {
		return errors.New("actuator: permission update requires 1..8 active permissions")
	}
	totalSignNum, err := permissionKeyLimit(ctx)
	if err != nil {
		return err
	}
	if err := validatePermissionDefinition(contract.GetOwner(), core.Permission_Owner, totalSignNum); err != nil {
		return err
	}
	if account.GetIsWitness() {
		if contract.GetWitness() == nil {
			return errors.New("actuator: witness account requires witness permission")
		}
		if len(contract.GetWitness().GetKeys()) != 1 {
			return errors.New("actuator: witness permission must contain one key")
		}
		if err := validatePermissionDefinition(contract.GetWitness(), core.Permission_Witness, totalSignNum); err != nil {
			return err
		}
	} else if contract.GetWitness() != nil {
		return errors.New("actuator: non-witness account cannot set witness permission")
	}
	for i, permission := range contract.GetActives() {
		if err := validatePermissionDefinition(permission, core.Permission_Active, totalSignNum); err != nil {
			return fmt.Errorf("actuator: active permission %d: %w", i, err)
		}
		if err := validateOperationBits(permission.GetOperations()); err != nil {
			return fmt.Errorf("actuator: active permission %d operations: %w", i, err)
		}
	}
	return nil
}

func permissionKeyLimit(ctx *Context) (int64, error) {
	// TOTAL_SIGN_NUM is a dynamic property in java-tron. Older go-tron databases may not
	// have it yet, so the property store's protocol default is used in that case.
	return ctx.State.Properties.TotalSignNum()
}

func validateOperationBits(operations []byte) error {
	if len(operations) != 32 {
		return errors.New("operations must be exactly 32 bytes")
	}
	for i, bits := range operations {
		for bit := 0; bit < 8; bit++ {
			if bits&(1<<uint(bit)) == 0 {
				continue
			}
			contractType := i*8 + bit
			if _, ok := core.Transaction_Contract_ContractType_name[int32(contractType)]; !ok {
				return fmt.Errorf("contract type %d is not known", contractType)
			}
		}
	}
	return nil
}

func (a accountPermissionUpdateActuator) Execute(ctx *Context) error {
	contract, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	account, err := ctx.State.Accounts.Get(contract.GetOwnerAddress())
	if err != nil {
		return err
	}
	account.OwnerPermission = clonePermission(contract.GetOwner())
	account.OwnerPermission.Id = 0
	if account.GetIsWitness() {
		account.WitnessPermission = clonePermission(contract.GetWitness())
		account.WitnessPermission.Id = 1
	} else {
		account.WitnessPermission = nil
	}
	account.ActivePermission = make([]*core.Permission, len(contract.GetActives()))
	for i, permission := range contract.GetActives() {
		stored := clonePermission(permission)
		stored.Id = int32(i + 2)
		account.ActivePermission[i] = stored
	}
	account.LatestOprationTime = ctx.Block.Timestamp
	return ctx.State.Accounts.Put(account)
}
