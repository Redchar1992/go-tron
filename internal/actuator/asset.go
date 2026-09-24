package actuator

import (
	"bytes"
	"errors"
	"fmt"
	"math"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// transferAssetActuator handles the high-frequency TRC10 transfer path. AssetV2 is
// preferred when the owner has a matching entry; the legacy Asset map remains supported
// for pre-ALLOW_SAME_TOKEN_NAME state.
type transferAssetActuator struct{}

func (transferAssetActuator) unpack(ctx *Context) (*core.TransferAssetContract, error) {
	tc := new(core.TransferAssetContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(tc); err != nil {
		return nil, fmt.Errorf("unpack TransferAssetContract: %w", err)
	}
	return tc, nil
}

func (a transferAssetActuator) Validate(ctx *Context) error {
	tc, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if len(tc.GetAssetName()) == 0 || len(tc.GetOwnerAddress()) == 0 || len(tc.GetToAddress()) == 0 {
		return errors.New("actuator: TransferAssetContract missing asset or address")
	}
	if tc.GetAmount() <= 0 {
		return fmt.Errorf("actuator: asset transfer amount must be positive, got %d", tc.GetAmount())
	}
	if bytes.Equal(tc.GetOwnerAddress(), tc.GetToAddress()) {
		return errors.New("actuator: cannot transfer asset to self")
	}
	owner, err := ctx.State.Accounts.Get(tc.GetOwnerAddress())
	if err != nil {
		return fmt.Errorf("actuator: asset owner account missing: %w", err)
	}
	_, balance, ok := findAsset(owner, string(tc.GetAssetName()))
	if !ok || balance < tc.GetAmount() {
		return fmt.Errorf("actuator: insufficient asset %q", tc.GetAssetName())
	}
	return nil
}

func (a transferAssetActuator) Execute(ctx *Context) error {
	tc, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	owner, err := ctx.State.Accounts.Get(tc.GetOwnerAddress())
	if err != nil {
		return err
	}
	key := string(tc.GetAssetName())
	mapKind, ownerBalance, ok := findAsset(owner, key)
	if !ok || ownerBalance < tc.GetAmount() {
		return fmt.Errorf("actuator: insufficient asset %q", tc.GetAssetName())
	}
	if ownerBalance-tc.GetAmount() < 0 {
		return errors.New("actuator: asset balance underflow")
	}
	setAsset(owner, mapKind, key, ownerBalance-tc.GetAmount())

	receiver, err := ctx.State.Accounts.Get(tc.GetToAddress())
	if err != nil {
		receiver = &core.Account{Address: append([]byte(nil), tc.GetToAddress()...), Type: core.AccountType_Normal}
	}
	_, receiverBalance, _ := findAsset(receiver, key)
	if receiverBalance > math.MaxInt64-tc.GetAmount() {
		return errors.New("actuator: asset balance overflow")
	}
	setAsset(receiver, mapKind, key, receiverBalance+tc.GetAmount())
	if err := ctx.State.Accounts.Put(owner); err != nil {
		return err
	}
	return ctx.State.Accounts.Put(receiver)
}

// findAsset returns the map carrying key ("v2" or "v1"), its balance, and presence.
func findAsset(a *core.Account, key string) (string, int64, bool) {
	if a == nil {
		return "", 0, false
	}
	if v, ok := a.GetAssetV2()[key]; ok {
		return "v2", v, true
	}
	if v, ok := a.GetAsset()[key]; ok {
		return "v1", v, true
	}
	return "", 0, false
}

func setAsset(a *core.Account, kind, key string, value int64) {
	if kind == "v2" {
		if a.AssetV2 == nil {
			a.AssetV2 = make(map[string]int64)
		}
		a.AssetV2[key] = value
		return
	}
	if a.Asset == nil {
		a.Asset = make(map[string]int64)
	}
	a.Asset[key] = value
}
