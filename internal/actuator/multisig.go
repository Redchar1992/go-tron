package actuator

import (
	"errors"
	"fmt"
	"math"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/address"
	gotroncrypto "github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

// accountPermissions resolves account multisig permissions from the node account store for
// the validatemultisign precompile (tvm 0x0a). It is the state-facing adapter for
// tvm.AccountPermissionReader, reproducing AccountCapsule.getPermissionById /
// TransactionCapsule.getWeight over stored core.Account state.
type accountPermissions struct{ st *state.State }

// PermissionById returns the account's permission by id as (threshold, weighted keys), or
// ok=false when the account or the permission does not exist.
func (p accountPermissions) PermissionById(addr []byte, id int) (int64, []tvm.PermissionKey, bool) {
	a, err := p.st.Accounts.Get(addr)
	if err != nil || a == nil {
		return 0, nil, false
	}
	perm := permissionByID(a, id)
	if perm == nil {
		return 0, nil, false
	}
	keys := make([]tvm.PermissionKey, 0, len(perm.GetKeys()))
	for _, k := range perm.GetKeys() {
		keys = append(keys, tvm.PermissionKey{Address: k.GetAddress(), Weight: k.GetWeight()})
	}
	return perm.GetThreshold(), keys, true
}

// permissionByID mirrors AccountCapsule.getPermissionById: id 0 is the owner permission
// (falling back to the implicit default when none is set), id 1 the witness permission (nil
// when unset), and any other id an entry in the active-permission list.
func permissionByID(a *core.Account, id int) *core.Permission {
	switch id {
	case 0:
		if a.GetOwnerPermission() != nil {
			return a.GetOwnerPermission()
		}
		return defaultOwnerPermission(a.GetAddress())
	case 1:
		return a.GetWitnessPermission()
	default:
		for _, perm := range a.GetActivePermission() {
			if int(perm.GetId()) == id {
				return perm
			}
		}
		return nil
	}
}

// defaultOwnerPermission mirrors AccountCapsule.createDefaultOwnerPermission: a single-key
// permission (the account itself, weight 1, threshold 1) used when an account has set no
// explicit owner permission.
func defaultOwnerPermission(addr []byte) *core.Permission {
	return &core.Permission{
		Type:           core.Permission_Owner,
		Id:             0,
		PermissionName: "owner",
		Threshold:      1,
		ParentId:       0,
		Keys:           []*core.Key{{Address: addr, Weight: 1}},
	}
}

// ValidateTransactionSignatures implements java-tron's TransactionCapsule permission
// check for the normal transparent transaction path. The transaction hash is the
// SHA-256(raw_data), signatures are recovered to addresses, duplicate signers are
// rejected, and the recovered key weights must reach the selected permission threshold.
// It is deliberately separate from block validation: PushTransaction uses it before a
// transaction enters the pool, while a block replay may intentionally run with a
// partial historical state and an explicit lenient scope.
func ValidateTransactionSignatures(st *state.State, tx *core.Transaction) error {
	if st == nil {
		return errors.New("actuator: signature validation requires state")
	}
	if tx == nil || tx.GetRawData() == nil || len(tx.GetRawData().GetContract()) == 0 {
		return errors.New("actuator: transaction has no contract")
	}
	if len(tx.GetSignature()) == 0 {
		return errors.New("actuator: transaction has no signature")
	}
	contract := tx.GetRawData().GetContract()[0]
	owner, err := TransactionOwner(tx)
	if err != nil {
		return err
	}
	if len(owner) == 0 {
		return errors.New("actuator: transaction has no owner")
	}
	account, err := st.Accounts.Get(owner)
	if err != nil {
		return fmt.Errorf("actuator: signature owner account: %w", err)
	}
	permissionID := int(contract.GetPermissionId())
	permission := permissionByID(account, permissionID)
	if permission == nil {
		return fmt.Errorf("actuator: permission %d does not exist", permissionID)
	}
	if permissionID != 0 {
		if permission.GetType() != core.Permission_Active {
			return fmt.Errorf("actuator: permission %d is not active", permissionID)
		}
		if !permissionAllowsContract(permission, contract.GetType()) {
			return fmt.Errorf("actuator: permission %d does not allow contract %v", permissionID, contract.GetType())
		}
	} else if permission.GetType() != core.Permission_Owner {
		return errors.New("actuator: owner permission has the wrong type")
	}
	if len(tx.GetSignature()) > len(permission.GetKeys()) {
		return fmt.Errorf("actuator: signature count %d exceeds permission key count %d", len(tx.GetSignature()), len(permission.GetKeys()))
	}
	strict, err := st.Properties.AllowStrictECDSAValidation()
	if err != nil {
		return err
	}
	digest := TxID(tx)
	weights := make(map[string]int64, len(permission.GetKeys()))
	for _, key := range permission.GetKeys() {
		if key != nil {
			weights[string(key.GetAddress())] = key.GetWeight()
		}
	}
	seen := make(map[string]struct{}, len(tx.GetSignature()))
	var weight int64
	for i, signature := range tx.GetSignature() {
		// Wallet admission bounds padding even before consensus activation.
		if !gotroncrypto.ValidSignatureLength(len(signature)) {
			return fmt.Errorf("actuator: signature %d: invalid length %d", i, len(signature))
		}
		address, err := gotroncrypto.RecoverConsensusAddress(digest, signature, strict)
		if err != nil {
			return fmt.Errorf("actuator: signature %d: %w", i, err)
		}
		key := string(address)
		if _, ok := seen[key]; ok {
			return fmt.Errorf("actuator: signer %x appears more than once", address)
		}
		seen[key] = struct{}{}
		keyWeight, ok := weights[key]
		if !ok || keyWeight <= 0 {
			return fmt.Errorf("actuator: signer %x is not in permission", address)
		}
		if keyWeight > math.MaxInt64-weight {
			return errors.New("actuator: permission weight overflow")
		}
		weight += keyWeight
	}
	if weight < permission.GetThreshold() {
		return fmt.Errorf("actuator: signature weight %d below threshold %d", weight, permission.GetThreshold())
	}
	return nil
}

func permissionAllowsContract(permission *core.Permission, typ core.Transaction_Contract_ContractType) bool {
	operations := permission.GetOperations()
	if len(operations) != 32 {
		return false
	}
	index := int32(typ)
	if index < 0 || index >= int32(len(operations)*8) {
		return false
	}
	return operations[index/8]&(1<<uint(index%8)) != 0
}

// validatePermissionDefinition mirrors AccountPermissionUpdateActuator's structural
// checks. It is kept in this package so transaction permission validation and the
// account-update actuator share the same address/key/threshold invariants.
func validatePermissionDefinition(permission *core.Permission, typ core.Permission_PermissionType, totalSignNum int64) error {
	if permission == nil {
		return errors.New("actuator: permission is required")
	}
	if permission.GetType() != typ {
		return fmt.Errorf("actuator: permission type %v does not match %v", permission.GetType(), typ)
	}
	if len(permission.GetKeys()) == 0 {
		return errors.New("actuator: permission must contain at least one key")
	}
	if totalSignNum > 0 && len(permission.GetKeys()) > int(totalSignNum) {
		return fmt.Errorf("actuator: permission has %d keys, maximum is %d", len(permission.GetKeys()), totalSignNum)
	}
	if permission.GetThreshold() <= 0 {
		return errors.New("actuator: permission threshold must be positive")
	}
	if permission.GetParentId() != 0 {
		return errors.New("actuator: permission parent must be owner")
	}
	if len(permission.GetPermissionName()) > 32 {
		return errors.New("actuator: permission name exceeds 32 bytes")
	}
	if typ != core.Permission_Active && len(permission.GetOperations()) != 0 {
		return errors.New("actuator: owner/witness permission cannot set operations")
	}
	if typ == core.Permission_Active && len(permission.GetOperations()) != 32 {
		return errors.New("actuator: active permission operations must be 32 bytes")
	}
	seen := make(map[string]struct{}, len(permission.GetKeys()))
	var total int64
	for i, key := range permission.GetKeys() {
		if key == nil {
			return fmt.Errorf("actuator: permission key %d is nil", i)
		}
		if _, err := address.FromBytes(key.GetAddress()); err != nil {
			return fmt.Errorf("actuator: permission key %d address: %w", i, err)
		}
		id := string(key.GetAddress())
		if _, ok := seen[id]; ok {
			return errors.New("actuator: permission keys must be distinct")
		}
		seen[id] = struct{}{}
		if key.GetWeight() <= 0 {
			return fmt.Errorf("actuator: permission key %d weight must be positive", i)
		}
		if key.GetWeight() > math.MaxInt64-total {
			return errors.New("actuator: permission weight overflow")
		}
		total += key.GetWeight()
	}
	if total < permission.GetThreshold() {
		return fmt.Errorf("actuator: permission weight %d below threshold %d", total, permission.GetThreshold())
	}
	return nil
}

func clonePermission(permission *core.Permission) *core.Permission {
	if permission == nil {
		return nil
	}
	return proto.Clone(permission).(*core.Permission)
}
