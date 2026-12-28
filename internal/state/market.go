package state

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math/big"
	"sort"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// MarketTokenIDLength is java-tron MarketUtils.TOKEN_ID_LENGTH (len("9223372036854775807") == 19).
const MarketTokenIDLength = 19

var (
	marketOrderPrefix            = []byte("mo/")
	marketAccountPrefix          = []byte("ma/")
	marketPairToPricePrefix      = []byte("mp/")
	marketPairPriceToOrderPrefix = []byte("mpo/")
)

// MarketStore persists TRON's on-chain orderbook (MarketSellAssetContract /
// MarketCancelOrderContract) across its four java-tron tables:
//   - market_order              -> mo/<order_id>
//   - market_account            -> ma/<owner_address>
//   - market_pair_to_price      -> mp/<pair_key(38B)>
//   - market_pair_price_to_order -> mpo/<pair_price_key(54B)>
type MarketStore struct{ db *db.Database }

// MarketCalculateOrderID reproduces java-tron MarketUtils.calculateOrderId:
// Keccak256(owner || sellTokenId[19] || buyTokenId[19] || bigEndian(totalCount)).
func MarketCalculateOrderID(owner, sellTokenID, buyTokenID []byte, totalCount int64) []byte {
	buf := make([]byte, len(owner)+MarketTokenIDLength*2+8)
	copy(buf, owner)
	copy(buf[len(owner):len(owner)+MarketTokenIDLength], sellTokenID)
	copy(buf[len(owner)+MarketTokenIDLength:len(owner)+MarketTokenIDLength*2], buyTokenID)
	binary.BigEndian.PutUint64(buf[len(owner)+MarketTokenIDLength*2:], uint64(totalCount))
	return crypto.Keccak256(buf)
}

// MarketCreatePairKey builds the 38-byte pair key (sellTokenID[19] || buyTokenID[19]).
func MarketCreatePairKey(sellTokenID, buyTokenID []byte) []byte {
	buf := make([]byte, MarketTokenIDLength*2)
	copy(buf[:MarketTokenIDLength], sellTokenID)
	copy(buf[MarketTokenIDLength:], buyTokenID)
	return buf
}

// MarketCreatePairPriceKey builds the 54-byte GCD-normalized pair-price key
// matching java-tron MarketUtils.createPairPriceKey.
func MarketCreatePairPriceKey(sellTokenID, buyTokenID []byte, sellQty, buyQty int64) []byte {
	if g := marketGCD(sellQty, buyQty); g > 0 {
		sellQty /= g
		buyQty /= g
	}
	buf := make([]byte, MarketTokenIDLength*2+16)
	copy(buf[:MarketTokenIDLength], sellTokenID)
	copy(buf[MarketTokenIDLength:MarketTokenIDLength*2], buyTokenID)
	binary.BigEndian.PutUint64(buf[MarketTokenIDLength*2:MarketTokenIDLength*2+8], uint64(sellQty))
	binary.BigEndian.PutUint64(buf[MarketTokenIDLength*2+8:], uint64(buyQty))
	return buf
}

// MarketPairPriceHeadKey returns the (0, 0) sentinel head key for a trading pair.
func MarketPairPriceHeadKey(sellTokenID, buyTokenID []byte) []byte {
	return MarketCreatePairPriceKey(sellTokenID, buyTokenID, 0, 0)
}

// MarketDecodePriceKey extracts (sellQty, buyQty) from a 54-byte pair-price key.
func MarketDecodePriceKey(key []byte) (sellQty, buyQty int64) {
	if len(key) < MarketTokenIDLength*2+16 {
		return 0, 0
	}
	sellQty = int64(binary.BigEndian.Uint64(key[MarketTokenIDLength*2 : MarketTokenIDLength*2+8]))
	buyQty = int64(binary.BigEndian.Uint64(key[MarketTokenIDLength*2+8 : MarketTokenIDLength*2+16]))
	return sellQty, buyQty
}

// MarketComparePrice compares price1 (buy1/sell1) vs price2 (buy2/sell2) using
// exact arbitrary-precision arithmetic, matching java-tron MarketComparator.comparePrice.
func MarketComparePrice(sell1, buy1, sell2, buy2 int64) int {
	lhs := new(big.Int).Mul(big.NewInt(buy1), big.NewInt(sell2))
	rhs := new(big.Int).Mul(big.NewInt(buy2), big.NewInt(sell1))
	return lhs.Cmp(rhs)
}

// MarketComparePriceKey implements java-tron MarketComparator.comparePriceKey
// (also used as the LevelDB comparator "MarketOrderPriceComparator").
func MarketComparePriceKey(o1, o2 []byte) int {
	pairLen := MarketTokenIDLength * 2
	if len(o1) < pairLen+16 || len(o2) < pairLen+16 {
		return bytes.Compare(o1, o2)
	}
	if cmp := bytes.Compare(o1[:pairLen], o2[:pairLen]); cmp != 0 {
		return cmp
	}
	s1, b1 := MarketDecodePriceKey(o1)
	s2, b2 := MarketDecodePriceKey(o2)
	z1 := s1 == 0 || b1 == 0
	z2 := s2 == 0 || b2 == 0
	switch {
	case z1 && z2:
		return 0
	case z1:
		return -1
	case z2:
		return 1
	default:
		return MarketComparePrice(s1, b1, s2, b2)
	}
}

// MarketPriceMatch reports whether takerPrice >= makerPrice
// (matching java-tron MarketUtils.priceMatch).
func MarketPriceMatch(takerSell, takerBuy, makerSell, makerBuy int64) bool {
	return MarketComparePrice(takerBuy, takerSell, makerSell, makerBuy) >= 0
}

func marketGCD(a, b int64) int64 {
	if a == 0 || b == 0 {
		return 0
	}
	if a < 0 {
		a = -a
	}
	if b < 0 {
		b = -b
	}
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// GetOrder loads a MarketOrder by order_id, or returns db.ErrNotFound.
func (s *MarketStore) GetOrder(orderID []byte) (*core.MarketOrder, error) {
	b, err := s.db.Get(nsKey(marketOrderPrefix, orderID))
	if err != nil {
		return nil, err
	}
	o := new(core.MarketOrder)
	if err := proto.Unmarshal(b, o); err != nil {
		return nil, err
	}
	return o, nil
}

// PutOrder stores a MarketOrder under its OrderId.
func (s *MarketStore) PutOrder(o *core.MarketOrder) error {
	b, err := marshal.Marshal(o)
	if err != nil {
		return err
	}
	return s.db.Put(nsKey(marketOrderPrefix, o.GetOrderId()), b)
}

// GetAccountOrder loads a MarketAccountOrder for owner, or returns db.ErrNotFound.
func (s *MarketStore) GetAccountOrder(owner []byte) (*core.MarketAccountOrder, error) {
	b, err := s.db.Get(nsKey(marketAccountPrefix, owner))
	if err != nil {
		return nil, err
	}
	a := new(core.MarketAccountOrder)
	if err := proto.Unmarshal(b, a); err != nil {
		return nil, err
	}
	return a, nil
}

// PutAccountOrder stores a MarketAccountOrder under its OwnerAddress.
func (s *MarketStore) PutAccountOrder(a *core.MarketAccountOrder) error {
	b, err := marshal.Marshal(a)
	if err != nil {
		return err
	}
	return s.db.Put(nsKey(marketAccountPrefix, a.GetOwnerAddress()), b)
}

// GetPriceNum returns the number of distinct active price levels for pairKey (0 if absent).
func (s *MarketStore) GetPriceNum(pairKey []byte) (int64, error) {
	b, err := s.db.Get(nsKey(marketPairToPricePrefix, pairKey))
	if errors.Is(err, db.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if len(b) < 8 {
		return 0, nil
	}
	return int64(binary.BigEndian.Uint64(b[:8])), nil
}

// SetPriceNum stores the active price-level count for pairKey.
func (s *MarketStore) SetPriceNum(pairKey []byte, n int64) error {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(n))
	return s.db.Put(nsKey(marketPairToPricePrefix, pairKey), buf[:])
}

// DeletePair removes a pair entry from market_pair_to_price.
func (s *MarketStore) DeletePair(pairKey []byte) error {
	return s.db.Delete(nsKey(marketPairToPricePrefix, pairKey))
}

// AddNewPriceKey mirrors java-tron MarketPairToPriceStore.addNewPriceKey:
// increments the pair's price count and seeds the (0,0) head sentinel on first insert.
func (s *MarketStore) AddNewPriceKey(sellTokenID, buyTokenID []byte) error {
	pairKey := MarketCreatePairKey(sellTokenID, buyTokenID)
	has, err := s.db.Has(nsKey(marketPairToPricePrefix, pairKey))
	if err != nil {
		return err
	}
	var next int64 = 1
	if has {
		cur, err := s.GetPriceNum(pairKey)
		if err != nil {
			return err
		}
		next = cur + 1
	} else {
		headKey := MarketPairPriceHeadKey(sellTokenID, buyTokenID)
		if err := s.PutOrderList(headKey, &core.MarketOrderIdList{}); err != nil {
			return err
		}
	}
	return s.SetPriceNum(pairKey, next)
}

// GetOrderList loads a MarketOrderIdList for pairPriceKey, or returns db.ErrNotFound.
func (s *MarketStore) GetOrderList(pairPriceKey []byte) (*core.MarketOrderIdList, error) {
	b, err := s.db.Get(nsKey(marketPairPriceToOrderPrefix, pairPriceKey))
	if err != nil {
		return nil, err
	}
	l := new(core.MarketOrderIdList)
	if err := proto.Unmarshal(b, l); err != nil {
		return nil, err
	}
	return l, nil
}

// PutOrderList stores a MarketOrderIdList under pairPriceKey.
func (s *MarketStore) PutOrderList(pairPriceKey []byte, l *core.MarketOrderIdList) error {
	b, err := marshal.Marshal(l)
	if err != nil {
		return err
	}
	return s.db.Put(nsKey(marketPairPriceToOrderPrefix, pairPriceKey), b)
}

// DeleteOrderList removes pairPriceKey from market_pair_price_to_order.
func (s *MarketStore) DeleteOrderList(pairPriceKey []byte) error {
	return s.db.Delete(nsKey(marketPairPriceToOrderPrefix, pairPriceKey))
}

// PriceKeysList returns up to limit lowest-price keys for (sellTokenID, buyTokenID),
// excluding the (0,0) head sentinel and sorted in ascending MarketComparePriceKey order.
func (s *MarketStore) PriceKeysList(sellTokenID, buyTokenID []byte, limit int) ([][]byte, error) {
	if limit <= 0 {
		return nil, nil
	}
	pairKey := MarketCreatePairKey(sellTokenID, buyTokenID)
	headKey := MarketPairPriceHeadKey(sellTokenID, buyTokenID)
	prefix := nsKey(marketPairPriceToOrderPrefix, pairKey)
	pairs, err := s.db.Scan(prefix)
	if err != nil {
		return nil, err
	}
	keys := make([][]byte, 0, len(pairs))
	for _, p := range pairs {
		raw := p.Key[len(marketPairPriceToOrderPrefix):]
		if bytes.Equal(raw, headKey) {
			continue
		}
		keys = append(keys, bytes.Clone(raw))
	}
	sort.Slice(keys, func(i, j int) bool {
		return MarketComparePriceKey(keys[i], keys[j]) < 0
	})
	if len(keys) > limit {
		keys = keys[:limit]
	}
	return keys, nil
}
