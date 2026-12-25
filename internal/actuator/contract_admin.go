package actuator

import (
	"bytes"
	"errors"
	"fmt"
	"math/big"
	"strconv"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/address"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	defaultAccountUpgradeCost = int64(9999_000_000)
	defaultAssetIssueFee      = int64(1024_000_000)
	defaultLatestTokenID      = int64(1000000)
)

// ---- UpdateSettingContract (33) ----

type updateSettingActuator struct{}

func (updateSettingActuator) unpack(ctx *Context) (*core.UpdateSettingContract, error) {
	c := new(core.UpdateSettingContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return nil, fmt.Errorf("unpack UpdateSettingContract: %w", err)
	}
	return c, nil
}

func (a updateSettingActuator) Validate(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid owner address: %w", err)
	}
	if _, err := address.FromBytes(c.GetContractAddress()); err != nil {
		return fmt.Errorf("actuator: invalid contract address: %w", err)
	}
	pct := c.GetConsumeUserResourcePercent()
	if pct < 0 || pct > 100 {
		return fmt.Errorf("actuator: consume_user_resource_percent %d out of [0,100]", pct)
	}
	if _, err := ctx.State.Accounts.Get(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: updateSetting owner missing: %w", err)
	}
	meta, err := ctx.State.Contracts.GetMetadata(c.GetContractAddress())
	if err != nil {
		return fmt.Errorf("actuator: updateSetting contract missing: %w", err)
	}
	if !bytes.Equal(meta.GetOriginAddress(), c.GetOwnerAddress()) {
		return errors.New("actuator: account is not the owner of the contract")
	}
	return nil
}

func (a updateSettingActuator) Execute(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	meta, err := ctx.State.Contracts.GetMetadata(c.GetContractAddress())
	if err != nil {
		return err
	}
	meta.ConsumeUserResourcePercent = c.GetConsumeUserResourcePercent()
	return ctx.State.Contracts.PutMetadata(meta)
}

// ---- UpdateEnergyLimitContract (45) ----

type updateEnergyLimitActuator struct{}

func (updateEnergyLimitActuator) unpack(ctx *Context) (*core.UpdateEnergyLimitContract, error) {
	c := new(core.UpdateEnergyLimitContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return nil, fmt.Errorf("unpack UpdateEnergyLimitContract: %w", err)
	}
	return c, nil
}

func (a updateEnergyLimitActuator) Validate(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid owner address: %w", err)
	}
	if _, err := address.FromBytes(c.GetContractAddress()); err != nil {
		return fmt.Errorf("actuator: invalid contract address: %w", err)
	}
	if c.GetOriginEnergyLimit() <= 0 {
		return fmt.Errorf("actuator: origin_energy_limit must be > 0, got %d", c.GetOriginEnergyLimit())
	}
	if _, err := ctx.State.Accounts.Get(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: updateEnergyLimit owner missing: %w", err)
	}
	meta, err := ctx.State.Contracts.GetMetadata(c.GetContractAddress())
	if err != nil {
		return fmt.Errorf("actuator: updateEnergyLimit contract missing: %w", err)
	}
	if !bytes.Equal(meta.GetOriginAddress(), c.GetOwnerAddress()) {
		return errors.New("actuator: account is not the owner of the contract")
	}
	return nil
}

func (a updateEnergyLimitActuator) Execute(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	meta, err := ctx.State.Contracts.GetMetadata(c.GetContractAddress())
	if err != nil {
		return err
	}
	meta.OriginEnergyLimit = c.GetOriginEnergyLimit()
	return ctx.State.Contracts.PutMetadata(meta)
}

// ---- ClearABIContract (48) ----

type clearABIActuator struct{}

func (clearABIActuator) unpack(ctx *Context) (*core.ClearABIContract, error) {
	c := new(core.ClearABIContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return nil, fmt.Errorf("unpack ClearABIContract: %w", err)
	}
	return c, nil
}

func (a clearABIActuator) Validate(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid owner address: %w", err)
	}
	if _, err := address.FromBytes(c.GetContractAddress()); err != nil {
		return fmt.Errorf("actuator: invalid contract address: %w", err)
	}
	if _, err := ctx.State.Accounts.Get(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: clearABI owner missing: %w", err)
	}
	meta, err := ctx.State.Contracts.GetMetadata(c.GetContractAddress())
	if err != nil {
		return fmt.Errorf("actuator: clearABI contract missing: %w", err)
	}
	if !bytes.Equal(meta.GetOriginAddress(), c.GetOwnerAddress()) {
		return errors.New("actuator: account is not the owner of the contract")
	}
	return nil
}

func (a clearABIActuator) Execute(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	meta, err := ctx.State.Contracts.GetMetadata(c.GetContractAddress())
	if err != nil {
		return err
	}
	meta.Abi = nil
	if err := ctx.State.Contracts.PutMetadata(meta); err != nil {
		return err
	}
	return ctx.State.Contracts.ClearABI(c.GetContractAddress())
}

// ---- UpdateBrokerageContract (49) ----

type updateBrokerageActuator struct{}

func (updateBrokerageActuator) unpack(ctx *Context) (*core.UpdateBrokerageContract, error) {
	c := new(core.UpdateBrokerageContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return nil, fmt.Errorf("unpack UpdateBrokerageContract: %w", err)
	}
	return c, nil
}

func (a updateBrokerageActuator) Validate(ctx *Context) error {
	on, err := ctx.State.Properties.AllowChangeDelegation()
	if err != nil {
		return err
	}
	if !on {
		return errors.New("actuator: not support UpdateBrokerageContract, CHANGE_DELEGATION is off")
	}
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid owner address: %w", err)
	}
	if c.GetBrokerage() < 0 || c.GetBrokerage() > 100 {
		return fmt.Errorf("actuator: brokerage %d out of [0,100]", c.GetBrokerage())
	}
	if _, err := ctx.State.Witnesses.Get(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: not witness: %w", err)
	}
	if _, err := ctx.State.Accounts.Get(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: witness account missing: %w", err)
	}
	return nil
}

func (a updateBrokerageActuator) Execute(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	return ctx.State.Delegation.SetBrokerage(c.GetOwnerAddress(), int(c.GetBrokerage()))
}

// ---- WitnessCreateContract (5) & WitnessUpdateContract (8) ----

type witnessCreateActuator struct{}

func (witnessCreateActuator) unpack(ctx *Context) (*core.WitnessCreateContract, error) {
	c := new(core.WitnessCreateContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return nil, fmt.Errorf("unpack WitnessCreateContract: %w", err)
	}
	return c, nil
}

func (a witnessCreateActuator) Validate(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid witness owner address: %w", err)
	}
	if len(c.GetUrl()) == 0 || len(c.GetUrl()) > 256 {
		return errors.New("actuator: invalid witness url length")
	}
	if _, err := ctx.State.Witnesses.Get(c.GetOwnerAddress()); err == nil {
		return errors.New("actuator: witness already exists")
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return fmt.Errorf("actuator: witness creator account missing: %w", err)
	}
	cost, ok, err := ctx.State.Properties.GetInt64([]byte("ACCOUNT_UPGRADE_COST"))
	if err != nil {
		return err
	}
	if !ok {
		cost = defaultAccountUpgradeCost
	}
	if acct.GetBalance() < cost {
		return ErrInsufficientBalance
	}
	return nil
}

func (a witnessCreateActuator) Execute(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return err
	}
	cost, ok, err := ctx.State.Properties.GetInt64([]byte("ACCOUNT_UPGRADE_COST"))
	if err != nil {
		return err
	}
	if !ok {
		cost = defaultAccountUpgradeCost
	}
	if acct.GetBalance() < cost {
		return ErrInsufficientBalance
	}
	acct.Balance -= cost
	acct.IsWitness = true
	if err := ctx.State.Accounts.Put(acct); err != nil {
		return err
	}
	return ctx.State.Witnesses.Put(&core.Witness{
		Address: append([]byte(nil), c.GetOwnerAddress()...),
		Url:     string(c.GetUrl()),
	})
}

type witnessUpdateActuator struct{}

func (witnessUpdateActuator) unpack(ctx *Context) (*core.WitnessUpdateContract, error) {
	c := new(core.WitnessUpdateContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return nil, fmt.Errorf("unpack WitnessUpdateContract: %w", err)
	}
	return c, nil
}

func (a witnessUpdateActuator) Validate(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid witness owner address: %w", err)
	}
	if len(c.GetUpdateUrl()) == 0 || len(c.GetUpdateUrl()) > 256 {
		return errors.New("actuator: invalid witness update url length")
	}
	if _, err := ctx.State.Accounts.Get(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: witness owner account missing: %w", err)
	}
	if _, err := ctx.State.Witnesses.Get(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: witness does not exist: %w", err)
	}
	return nil
}

func (a witnessUpdateActuator) Execute(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	w, err := ctx.State.Witnesses.Get(c.GetOwnerAddress())
	if err != nil {
		return err
	}
	w.Url = string(c.GetUpdateUrl())
	return ctx.State.Witnesses.Put(w)
}

// ---- SetAccountIdContract (19) ----

type setAccountIdActuator struct{}

func (setAccountIdActuator) unpack(ctx *Context) (*core.SetAccountIdContract, error) {
	c := new(core.SetAccountIdContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return nil, fmt.Errorf("unpack SetAccountIdContract: %w", err)
	}
	return c, nil
}

func (a setAccountIdActuator) Validate(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid owner address: %w", err)
	}
	if len(c.GetAccountId()) < 8 || len(c.GetAccountId()) > 32 {
		return errors.New("actuator: invalid account id length")
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return fmt.Errorf("actuator: setAccountId owner missing: %w", err)
	}
	if len(acct.GetAccountId()) != 0 {
		return errors.New("actuator: account id already set")
	}
	return nil
}

func (a setAccountIdActuator) Execute(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return err
	}
	acct.AccountId = append([]byte(nil), c.GetAccountId()...)
	return ctx.State.Accounts.Put(acct)
}

// ---- AssetIssueContract (6), ParticipateAssetIssueContract (9),
//      UnfreezeAssetContract (14), UpdateAssetContract (15) ----

type assetIssueActuator struct{}

func (assetIssueActuator) unpack(ctx *Context) (*core.AssetIssueContract, error) {
	c := new(core.AssetIssueContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return nil, fmt.Errorf("unpack AssetIssueContract: %w", err)
	}
	return c, nil
}

func (a assetIssueActuator) Validate(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid asset issuer address: %w", err)
	}
	if len(c.GetName()) == 0 || len(c.GetName()) > 32 {
		return errors.New("actuator: invalid asset name length")
	}
	if c.GetTotalSupply() <= 0 || c.GetTrxNum() <= 0 || c.GetNum() <= 0 {
		return errors.New("actuator: asset supply/exchange rate must be positive")
	}
	if c.GetEndTime() <= c.GetStartTime() {
		return errors.New("actuator: asset end_time must exceed start_time")
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return fmt.Errorf("actuator: asset issuer account missing: %w", err)
	}
	if len(acct.GetAssetIssuedName()) != 0 || len(acct.GetAssetIssued_ID()) != 0 {
		return errors.New("actuator: account has already issued an asset")
	}
	fee, ok, err := ctx.State.Properties.GetInt64([]byte("ASSET_ISSUE_FEE"))
	if err != nil {
		return err
	}
	if !ok {
		fee = defaultAssetIssueFee
	}
	if acct.GetBalance() < fee {
		return ErrInsufficientBalance
	}
	var frozenTotal int64
	for _, f := range c.GetFrozenSupply() {
		if f.GetFrozenAmount() <= 0 || f.GetFrozenDays() < 1 {
			return errors.New("actuator: invalid frozen_supply entry")
		}
		frozenTotal += f.GetFrozenAmount()
	}
	if frozenTotal > c.GetTotalSupply() {
		return errors.New("actuator: frozen_supply exceeds total_supply")
	}
	return nil
}

func (a assetIssueActuator) Execute(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return err
	}
	props := ctx.State.Properties
	fee, ok, err := props.GetInt64([]byte("ASSET_ISSUE_FEE"))
	if err != nil {
		return err
	}
	if !ok {
		fee = defaultAssetIssueFee
	}
	if acct.GetBalance() < fee {
		return ErrInsufficientBalance
	}
	latestID, ok, err := props.GetInt64([]byte("LATEST_ASSET_ISSUE_ID"))
	if err != nil {
		return err
	}
	if !ok || latestID < defaultLatestTokenID {
		latestID = defaultLatestTokenID
	}
	tokenID := latestID + 1
	if err := props.PutInt64([]byte("LATEST_ASSET_ISSUE_ID"), tokenID); err != nil {
		return err
	}

	issue := proto.Clone(c).(*core.AssetIssueContract)
	issue.Id = strconv.FormatInt(tokenID, 10)
	byID, err := props.AssetIDsEnabled()
	if err != nil {
		return err
	}
	if err := ctx.State.AssetIssues.Put(issue, true); err != nil {
		return err
	}
	if !byID {
		if err := ctx.State.AssetIssues.Put(issue, false); err != nil {
			return err
		}
	}

	now, err := props.LatestBlockHeaderTimestamp()
	if err != nil {
		return err
	}
	var frozenTotal int64
	for _, f := range issue.GetFrozenSupply() {
		frozenTotal += f.GetFrozenAmount()
		acct.FrozenSupply = append(acct.FrozenSupply, &core.Account_Frozen{
			FrozenBalance: f.GetFrozenAmount(),
			ExpireTime:    now + f.GetFrozenDays()*frozenPeriodMs,
		})
	}
	liquid := issue.GetTotalSupply() - frozenTotal
	acct.Balance -= fee
	acct.AssetIssuedName = append([]byte(nil), issue.GetName()...)
	acct.AssetIssued_ID = []byte(issue.Id)
	if acct.AssetV2 == nil {
		acct.AssetV2 = make(map[string]int64)
	}
	acct.AssetV2[issue.Id] = liquid
	if !byID {
		if acct.Asset == nil {
			acct.Asset = make(map[string]int64)
		}
		acct.Asset[string(issue.GetName())] = liquid
	}
	return ctx.State.Accounts.Put(acct)
}

type participateAssetIssueActuator struct{}

func (participateAssetIssueActuator) unpack(ctx *Context) (*core.ParticipateAssetIssueContract, error) {
	c := new(core.ParticipateAssetIssueContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return nil, fmt.Errorf("unpack ParticipateAssetIssueContract: %w", err)
	}
	return c, nil
}

func (a participateAssetIssueActuator) Validate(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid participant address: %w", err)
	}
	if _, err := address.FromBytes(c.GetToAddress()); err != nil {
		return fmt.Errorf("actuator: invalid issuer address: %w", err)
	}
	if bytes.Equal(c.GetOwnerAddress(), c.GetToAddress()) {
		return errors.New("actuator: cannot participate in own asset issue")
	}
	if c.GetAmount() <= 0 {
		return errors.New("actuator: participate amount must be positive")
	}
	issue, _, err := ctx.State.TransferIssue(c.GetAssetName())
	if err != nil {
		return err
	}
	if !bytes.Equal(issue.GetOwnerAddress(), c.GetToAddress()) {
		return errors.New("actuator: to_address does not own asset issue")
	}
	now, err := ctx.State.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return err
	}
	if now < issue.GetStartTime() || now >= issue.GetEndTime() {
		return errors.New("actuator: asset issue is not active")
	}
	owner, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return fmt.Errorf("actuator: participant account missing: %w", err)
	}
	if owner.GetBalance() < c.GetAmount() {
		return ErrInsufficientBalance
	}
	if _, err := ctx.State.Accounts.Get(c.GetToAddress()); err != nil {
		return fmt.Errorf("actuator: issuer account missing: %w", err)
	}
	return nil
}

func (a participateAssetIssueActuator) Execute(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	issue, byID, err := ctx.State.TransferIssue(c.GetAssetName())
	if err != nil {
		return err
	}
	owner, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return err
	}
	issuer, err := ctx.State.Accounts.Get(c.GetToAddress())
	if err != nil {
		return err
	}
	ex := new(big.Int).Mul(big.NewInt(c.GetAmount()), big.NewInt(int64(issue.GetNum())))
	ex.Div(ex, big.NewInt(int64(issue.GetTrxNum())))
	if !ex.IsInt64() {
		return errors.New("actuator: participate exchange overflow")
	}
	exchangeAmount := ex.Int64()
	if owner.GetBalance() < c.GetAmount() {
		return ErrInsufficientBalance
	}
	owner.Balance -= c.GetAmount()
	issuer.Balance += c.GetAmount()

	if issuer.AssetV2 == nil {
		issuer.AssetV2 = make(map[string]int64)
	}
	if owner.AssetV2 == nil {
		owner.AssetV2 = make(map[string]int64)
	}
	issuer.AssetV2[issue.Id] -= exchangeAmount
	owner.AssetV2[issue.Id] += exchangeAmount
	if !byID {
		name := string(issue.GetName())
		if issuer.Asset == nil {
			issuer.Asset = make(map[string]int64)
		}
		if owner.Asset == nil {
			owner.Asset = make(map[string]int64)
		}
		issuer.Asset[name] -= exchangeAmount
		owner.Asset[name] += exchangeAmount
	}
	if err := ctx.State.Accounts.Put(owner); err != nil {
		return err
	}
	return ctx.State.Accounts.Put(issuer)
}

type unfreezeAssetActuator struct{}

func (unfreezeAssetActuator) unpack(ctx *Context) (*core.UnfreezeAssetContract, error) {
	c := new(core.UnfreezeAssetContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return nil, fmt.Errorf("unpack UnfreezeAssetContract: %w", err)
	}
	return c, nil
}

func (a unfreezeAssetActuator) Validate(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid owner address: %w", err)
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return fmt.Errorf("actuator: unfreezeAsset owner missing: %w", err)
	}
	now, err := ctx.State.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return err
	}
	for _, f := range acct.GetFrozenSupply() {
		if f.GetFrozenBalance() > 0 && f.GetExpireTime() <= now {
			return nil
		}
	}
	return errors.New("actuator: no expired frozen_supply to unfreeze")
}

func (a unfreezeAssetActuator) Execute(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return err
	}
	now, err := ctx.State.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return err
	}
	byID, err := ctx.State.Properties.AssetIDsEnabled()
	if err != nil {
		return err
	}
	var unfrozen int64
	kept := acct.FrozenSupply[:0]
	for _, f := range acct.GetFrozenSupply() {
		if f.GetExpireTime() <= now {
			unfrozen += f.GetFrozenBalance()
		} else {
			kept = append(kept, f)
		}
	}
	acct.FrozenSupply = kept
	if unfrozen > 0 {
		if len(acct.GetAssetIssued_ID()) > 0 {
			if acct.AssetV2 == nil {
				acct.AssetV2 = make(map[string]int64)
			}
			acct.AssetV2[string(acct.GetAssetIssued_ID())] += unfrozen
		}
		if !byID && len(acct.GetAssetIssuedName()) > 0 {
			if acct.Asset == nil {
				acct.Asset = make(map[string]int64)
			}
			acct.Asset[string(acct.GetAssetIssuedName())] += unfrozen
		}
	}
	return ctx.State.Accounts.Put(acct)
}

type updateAssetActuator struct{}

func (updateAssetActuator) unpack(ctx *Context) (*core.UpdateAssetContract, error) {
	c := new(core.UpdateAssetContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return nil, fmt.Errorf("unpack UpdateAssetContract: %w", err)
	}
	return c, nil
}

func (a updateAssetActuator) Validate(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: invalid owner address: %w", err)
	}
	if len(c.GetDescription()) > 200 || len(c.GetUrl()) > 256 || c.GetNewLimit() < 0 || c.GetNewPublicLimit() < 0 {
		return errors.New("actuator: invalid UpdateAssetContract fields")
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return fmt.Errorf("actuator: updateAsset owner missing: %w", err)
	}
	byID, err := ctx.State.Properties.AssetIDsEnabled()
	if err != nil {
		return err
	}
	key := acct.GetAssetIssuedName()
	if byID {
		key = acct.GetAssetIssued_ID()
	}
	if len(key) == 0 {
		return errors.New("actuator: account has not issued an asset")
	}
	if _, err := ctx.State.AssetIssues.Get(key, byID); err != nil {
		return fmt.Errorf("actuator: issued asset missing: %w", err)
	}
	return nil
}

func (a updateAssetActuator) Execute(ctx *Context) error {
	c, err := a.unpack(ctx)
	if err != nil {
		return err
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return err
	}
	byID, err := ctx.State.Properties.AssetIDsEnabled()
	if err != nil {
		return err
	}
	key := acct.GetAssetIssuedName()
	if byID {
		key = acct.GetAssetIssued_ID()
	}
	issue, err := ctx.State.AssetIssues.Get(key, byID)
	if err != nil {
		return err
	}
	issue.Description = append([]byte(nil), c.GetDescription()...)
	issue.Url = append([]byte(nil), c.GetUrl()...)
	issue.FreeAssetNetLimit = c.GetNewLimit()
	issue.PublicFreeAssetNetLimit = c.GetNewPublicLimit()
	return ctx.State.AssetIssues.Put(issue, byID)
}
