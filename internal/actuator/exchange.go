package actuator

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"math/big"

	"github.com/Redchar1992/go-tron/internal/address"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// TIP-937 checks the close level before any account or exchange lookup.
// Phase one still permits owners to withdraw. Only phase two blocks that path.
func checkExchangeOpen(ctx *Context) error {
	level, err := exchangeCloseLevel(ctx)
	if err != nil {
		return err
	}
	kind := ctx.Contract.GetType()
	closed := level >= 1
	if kind == core.Transaction_Contract_ExchangeWithdrawContract {
		closed = level == 2
	}
	if closed {
		return fmt.Errorf("actuator: %v is rejected by exchange close level %d", kind, level)
	}
	return nil
}

func exchangeCloseLevel(ctx *Context) (int32, error) {
	n, _, err := ctx.State.Properties.GetInt64([]byte("CLOSE_EXCHANGE"))
	return int32(n), err
}

func exchangeCalculation(ctx *Context) (exchangeMath, error) {
	v, _, err := ctx.State.Properties.GetInt64([]byte("ALLOW_HARDEN_EXCHANGE_CALCULATION"))
	return exchangeMath{hardened: v == 1}, err
}

const trxTokenSymbol = "_"

func isTRXToken(id []byte) bool {
	return string(id) == trxTokenSymbol
}

func accountTokenBalance(a *core.Account, tokenID []byte) int64 {
	if isTRXToken(tokenID) {
		return a.GetBalance()
	}
	return a.GetAssetV2()[string(tokenID)]
}

func adjustAccountTokenBalance(a *core.Account, tokenID []byte, delta int64) error {
	return exchangeMath{}.adjustAccount(a, tokenID, delta)
}

func (m exchangeMath) adjustAccount(a *core.Account, tokenID []byte, delta int64) error {
	cur := accountTokenBalance(a, tokenID)
	next, err := m.add(cur, delta)
	if err != nil {
		return err
	}
	if isTRXToken(tokenID) {
		if next < 0 {
			return fmt.Errorf("actuator: insufficient TRX balance (%d + %d < 0)", a.GetBalance(), delta)
		}
		a.Balance = next
		return nil
	}
	key := string(tokenID)
	if next < 0 {
		return fmt.Errorf("actuator: insufficient TRC10 %q balance (%d + %d < 0)", key, cur, delta)
	}
	if a.AssetV2 == nil {
		a.AssetV2 = make(map[string]int64)
	}
	a.AssetV2[key] = next
	return nil
}

func mulDivFloor(a, b, denom int64) (int64, error) {
	if denom <= 0 {
		return 0, errors.New("actuator: exchange non-positive denominator")
	}
	num := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	q := new(big.Int).Quo(num, big.NewInt(denom))
	if !q.IsInt64() {
		return 0, errExchangeOverflow
	}
	return q.Int64(), nil
}

// exchangeCreateActuator implements ExchangeCreateContract (java-tron ExchangeCreateActuator).
type exchangeCreateActuator struct{}

func (exchangeCreateActuator) Validate(ctx *Context) error {
	if err := checkExchangeOpen(ctx); err != nil {
		return err
	}
	c := new(core.ExchangeCreateContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return fmt.Errorf("unpack ExchangeCreateContract: %w", err)
	}
	owner := c.GetOwnerAddress()
	if _, err := address.FromBytes(owner); err != nil {
		return fmt.Errorf("actuator: ExchangeCreateContract owner: %w", err)
	}
	acct, err := ctx.State.Accounts.Get(owner)
	if err != nil {
		return fmt.Errorf("actuator: ExchangeCreateContract owner account missing: %w", err)
	}
	firstID, secondID := c.GetFirstTokenId(), c.GetSecondTokenId()
	firstBal, secondBal := c.GetFirstTokenBalance(), c.GetSecondTokenBalance()
	if len(firstID) == 0 || len(secondID) == 0 {
		return errors.New("actuator: ExchangeCreateContract empty token id")
	}
	if bytes.Equal(firstID, secondID) {
		return errors.New("actuator: ExchangeCreateContract tokens must differ")
	}
	limit, err := ctx.State.Properties.ExchangeBalanceLimit()
	if err != nil {
		return err
	}
	if firstBal <= 0 || secondBal <= 0 || firstBal > limit || secondBal > limit {
		return errors.New("actuator: ExchangeCreateContract balance out of range")
	}
	createFee, err := ctx.State.Properties.ExchangeCreateFee()
	if err != nil {
		return err
	}
	m, err := exchangeCalculation(ctx)
	if err != nil {
		return err
	}
	if acct.GetBalance() < createFee {
		return errors.New("actuator: insufficient exchange creation fee")
	}
	needTRX := createFee
	if isTRXToken(firstID) {
		needTRX, err = m.add(needTRX, firstBal)
		if err != nil {
			return err
		}
	} else if accountTokenBalance(acct, firstID) < firstBal {
		return fmt.Errorf("actuator: ExchangeCreateContract insufficient token %q", string(firstID))
	}
	if isTRXToken(secondID) {
		needTRX, err = m.add(needTRX, secondBal)
		if err != nil {
			return err
		}
	} else if accountTokenBalance(acct, secondID) < secondBal {
		return fmt.Errorf("actuator: ExchangeCreateContract insufficient token %q", string(secondID))
	}
	if acct.GetBalance() < needTRX {
		return fmt.Errorf("actuator: ExchangeCreateContract insufficient TRX (%d < %d)", acct.GetBalance(), needTRX)
	}
	return nil
}

func (exchangeCreateActuator) Execute(ctx *Context) error {
	c := new(core.ExchangeCreateContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return err
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return err
	}
	createFee, err := ctx.State.Properties.ExchangeCreateFee()
	if err != nil {
		return err
	}
	m, err := exchangeCalculation(ctx)
	if err != nil {
		return err
	}
	latest, err := ctx.State.Properties.LatestExchangeNum()
	if err != nil {
		return err
	}
	id, err := m.add(latest, 1)
	if err != nil {
		return err
	}
	if err := m.adjustAccount(acct, []byte(trxTokenSymbol), -createFee); err != nil {
		return err
	}
	if err := m.adjustAccount(acct, c.GetFirstTokenId(), -c.GetFirstTokenBalance()); err != nil {
		return err
	}
	if err := m.adjustAccount(acct, c.GetSecondTokenId(), -c.GetSecondTokenBalance()); err != nil {
		return err
	}
	acct.LatestOprationTime = ctx.Block.Timestamp
	if err := ctx.State.Accounts.Put(acct); err != nil {
		return err
	}

	now, err := ctx.State.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return err
	}
	if now == 0 {
		now = ctx.Block.Timestamp
	}
	ex := &core.Exchange{
		ExchangeId:         id,
		CreatorAddress:     append([]byte(nil), c.GetOwnerAddress()...),
		CreateTime:         now,
		FirstTokenId:       append([]byte(nil), c.GetFirstTokenId()...),
		FirstTokenBalance:  c.GetFirstTokenBalance(),
		SecondTokenId:      append([]byte(nil), c.GetSecondTokenId()...),
		SecondTokenBalance: c.GetSecondTokenBalance(),
	}
	if err := ctx.State.Exchanges.Put(ex); err != nil {
		return err
	}
	return ctx.State.Properties.SaveLatestExchangeNum(id)
}

// Work on a detached Exchange capsule in either direction. Validation
// discards it. Execution stores it only after both account changes succeed.
type exchangePair struct {
	token, other *int64
	otherID      []byte
}

func exchangeBalances(ex *core.Exchange, id []byte) (exchangePair, error) {
	if ex.FirstTokenBalance == 0 || ex.SecondTokenBalance == 0 {
		return exchangePair{}, errors.New("actuator: exchange has zero reserves")
	}
	switch {
	case bytes.Equal(id, ex.FirstTokenId):
		return exchangePair{&ex.FirstTokenBalance, &ex.SecondTokenBalance, ex.SecondTokenId}, nil
	case bytes.Equal(id, ex.SecondTokenId):
		return exchangePair{&ex.SecondTokenBalance, &ex.FirstTokenBalance, ex.FirstTokenId}, nil
	default:
		return exchangePair{}, errors.New("actuator: token not in exchange")
	}
}

func (p exchangePair) update(token, other int64, tokenOp, otherOp func(int64, int64) (int64, error)) error {
	first, err := tokenOp(*p.token, token)
	if err != nil {
		return err
	}
	second, err := otherOp(*p.other, other)
	if err != nil {
		return err
	}
	*p.token, *p.other = first, second
	return nil
}

// exchangeInjectActuator implements ExchangeInjectContract.
type exchangeInjectActuator struct{}

func (exchangeInjectActuator) Validate(ctx *Context) error {
	if err := checkExchangeOpen(ctx); err != nil {
		return err
	}
	c := new(core.ExchangeInjectContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return fmt.Errorf("unpack ExchangeInjectContract: %w", err)
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: ExchangeInjectContract owner: %w", err)
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return fmt.Errorf("actuator: ExchangeInjectContract owner account missing: %w", err)
	}
	ex, err := ctx.State.Exchanges.Get(c.GetExchangeId())
	if err != nil {
		return fmt.Errorf("actuator: ExchangeInjectContract exchange %d missing: %w", c.GetExchangeId(), err)
	}
	if !bytes.Equal(acct.GetAddress(), ex.GetCreatorAddress()) {
		return errors.New("actuator: ExchangeInjectContract caller is not creator")
	}
	quant := c.GetQuant()
	if quant <= 0 {
		return errors.New("actuator: ExchangeInjectContract quant must be positive")
	}
	pair, err := exchangeBalances(ex, c.GetTokenId())
	if err != nil {
		return err
	}
	m, err := exchangeCalculation(ctx)
	if err != nil {
		return err
	}
	otherQuant, err := mulDivFloor(*pair.other, quant, *pair.token)
	if err != nil {
		return err
	}
	if err = pair.update(quant, otherQuant, m.add, m.add); err != nil {
		return err
	}
	if otherQuant <= 0 {
		return errors.New("actuator: ExchangeInjectContract proportional quant is zero")
	}
	limit, err := ctx.State.Properties.ExchangeBalanceLimit()
	if err != nil {
		return err
	}
	if *pair.token > limit || *pair.other > limit {
		return errors.New("actuator: ExchangeInjectContract exceeds balance limit")
	}
	if accountTokenBalance(acct, c.GetTokenId()) < quant || accountTokenBalance(acct, pair.otherID) < otherQuant {
		return errors.New("actuator: ExchangeInjectContract insufficient balance")
	}
	return nil
}

func (exchangeInjectActuator) Execute(ctx *Context) error {
	c := new(core.ExchangeInjectContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return err
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return err
	}
	ex, err := ctx.State.Exchanges.Get(c.GetExchangeId())
	if err != nil {
		return err
	}
	quant := c.GetQuant()
	pair, err := exchangeBalances(ex, c.GetTokenId())
	if err != nil {
		return err
	}
	m, err := exchangeCalculation(ctx)
	if err != nil {
		return err
	}
	// Java validates with BigInteger but executes floorDiv(multiplyExact(...)).
	if quant <= 0 || *pair.other <= 0 || *pair.token <= 0 || *pair.other > math.MaxInt64/quant {
		return errExchangeOverflow
	}
	otherQuant := *pair.other * quant / *pair.token
	if err = pair.update(quant, otherQuant, m.add, m.add); err != nil {
		return err
	}
	if err := m.adjustAccount(acct, c.GetTokenId(), -quant); err != nil {
		return err
	}
	if err := m.adjustAccount(acct, pair.otherID, -otherQuant); err != nil {
		return err
	}
	acct.LatestOprationTime = ctx.Block.Timestamp
	if err := ctx.State.Accounts.Put(acct); err != nil {
		return err
	}
	return ctx.State.Exchanges.Put(ex)
}

// exchangeWithdrawActuator implements ExchangeWithdrawContract.
type exchangeWithdrawActuator struct{}

func (exchangeWithdrawActuator) Validate(ctx *Context) error {
	if err := checkExchangeOpen(ctx); err != nil {
		return err
	}
	c := new(core.ExchangeWithdrawContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return fmt.Errorf("unpack ExchangeWithdrawContract: %w", err)
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: ExchangeWithdrawContract owner: %w", err)
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return fmt.Errorf("actuator: ExchangeWithdrawContract owner account missing: %w", err)
	}
	ex, err := ctx.State.Exchanges.Get(c.GetExchangeId())
	if err != nil {
		return fmt.Errorf("actuator: ExchangeWithdrawContract exchange %d missing: %w", c.GetExchangeId(), err)
	}
	if !bytes.Equal(acct.GetAddress(), ex.GetCreatorAddress()) {
		return errors.New("actuator: ExchangeWithdrawContract caller is not creator")
	}
	quant := c.GetQuant()
	pair, err := exchangeBalances(ex, c.GetTokenId())
	if err != nil {
		return err
	}
	tokenBal, otherBal := *pair.token, *pair.other
	if quant <= 0 || quant > tokenBal {
		return errors.New("actuator: ExchangeWithdrawContract quant out of range")
	}
	otherQuant, err := mulDivFloor(otherBal, quant, tokenBal)
	if err != nil {
		return err
	}
	if otherQuant <= 0 || otherQuant > otherBal {
		return errors.New("actuator: ExchangeWithdrawContract proportional quant out of range")
	}
	m, err := exchangeCalculation(ctx)
	if err != nil {
		return err
	}
	if !m.preciseWithdrawal(otherBal, quant, tokenBal, otherQuant) {
		return errors.New("actuator: ExchangeWithdrawContract not precise enough")
	}
	return nil
}

func (exchangeWithdrawActuator) Execute(ctx *Context) error {
	c := new(core.ExchangeWithdrawContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return err
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return err
	}
	ex, err := ctx.State.Exchanges.Get(c.GetExchangeId())
	if err != nil {
		return err
	}
	quant := c.GetQuant()
	pair, err := exchangeBalances(ex, c.GetTokenId())
	if err != nil {
		return err
	}
	m, err := exchangeCalculation(ctx)
	if err != nil {
		return err
	}
	otherQuant, err := mulDivFloor(*pair.other, quant, *pair.token)
	if err != nil {
		return err
	}
	if err = pair.update(quant, otherQuant, m.sub, m.sub); err != nil {
		return err
	}
	if err := m.adjustAccount(acct, c.GetTokenId(), quant); err != nil {
		return err
	}
	if err := m.adjustAccount(acct, pair.otherID, otherQuant); err != nil {
		return err
	}
	acct.LatestOprationTime = ctx.Block.Timestamp
	if err := ctx.State.Accounts.Put(acct); err != nil {
		return err
	}
	return ctx.State.Exchanges.Put(ex)
}

// exchangeTransactionActuator implements ExchangeTransactionContract (Bancor AMM swap).
type exchangeTransactionActuator struct{}

func bancorOut(sellBal, buyBal, sellQuant int64) (int64, error) {
	newSell := new(big.Int).Add(big.NewInt(sellBal), big.NewInt(sellQuant))
	if newSell.Sign() <= 0 {
		return 0, errors.New("actuator: exchange non-positive pool")
	}
	num := new(big.Int).Mul(big.NewInt(buyBal), big.NewInt(sellQuant))
	out := new(big.Int).Quo(num, newSell)
	if !out.IsInt64() {
		return 0, errors.New("actuator: exchange swap overflow")
	}
	return out.Int64(), nil
}

// ExchangeCapsule.transaction runs the same quote and reserve update
// during validation and execution.
func (m exchangeMath) swap(pair exchangePair, quant int64) (int64, error) {
	quote := bancorOut
	if m.hardened {
		quote = safeExchangeOut
	}
	out, err := quote(*pair.token, *pair.other, quant)
	if err != nil {
		return 0, err
	}
	if err = pair.update(quant, out, m.add, m.sub); err != nil {
		return 0, err
	}
	if m.hardened && (*pair.token < 0 || *pair.other < 0) {
		return 0, errors.New("actuator: negative exchange reserve after transaction")
	}
	return out, nil
}

func (exchangeTransactionActuator) Validate(ctx *Context) error {
	if err := checkExchangeOpen(ctx); err != nil {
		return err
	}
	c := new(core.ExchangeTransactionContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return fmt.Errorf("unpack ExchangeTransactionContract: %w", err)
	}
	if _, err := address.FromBytes(c.GetOwnerAddress()); err != nil {
		return fmt.Errorf("actuator: ExchangeTransactionContract owner: %w", err)
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return fmt.Errorf("actuator: ExchangeTransactionContract owner account missing: %w", err)
	}
	ex, err := ctx.State.Exchanges.Get(c.GetExchangeId())
	if err != nil {
		return fmt.Errorf("actuator: ExchangeTransactionContract exchange %d missing: %w", c.GetExchangeId(), err)
	}
	quant := c.GetQuant()
	if quant <= 0 {
		return errors.New("actuator: ExchangeTransactionContract quant must be positive")
	}
	if c.GetExpected() <= 0 {
		return errors.New("actuator: ExchangeTransactionContract expected must be positive")
	}
	pair, err := exchangeBalances(ex, c.GetTokenId())
	if err != nil {
		return err
	}
	m, err := exchangeCalculation(ctx)
	if err != nil {
		return err
	}
	limit, err := ctx.State.Properties.ExchangeBalanceLimit()
	if err != nil {
		return err
	}
	newBalance, err := m.add(*pair.token, quant)
	if err != nil {
		return err
	}
	if newBalance > limit {
		return errors.New("actuator: ExchangeTransactionContract exceeds balance limit")
	}
	if accountTokenBalance(acct, c.GetTokenId()) < quant {
		return errors.New("actuator: ExchangeTransactionContract insufficient sell balance")
	}
	out, err := m.swap(pair, quant)
	if err != nil {
		return err
	}
	if out < c.GetExpected() {
		return fmt.Errorf("actuator: ExchangeTransactionContract output %d < expected %d", out, c.GetExpected())
	}
	return nil
}

func (exchangeTransactionActuator) Execute(ctx *Context) error {
	c := new(core.ExchangeTransactionContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return err
	}
	acct, err := ctx.State.Accounts.Get(c.GetOwnerAddress())
	if err != nil {
		return err
	}
	ex, err := ctx.State.Exchanges.Get(c.GetExchangeId())
	if err != nil {
		return err
	}
	quant := c.GetQuant()
	pair, err := exchangeBalances(ex, c.GetTokenId())
	if err != nil {
		return err
	}
	m, err := exchangeCalculation(ctx)
	if err != nil {
		return err
	}
	out, err := m.swap(pair, quant)
	if err != nil {
		return err
	}
	if err := m.adjustAccount(acct, c.GetTokenId(), -quant); err != nil {
		return err
	}
	if err := m.adjustAccount(acct, pair.otherID, out); err != nil {
		return err
	}
	acct.LatestOprationTime = ctx.Block.Timestamp
	if err := ctx.State.Accounts.Put(acct); err != nil {
		return err
	}
	return ctx.State.Exchanges.Put(ex)
}
