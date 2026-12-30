package actuator

import (
	"errors"
	"math"
	"math/big"
	"strconv"
)

var errExchangeOverflow = errors.New("actuator: exchange arithmetic overflow")

// AbstractExchangeActuator checks signed long operations only when #98 is on.
type exchangeMath struct{ hardened bool }

func (m exchangeMath) add(x, y int64) (int64, error) {
	sum := x + y
	if m.hardened && (y > 0 && sum < x || y < 0 && sum > x) {
		return 0, errExchangeOverflow
	}
	return sum, nil
}

func (m exchangeMath) sub(x, y int64) (int64, error) {
	diff := x - y
	if m.hardened && (y > 0 && diff > x || y < 0 && diff < x) {
		return 0, errExchangeOverflow
	}
	return diff, nil
}

// roundedRatio returns (a*b / denominator) rounded HALF_UP at the requested
// decimal scale. All quantities here are positive. Keep the product wide.
func roundedRatio(a, b, denominator, scale int64) *big.Int {
	num := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	num.Mul(num, big.NewInt(scale))
	num.Add(num, big.NewInt(denominator/2))
	return num.Quo(num, big.NewInt(denominator))
}

// ExchangeWithdrawActuator compares the remainder after rounding the
// proportional quantity to four decimal places. The relative tolerance is
// exactly 0.0001, so the scaled remainder must be <= the integral quantity.
func (m exchangeMath) preciseWithdrawal(other, amount, reserve, integral int64) bool {
	const scale = 10000
	scaled := roundedRatio(other, amount, reserve, scale)
	if !m.hardened {
		rounded, _ := new(big.Rat).SetFrac(scaled, big.NewInt(scale)).Float64()
		return (rounded-float64(integral))/float64(integral) <= 0.0001
	}
	whole := new(big.Int).Mul(big.NewInt(integral), big.NewInt(scale))
	return scaled.Sub(scaled, whole).Cmp(big.NewInt(integral)) <= 0
}

// safeExchangeOut follows SafeExchangeProcessor.exchangeToSupply and
// exchangeFromSupply. A constant-product shortcut loses the two StrictMath
// rounding steps. The inputs have already passed the exchange balance checks.
func safeExchangeOut(sell, buy, quantity int64) (int64, error) {
	if sell <= 0 || buy <= 0 || quantity <= 0 {
		return 0, errors.New("actuator: non-positive exchange quantity or reserve")
	}
	if sell > math.MaxInt64-quantity {
		return 0, errExchangeOverflow
	}
	const supply int64 = 1_000_000_000_000_000_000
	ratio := roundedRatio(quantity, 1, sell+quantity, supply)
	ratio.Add(ratio, big.NewInt(supply))
	base, _ := new(big.Rat).SetFrac(ratio, big.NewInt(supply)).Float64()
	relay := exchangePow(base, 0.0005)

	// BigDecimal.valueOf(relay) is in [1, 1.001) with at most 16 fractional
	// digits. Multiplying its excess by 10^18, truncating to an integer,
	// then dividing by 10^18 at scale 18 and adding 1 reproduces that
	// same decimal exactly. Its doubleValue therefore round-trips to relay.
	result := exchangePow(relay, 2000)
	// BigDecimal.valueOf uses the decimal rendering, not the exact binary
	// fraction. Multiply before truncating DOWN and checking longValueExact.
	decimal, ok := new(big.Rat).SetString(strconv.FormatFloat(result, 'f', -1, 64))
	if !ok {
		return 0, errExchangeOverflow
	}
	gain := new(big.Int).Sub(decimal.Num(), decimal.Denom())
	gain.Mul(gain, big.NewInt(buy))
	gain.Quo(gain, decimal.Denom())
	if !gain.IsInt64() {
		return 0, errExchangeOverflow
	}
	return gain.Int64(), nil
}
