package resource

import (
	"errors"
	"math/big"
)

// exactQuotient mirrors BigInteger.divide[AndRemainder] and longValueExact.
// Check the quotient before rounding and before the caller applies any cap.
func exactQuotient(n, d *big.Int, ceil bool) (int64, error) {
	if d.Sign() == 0 {
		return 0, errors.New("resource: division by zero")
	}
	var q, rem big.Int
	q.QuoRem(n, d, &rem)
	if !q.IsInt64() {
		return 0, errors.New("resource: quotient exceeds int64")
	}
	if ceil && rem.Sign() > 0 {
		q.Add(&q, big.NewInt(1))
		if !q.IsInt64() {
			return 0, errors.New("resource: rounded quotient exceeds int64")
		}
	}
	return q.Int64(), nil
}

// weighted divides a sum of two products exactly once. Before TIP-833 the
// products and sum intentionally wrap like Java longs. The second term can
// be zero for a single average or recovered usage.
func (p WindowPolicy) weighted(a, b, c, d, divisor int64, ceil bool) (int64, error) {
	if divisor == 0 {
		return 0, errors.New("resource: division by zero")
	}
	if !p.Harden {
		n := a*b + c*d
		if ceil {
			return divideCeil(n, divisor), nil
		}
		return n / divisor, nil
	}
	var x, y big.Int
	x.Mul(big.NewInt(a), big.NewInt(b))
	y.Mul(big.NewInt(c), big.NewInt(d))
	return exactQuotient(x.Add(&x, &y), big.NewInt(divisor), ceil)
}

// GlobalLimit implements both ResourceProcessor quota formulas. V1 discards
// fractional TRX first. V2 keeps the SUN through the final division.
func (p WindowPolicy) GlobalLimit(sun, limit, weight int64) (int64, error) {
	if weight == 0 || !p.Stake2 && sun < trxPrecision {
		return 0, nil
	}
	if !p.Harden {
		w := float64(sun / trxPrecision)
		if p.Stake2 {
			w = float64(sun) / float64(trxPrecision)
		}
		return resourceLong(w * (float64(limit) / float64(weight))), nil
	}
	den := big.NewInt(weight)
	if p.Stake2 {
		den.Mul(den, big.NewInt(trxPrecision))
	} else {
		sun /= trxPrecision
	}
	num := new(big.Int).Mul(big.NewInt(sun), big.NewInt(limit))
	return exactQuotient(num, den, false)
}

// UsageBalance is RepositoryImpl.usageToBalance for the TVM resource queries.
// DelegateResourceActuator's principal conversion retains its double ratio.
func (p WindowPolicy) UsageBalance(usage, weight, limit int64) (int64, error) {
	if !p.Harden {
		return TVMUsageBalance(usage, weight, limit), nil
	}
	n := new(big.Int).Mul(big.NewInt(usage), big.NewInt(weight))
	return exactQuotient(n.Mul(n, big.NewInt(trxPrecision)), big.NewInt(limit), false)
}
