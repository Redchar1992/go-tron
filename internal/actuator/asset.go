package actuator

import (
	"bytes"
	"errors"
	"fmt"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

type transferAssetActuator struct{}

// The selected issue determines the ID even in name mode. AssetV2[id] is
// then an output mirror, not a second source of funds (AccountCapsule v37).
type transferAssetPlan struct {
	tc                      *core.TransferAssetContract
	issue                   *core.AssetIssueContract
	byID                    bool
	owner, receiver         *core.Account
	debitAfter, creditAfter int64
}

func (p *transferAssetPlan) balance(st *state.State, a *core.Account) (int64, error) {
	if a == nil {
		return 0, nil
	}
	if !p.byID {
		return a.Asset[string(p.issue.Name)], nil
	}
	n, present := a.AssetV2[p.issue.Id]
	if !present && a.AssetOptimized {
		// Native snapshots resolve split balances before returning the account.
		// An unbound optimized capsule alone does not establish a zero balance.
		if err := st.RequireAssetCoverage(a.Address); err != nil {
			return 0, err
		}
	}
	return n, nil
}

func (p *transferAssetPlan) store(a *core.Account, n int64) {
	if !p.byID {
		if a.Asset == nil {
			a.Asset = make(map[string]int64)
		}
		a.Asset[string(p.issue.Name)] = n
	}
	if a.AssetV2 == nil {
		a.AssetV2 = make(map[string]int64)
	}
	a.AssetV2[p.issue.Id] = n
}

func unpackAssetTransfer(c *core.Transaction_Contract) (*core.TransferAssetContract, error) {
	tc := new(core.TransferAssetContract)
	if err := c.GetParameter().UnmarshalTo(tc); err != nil {
		return nil, fmt.Errorf("unpack TransferAssetContract: %w", err)
	}
	return tc, validateTransferAddresses(c.GetType(), tc.OwnerAddress, tc.ToAddress)
}

// Resolve against the current revoking session, including any issuer sponsorship
// or earlier transfer in this block. Do not cache a plan across executions.
func planAssetTransfer(ctx *Context) (*transferAssetPlan, error) {
	tc, err := unpackAssetTransfer(ctx.Contract)
	if err != nil {
		return nil, err
	}
	if len(tc.AssetName) == 0 {
		return nil, errors.New("actuator: TransferAssetContract missing asset")
	}
	if tc.Amount <= 0 {
		return nil, fmt.Errorf("actuator: asset transfer amount must be positive, got %d", tc.Amount)
	}
	if bytes.Equal(tc.OwnerAddress, tc.ToAddress) {
		return nil, errors.New("actuator: cannot transfer asset to self")
	}
	owner, err := ctx.State.Accounts.Get(tc.OwnerAddress)
	if err != nil {
		return nil, fmt.Errorf("actuator: asset owner account missing: %w", err)
	}
	if !bytes.Equal(owner.Address, tc.OwnerAddress) {
		return nil, errors.New("actuator: asset owner account address mismatch")
	}
	issue, byID, err := ctx.State.TransferIssue(tc.AssetName)
	if err != nil {
		return nil, err
	}
	p := &transferAssetPlan{tc: tc, issue: issue, byID: byID, owner: owner}
	balance, err := p.balance(ctx.State, owner)
	if err != nil {
		return nil, err
	}
	if balance < tc.Amount {
		return nil, fmt.Errorf("actuator: insufficient asset %q: %d < %d", tc.AssetName, balance, tc.Amount)
	}
	p.debitAfter = balance - tc.Amount
	p.receiver, err = nativeTransferRecipient(ctx.State, tc.ToAddress)
	if err != nil {
		return nil, err
	}
	if err := validateNativeTransferRecipient(ctx.State, p.receiver, false); err != nil {
		return nil, err
	}
	current, err := p.balance(ctx.State, p.receiver)
	if err != nil {
		return nil, err
	}
	if current < 0 {
		return nil, fmt.Errorf("actuator: negative recipient asset %q balance %d", tc.AssetName, current)
	}
	p.creditAfter, err = nativeTransferCredit("asset", current, tc.Amount)
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (transferAssetActuator) Validate(ctx *Context) error {
	p, err := planAssetTransfer(ctx)
	if err != nil {
		return err
	}
	// In name mode the old V2 mirror can differ. Use the authoritative
	// pre-transfer balances and check both representations after execution.
	c := &transferCheck{
		owner: p.tc.OwnerAddress, recipient: p.tc.ToAddress, amount: p.tc.Amount,
		assetID: p.issue.Id,
	}
	if p.byID {
		c.ownerBefore = p.owner.GetAssetV2()[c.assetID]
		c.recipientBefore = p.receiver.GetAssetV2()[c.assetID]
	} else {
		c.assetName = string(p.issue.Name)
		c.ownerBefore = p.owner.GetAsset()[c.assetName]
		c.recipientBefore = p.receiver.GetAsset()[c.assetName]
	}
	ctx.transfer = c
	return nil
}

func (transferAssetActuator) Execute(ctx *Context) error {
	p, err := planAssetTransfer(ctx)
	if err != nil {
		return err
	}
	if p.receiver == nil {
		p.receiver, err = newNativeAccount(ctx, p.tc.ToAddress, core.AccountType_Normal)
		if err != nil {
			return err
		}
	}
	p.store(p.owner, p.debitAfter)
	p.store(p.receiver, p.creditAfter)
	if err := ctx.State.Accounts.Put(p.owner); err != nil {
		return err
	}
	return ctx.State.Accounts.Put(p.receiver)
}
