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
	marketMaxActiveOrders = 100
	marketMaxMatchCount   = 20
)

func isValidMarketTokenID(id []byte) bool {
	if len(id) == 0 || len(id) > state.MarketTokenIDLength {
		return false
	}
	if isTRXToken(id) {
		return true
	}
	for _, b := range id {
		if b < '0' || b > '9' {
			return false
		}
	}
	return true
}

func marketSafeAdd(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b {
		return 0, errors.New("actuator: market int64 addition overflow")
	}
	if b < 0 && a < math.MinInt64-b {
		return 0, errors.New("actuator: market int64 addition underflow")
	}
	return a + b, nil
}

func marketChargeFee(st *state.State, acct *core.Account, fee int64) error {
	if fee <= 0 {
		return nil
	}
	if err := adjustAccountTokenBalance(acct, []byte(trxTokenSymbol), -fee); err != nil {
		return err
	}
	opt, err := st.Properties.SupportBlackHoleOptimization()
	if err != nil {
		return err
	}
	if opt {
		return st.Properties.BurnTrx(fee)
	}
	return nil
}

func marketRemoveOrderFromAccount(st *state.State, order *core.MarketOrder, newState core.MarketOrder_State) error {
	order.State = newState
	if newState != core.MarketOrder_INACTIVE && newState != core.MarketOrder_CANCELED {
		return nil
	}
	acctOrders, err := st.Market.GetAccountOrder(order.GetOwnerAddress())
	if err != nil {
		return err
	}
	filtered := make([][]byte, 0, len(acctOrders.GetOrders()))
	removed := false
	for _, id := range acctOrders.GetOrders() {
		if !removed && bytes.Equal(id, order.GetOrderId()) {
			removed = true
			continue
		}
		filtered = append(filtered, id)
	}
	acctOrders.Orders = filtered
	if removed && acctOrders.Count > 0 {
		acctOrders.Count--
	}
	return st.Market.PutAccountOrder(acctOrders)
}

func marketOrderListEmpty(l *core.MarketOrderIdList) bool {
	return l == nil || len(l.GetHead()) == 0
}

func marketAddOrderToList(st *state.State, l *core.MarketOrderIdList, order *core.MarketOrder) error {
	orderID := order.GetOrderId()
	if marketOrderListEmpty(l) {
		l.Head = bytes.Clone(orderID)
		l.Tail = bytes.Clone(orderID)
		return nil
	}
	tail, err := st.Market.GetOrder(l.GetTail())
	if err != nil {
		return err
	}
	tail.Next = bytes.Clone(orderID)
	if err := st.Market.PutOrder(tail); err != nil {
		return err
	}
	order.Prev = bytes.Clone(l.GetTail())
	if err := st.Market.PutOrder(order); err != nil {
		return err
	}
	l.Tail = bytes.Clone(orderID)
	return nil
}

func marketRemoveOrderFromList(st *state.State, l *core.MarketOrderIdList, order *core.MarketOrder, pairPriceKey []byte) error {
	var prevOrder, nextOrder *core.MarketOrder
	var err error
	if len(order.GetPrev()) > 0 {
		prevOrder, err = st.Market.GetOrder(order.GetPrev())
		if err != nil {
			return err
		}
	}
	if len(order.GetNext()) > 0 {
		nextOrder, err = st.Market.GetOrder(order.GetNext())
		if err != nil {
			return err
		}
	}

	if prevOrder != nil {
		if nextOrder != nil {
			prevOrder.Next = bytes.Clone(order.GetNext())
		} else {
			prevOrder.Next = nil
		}
		if err := st.Market.PutOrder(prevOrder); err != nil {
			return err
		}
	} else {
		if nextOrder != nil {
			l.Head = bytes.Clone(order.GetNext())
		} else {
			l.Head = nil
		}
		if err := st.Market.PutOrderList(pairPriceKey, l); err != nil {
			return err
		}
	}

	if nextOrder != nil {
		if prevOrder != nil {
			nextOrder.Prev = bytes.Clone(order.GetPrev())
		} else {
			nextOrder.Prev = nil
		}
		if err := st.Market.PutOrder(nextOrder); err != nil {
			return err
		}
	} else {
		if prevOrder != nil {
			l.Tail = bytes.Clone(order.GetPrev())
		} else {
			l.Tail = nil
		}
		if err := st.Market.PutOrderList(pairPriceKey, l); err != nil {
			return err
		}
	}

	order.Prev = nil
	order.Next = nil
	return st.Market.PutOrder(order)
}

func marketReturnSellTokenRemain(order *core.MarketOrder, acct *core.Account) error {
	remain := order.GetSellTokenQuantityRemain()
	if remain > 0 {
		if err := adjustAccountTokenBalance(acct, order.GetSellTokenId(), remain); err != nil {
			return err
		}
	}
	order.SellTokenQuantityRemain = 0
	return nil
}

// marketSellAssetActuator implements MarketSellAssetContract (java-tron MarketSellAssetActuator).
type marketSellAssetActuator struct{}

func (marketSellAssetActuator) Validate(ctx *Context) error {
	allowed, err := ctx.State.Properties.AllowMarketTransaction()
	if err != nil {
		return err
	}
	if !allowed {
		return errors.New("actuator: MarketSellAssetContract disabled (ALLOW_MARKET_TRANSACTION != 1)")
	}
	c := new(core.MarketSellAssetContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return fmt.Errorf("unpack MarketSellAssetContract: %w", err)
	}
	owner := c.GetOwnerAddress()
	if _, err := address.FromBytes(owner); err != nil {
		return fmt.Errorf("actuator: MarketSellAssetContract owner: %w", err)
	}
	acct, err := ctx.State.Accounts.Get(owner)
	if err != nil {
		return fmt.Errorf("actuator: MarketSellAssetContract owner account missing: %w", err)
	}
	sellID, buyID := c.GetSellTokenId(), c.GetBuyTokenId()
	sellQty, buyQty := c.GetSellTokenQuantity(), c.GetBuyTokenQuantity()
	if !isValidMarketTokenID(sellID) {
		return errors.New("actuator: MarketSellAssetContract invalid sell_token_id")
	}
	if !isValidMarketTokenID(buyID) {
		return errors.New("actuator: MarketSellAssetContract invalid buy_token_id")
	}
	if bytes.Equal(sellID, buyID) {
		return errors.New("actuator: MarketSellAssetContract cannot exchange same tokens")
	}
	if sellQty <= 0 || buyQty <= 0 {
		return errors.New("actuator: MarketSellAssetContract token quantity must be positive")
	}
	limit, err := ctx.State.Properties.MarketQuantityLimit()
	if err != nil {
		return err
	}
	if sellQty > limit || buyQty > limit {
		return fmt.Errorf("actuator: MarketSellAssetContract quantity exceeds limit %d", limit)
	}
	acctOrders, err := ctx.State.Market.GetAccountOrder(owner)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return err
	}
	if acctOrders != nil && acctOrders.GetCount() >= marketMaxActiveOrders {
		return fmt.Errorf("actuator: MarketSellAssetContract active order limit %d reached", marketMaxActiveOrders)
	}
	fee, err := ctx.State.Properties.MarketSellFee()
	if err != nil {
		return err
	}
	byID, err := ctx.State.Properties.AssetIDsEnabled()
	if err != nil {
		return err
	}
	if isTRXToken(sellID) {
		need, err := marketSafeAdd(sellQty, fee)
		if err != nil {
			return err
		}
		if acct.GetBalance() < need {
			return errors.New("actuator: MarketSellAssetContract insufficient TRX balance")
		}
	} else {
		if acct.GetBalance() < fee {
			return errors.New("actuator: MarketSellAssetContract insufficient TRX for fee")
		}
		if _, err := ctx.State.AssetIssues.Get(sellID, byID); err != nil {
			return fmt.Errorf("actuator: MarketSellAssetContract sell token %q not found: %w", string(sellID), err)
		}
		if accountTokenBalance(acct, sellID) < sellQty {
			return fmt.Errorf("actuator: MarketSellAssetContract insufficient sell token %q balance", string(sellID))
		}
	}
	if !isTRXToken(buyID) {
		if _, err := ctx.State.AssetIssues.Get(buyID, byID); err != nil {
			return fmt.Errorf("actuator: MarketSellAssetContract buy token %q not found: %w", string(buyID), err)
		}
	}
	return nil
}

func (marketSellAssetActuator) Execute(ctx *Context) error {
	c := new(core.MarketSellAssetContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return err
	}
	owner := c.GetOwnerAddress()
	acct, err := ctx.State.Accounts.Get(owner)
	if err != nil {
		return err
	}
	sellID, buyID := c.GetSellTokenId(), c.GetBuyTokenId()
	sellQty, buyQty := c.GetSellTokenQuantity(), c.GetBuyTokenQuantity()

	fee, err := ctx.State.Properties.MarketSellFee()
	if err != nil {
		return err
	}
	if err := marketChargeFee(ctx.State, acct, fee); err != nil {
		return err
	}
	if err := adjustAccountTokenBalance(acct, sellID, -sellQty); err != nil {
		return err
	}

	// Create and persist taker order.
	acctOrders, err := ctx.State.Market.GetAccountOrder(owner)
	if errors.Is(err, db.ErrNotFound) {
		acctOrders = &core.MarketAccountOrder{OwnerAddress: bytes.Clone(owner)}
	} else if err != nil {
		return err
	}
	orderID := state.MarketCalculateOrderID(owner, sellID, buyID, acctOrders.GetTotalCount())
	now, err := ctx.State.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return err
	}
	takerOrder := &core.MarketOrder{
		OrderId:                 orderID,
		OwnerAddress:            bytes.Clone(owner),
		CreateTime:              now,
		SellTokenId:             bytes.Clone(sellID),
		SellTokenQuantity:       sellQty,
		BuyTokenId:              bytes.Clone(buyID),
		BuyTokenQuantity:        buyQty,
		SellTokenQuantityRemain: sellQty,
		State:                   core.MarketOrder_ACTIVE,
	}
	acctOrders.Orders = append(acctOrders.Orders, bytes.Clone(orderID))
	acctOrders.Count++
	acctOrders.TotalCount++
	if err := ctx.State.Market.PutAccountOrder(acctOrders); err != nil {
		return err
	}
	if err := ctx.State.Market.PutOrder(takerOrder); err != nil {
		return err
	}

	// Match opposing maker orders (maker sells buyID, buys sellID).
	if err := marketMatchOrder(ctx.State, takerOrder, acct); err != nil {
		return err
	}

	// Persist any remaining taker order into the order book.
	if takerOrder.GetSellTokenQuantityRemain() != 0 {
		pairPriceKey := state.MarketCreatePairPriceKey(sellID, buyID, sellQty, buyQty)
		orderList, err := ctx.State.Market.GetOrderList(pairPriceKey)
		if errors.Is(err, db.ErrNotFound) {
			orderList = &core.MarketOrderIdList{}
			if err := ctx.State.Market.AddNewPriceKey(sellID, buyID); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if err := marketAddOrderToList(ctx.State, orderList, takerOrder); err != nil {
			return err
		}
		if err := ctx.State.Market.PutOrderList(pairPriceKey, orderList); err != nil {
			return err
		}
	}

	if err := ctx.State.Market.PutOrder(takerOrder); err != nil {
		return err
	}
	acct.LatestOprationTime = ctx.Block.Timestamp
	return ctx.State.Accounts.Put(acct)
}

func marketMatchOrder(st *state.State, takerOrder *core.MarketOrder, takerAcct *core.Account) error {
	makerSellID := takerOrder.GetBuyTokenId()
	makerBuyID := takerOrder.GetSellTokenId()
	makerPair := state.MarketCreatePairKey(makerSellID, makerBuyID)

	makerPriceNum, err := st.Market.GetPriceNum(makerPair)
	if err != nil || makerPriceNum == 0 {
		return err
	}
	remainCount := makerPriceNum
	priceKeys, err := st.Market.PriceKeysList(makerSellID, makerBuyID, marketMaxMatchCount+1)
	if err != nil {
		return err
	}

	matchCount := 0
	for takerOrder.GetSellTokenQuantityRemain() != 0 && len(priceKeys) > 0 {
		pairPriceKey := priceKeys[0]
		makerSellPrice, makerBuyPrice := state.MarketDecodePriceKey(pairPriceKey)
		if !state.MarketPriceMatch(takerOrder.GetSellTokenQuantity(), takerOrder.GetBuyTokenQuantity(), makerSellPrice, makerBuyPrice) {
			return nil
		}
		orderList, err := st.Market.GetOrderList(pairPriceKey)
		if err != nil {
			return err
		}
		for takerOrder.GetSellTokenQuantityRemain() != 0 && !marketOrderListEmpty(orderList) {
			makerOrder, err := st.Market.GetOrder(orderList.GetHead())
			if err != nil {
				return err
			}
			if err := marketMatchSingleOrder(st, takerOrder, makerOrder, takerAcct); err != nil {
				return err
			}
			if makerOrder.GetSellTokenQuantityRemain() == 0 {
				if err := marketRemoveOrderFromList(st, orderList, makerOrder, pairPriceKey); err != nil {
					return err
				}
			}
			matchCount++
			if matchCount > marketMaxMatchCount {
				return fmt.Errorf("actuator: MarketSellAssetContract exceeded max match count %d", marketMaxMatchCount)
			}
		}
		if marketOrderListEmpty(orderList) {
			if err := st.Market.DeleteOrderList(pairPriceKey); err != nil {
				return err
			}
			priceKeys = priceKeys[1:]
			remainCount--
			if remainCount <= 0 {
				if err := st.Market.DeletePair(makerPair); err != nil {
					return err
				}
				break
			}
			if err := st.Market.SetPriceNum(makerPair, remainCount); err != nil {
				return err
			}
		}
	}
	return nil
}

func marketMatchSingleOrder(st *state.State, takerOrder, makerOrder *core.MarketOrder, takerAcct *core.Account) error {
	takerSellRemain := takerOrder.GetSellTokenQuantityRemain()
	makerSellQty := makerOrder.GetSellTokenQuantity()
	makerBuyQty := makerOrder.GetBuyTokenQuantity()
	makerSellRemain := makerOrder.GetSellTokenQuantityRemain()

	takerBuyRemain, err := mulDivFloor(takerSellRemain, makerSellQty, makerBuyQty)
	if err != nil {
		return err
	}
	if takerBuyRemain == 0 {
		takerOrder.SellTokenQuantityReturn = takerOrder.GetSellTokenQuantityRemain()
		if err := marketReturnSellTokenRemain(takerOrder, takerAcct); err != nil {
			return err
		}
		return marketRemoveOrderFromAccount(st, takerOrder, core.MarketOrder_INACTIVE)
	}

	var takerReceive, makerReceive int64
	switch {
	case takerBuyRemain == makerSellRemain:
		makerReceive, err = mulDivFloor(makerSellRemain, makerBuyQty, makerSellQty)
		if err != nil {
			return err
		}
		takerReceive = makerSellRemain
		takerLeft := takerSellRemain - makerReceive
		takerOrder.SellTokenQuantityRemain = takerLeft
		makerOrder.SellTokenQuantityRemain = 0
		if takerLeft == 0 {
			if err := marketRemoveOrderFromAccount(st, takerOrder, core.MarketOrder_INACTIVE); err != nil {
				return err
			}
		}
		if err := marketRemoveOrderFromAccount(st, makerOrder, core.MarketOrder_INACTIVE); err != nil {
			return err
		}
	case takerBuyRemain < makerSellRemain:
		takerReceive = takerBuyRemain
		makerReceive = takerSellRemain
		takerOrder.SellTokenQuantityRemain = 0
		if err := marketRemoveOrderFromAccount(st, takerOrder, core.MarketOrder_INACTIVE); err != nil {
			return err
		}
		makerOrder.SellTokenQuantityRemain = makerSellRemain - takerBuyRemain
	default:
		takerReceive = makerSellRemain
		makerReceive, err = mulDivFloor(makerSellRemain, makerBuyQty, makerSellQty)
		if err != nil {
			return err
		}
		if err := marketRemoveOrderFromAccount(st, makerOrder, core.MarketOrder_INACTIVE); err != nil {
			return err
		}
		if makerReceive == 0 {
			makerOrder.SellTokenQuantityReturn = makerOrder.GetSellTokenQuantityRemain()
			makerAcct, err := st.Accounts.Get(makerOrder.GetOwnerAddress())
			if err != nil {
				return err
			}
			if bytes.Equal(makerAcct.GetAddress(), takerAcct.GetAddress()) {
				makerAcct = takerAcct
			}
			if err := marketReturnSellTokenRemain(makerOrder, makerAcct); err != nil {
				return err
			}
			if !bytes.Equal(makerOrder.GetOwnerAddress(), takerAcct.GetAddress()) {
				if err := st.Accounts.Put(makerAcct); err != nil {
					return err
				}
			}
			return st.Market.PutOrder(makerOrder)
		}
		makerOrder.SellTokenQuantityRemain = 0
		takerOrder.SellTokenQuantityRemain = takerSellRemain - makerReceive
	}

	if err := st.Market.PutOrder(makerOrder); err != nil {
		return err
	}
	if err := adjustAccountTokenBalance(takerAcct, takerOrder.GetBuyTokenId(), takerReceive); err != nil {
		return err
	}
	if bytes.Equal(makerOrder.GetOwnerAddress(), takerAcct.GetAddress()) {
		return adjustAccountTokenBalance(takerAcct, makerOrder.GetBuyTokenId(), makerReceive)
	}
	makerAcct, err := st.Accounts.Get(makerOrder.GetOwnerAddress())
	if err != nil {
		return err
	}
	if err := adjustAccountTokenBalance(makerAcct, makerOrder.GetBuyTokenId(), makerReceive); err != nil {
		return err
	}
	return st.Accounts.Put(makerAcct)
}

// marketCancelOrderActuator implements MarketCancelOrderContract (java-tron MarketCancelOrderActuator).
type marketCancelOrderActuator struct{}

func (marketCancelOrderActuator) Validate(ctx *Context) error {
	allowed, err := ctx.State.Properties.AllowMarketTransaction()
	if err != nil {
		return err
	}
	if !allowed {
		return errors.New("actuator: MarketCancelOrderContract disabled (ALLOW_MARKET_TRANSACTION != 1)")
	}
	c := new(core.MarketCancelOrderContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return fmt.Errorf("unpack MarketCancelOrderContract: %w", err)
	}
	owner := c.GetOwnerAddress()
	if _, err := address.FromBytes(owner); err != nil {
		return fmt.Errorf("actuator: MarketCancelOrderContract owner: %w", err)
	}
	acct, err := ctx.State.Accounts.Get(owner)
	if err != nil {
		return fmt.Errorf("actuator: MarketCancelOrderContract owner account missing: %w", err)
	}
	order, err := ctx.State.Market.GetOrder(c.GetOrderId())
	if err != nil {
		return fmt.Errorf("actuator: MarketCancelOrderContract order missing: %w", err)
	}
	if order.GetState() != core.MarketOrder_ACTIVE {
		return errors.New("actuator: MarketCancelOrderContract order is not active")
	}
	if !bytes.Equal(order.GetOwnerAddress(), acct.GetAddress()) {
		return errors.New("actuator: MarketCancelOrderContract order does not belong to owner")
	}
	fee, err := ctx.State.Properties.MarketCancelFee()
	if err != nil {
		return err
	}
	if acct.GetBalance() < fee {
		return errors.New("actuator: MarketCancelOrderContract insufficient TRX for fee")
	}
	return nil
}

func (marketCancelOrderActuator) Execute(ctx *Context) error {
	c := new(core.MarketCancelOrderContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return err
	}
	owner := c.GetOwnerAddress()
	acct, err := ctx.State.Accounts.Get(owner)
	if err != nil {
		return err
	}
	order, err := ctx.State.Market.GetOrder(c.GetOrderId())
	if err != nil {
		return err
	}
	fee, err := ctx.State.Properties.MarketCancelFee()
	if err != nil {
		return err
	}
	if err := marketChargeFee(ctx.State, acct, fee); err != nil {
		return err
	}
	if err := marketReturnSellTokenRemain(order, acct); err != nil {
		return err
	}
	if err := marketRemoveOrderFromAccount(ctx.State, order, core.MarketOrder_CANCELED); err != nil {
		return err
	}
	acct.LatestOprationTime = ctx.Block.Timestamp
	if err := ctx.State.Accounts.Put(acct); err != nil {
		return err
	}
	if err := ctx.State.Market.PutOrder(order); err != nil {
		return err
	}

	pairPriceKey := state.MarketCreatePairPriceKey(
		order.GetSellTokenId(),
		order.GetBuyTokenId(),
		order.GetSellTokenQuantity(),
		order.GetBuyTokenQuantity(),
	)
	orderList, err := ctx.State.Market.GetOrderList(pairPriceKey)
	if err != nil {
		return err
	}
	if err := marketRemoveOrderFromList(ctx.State, orderList, order, pairPriceKey); err != nil {
		return err
	}
	if marketOrderListEmpty(orderList) {
		if err := ctx.State.Market.DeleteOrderList(pairPriceKey); err != nil {
			return err
		}
		pairKey := state.MarketCreatePairKey(order.GetSellTokenId(), order.GetBuyTokenId())
		remain, err := ctx.State.Market.GetPriceNum(pairKey)
		if err != nil {
			return err
		}
		remain--
		if remain <= 0 {
			return ctx.State.Market.DeletePair(pairKey)
		}
		return ctx.State.Market.SetPriceNum(pairKey, remain)
	}
	return nil
}
