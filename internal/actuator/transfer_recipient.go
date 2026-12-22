package actuator

import (
	"bytes"
	"errors"
	"fmt"
	"math"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

const (
	forbidTransferToContract = "FORBID_TRANSFER_TO_CONTRACT"
	allowTVMCompatibleEVM    = "ALLOW_TVM_COMPATIBLE_EVM"
)

// TransferActuator and TransferAssetActuator check the owner first. These
// are native wire addresses, not 20-byte TVM payloads or Base58 strings.
func validateTransferAddresses(kind core.Transaction_Contract_ContractType, owner, to []byte) error {
	if _, err := address.FromBytes(owner); err != nil {
		return fmt.Errorf("%v invalid owner %w", kind, err)
	}
	if _, err := address.FromBytes(to); err != nil {
		return fmt.Errorf("%v invalid to %w", kind, err)
	}
	return nil
}

// NativeTransferTarget validates native transfer endpoints before a fee or
// provisioning lookup. As with TransactionOwner, only the first contract
// determines billing. Other contracts (including VM calls) have no target here.
func NativeTransferTarget(tx *core.Transaction) ([]byte, error) {
	var target []byte
	for i, c := range tx.GetRawData().GetContract() {
		var to []byte
		switch c.GetType() {
		case core.Transaction_Contract_TransferContract:
			tc, err := unpackTransfer(c)
			if err != nil {
				return nil, fmt.Errorf("contract %d: %w", i, err)
			}
			to = tc.ToAddress
		case core.Transaction_Contract_TransferAssetContract:
			tc, err := unpackAssetTransfer(c)
			if err != nil {
				return nil, fmt.Errorf("contract %d: %w", i, err)
			}
			to = tc.ToAddress
		default:
			continue
		}
		if i == 0 {
			target = to
		}
	}
	return target, nil
}

// Only an observed absence can activate a new account. A portable checkpoint
// reports an unknown point or bad capsule as an error, not db.ErrNotFound.
func nativeTransferRecipient(st *state.State, addr []byte) (*core.Account, error) {
	to, err := st.Accounts.Get(addr)
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("actuator: read transfer recipient %x: %w", addr, err)
	}
	if !bytes.Equal(to.GetAddress(), addr) {
		return nil, fmt.Errorf("actuator: transfer recipient %x account address mismatch", addr)
	}
	return to, nil
}

// An unconfigured local store defaults to the initial disabled flags. Checkpoint
// property reads do not return absence for uncaptured or absent native rows;
// they return the original read error, which must propagate without a default.
func nativeAccountFlag(p *state.PropertyStore, key string) (bool, error) {
	v, _, err := p.GetInt64([]byte(key))
	if err != nil {
		return false, err
	}
	if v != 0 && v != 1 {
		return false, fmt.Errorf("actuator: invalid %s %d", key, v)
	}
	return v == 1, nil
}

func validateNativeTransferRecipient(st *state.State, to *core.Account, trx bool) error {
	if to == nil || to.GetType() != core.AccountType_Contract {
		return nil
	}
	forbidden, err := nativeAccountFlag(st.Properties, forbidTransferToContract)
	if err != nil {
		return err
	}
	if forbidden {
		return fmt.Errorf("actuator: native transfer to contract %x forbidden by %s", to.GetAddress(), forbidTransferToContract)
	}
	// java-tron's version check applies to direct TRX, not TRC10 or TVM
	// transfers. A historical account's type comes from its account capsule.
	if !trx {
		return nil
	}
	compat, err := nativeAccountFlag(st.Properties, allowTVMCompatibleEVM)
	if err != nil || !compat {
		return err
	}
	addr := to.GetAddress()
	meta, err := st.Contracts.GetMetadata(addr)
	if errors.Is(err, db.ErrNotFound) {
		return fmt.Errorf("actuator: missing contract metadata for recipient %x: %w", addr, err)
	}
	if err != nil {
		return fmt.Errorf("actuator: read contract metadata for recipient %x: %w", addr, err)
	}
	if !bytes.Equal(meta.GetContractAddress(), addr) {
		return fmt.Errorf("actuator: contract metadata address mismatch for recipient %x", addr)
	}
	if meta.GetVersion() == 1 {
		return fmt.Errorf("actuator: TRX transfer to contract %x with version 1 forbidden by %s", addr, allowTVMCompatibleEVM)
	}
	return nil
}

func nativeTransferCredit(kind string, current, amount int64) (int64, error) {
	if amount <= 0 {
		return 0, fmt.Errorf("actuator: %s transfer amount must be positive, got %d", kind, amount)
	}
	if current > math.MaxInt64-amount {
		return 0, fmt.Errorf("actuator: recipient %s balance overflow: %d + %d", kind, current, amount)
	}
	return current + amount, nil
}
