package resource

import "math"

// JVM's narrowing conversion (NaN -> 0; infinities/overflow saturate).
func resourceLong(x float64) int64 {
	if math.IsNaN(x) {
		return 0
	}
	if x >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	if x <= float64(math.MinInt64) {
		return math.MinInt64
	}
	return int64(x)
}

// DelegationUsedPrincipal converts recovered usage to sun in the native
// evaluation order: the initial long multiplication precedes the double ratio.
func DelegationUsedPrincipal(usage, weight, limit int64) int64 {
	return resourceLong(float64(usage*trxPrecision) * (float64(weight) / float64(limit)))
}

// TVMUsageBalance mirrors RepositoryImpl.getAccount{Energy,Net}UsageBalanceAndRestoreSeconds:
// (long)((double)newUsage * totalWeight / totalLimit * TRX_PRECISION).
func TVMUsageBalance(usage, weight, limit int64) int64 {
	if usage <= 0 {
		return 0
	}
	return resourceLong(float64(usage) * float64(weight) / float64(limit) * float64(trxPrecision))
}

// TVMCheckUnDelegateClean mirrors FreezeV2Util.checkUndelegateResource's clean split:
// (long)(amount * ((double)(resourceLimit - usedBalance) / resourceLimit)).
func TVMCheckUnDelegateClean(amount, resourceLimit, usedBalance int64) int64 {
	if amount <= 0 || resourceLimit <= usedBalance {
		return 0
	}
	return resourceLong(float64(amount) * (float64(resourceLimit-usedBalance) / float64(resourceLimit)))
}

// RecalledUsage transfers only the smaller of the recalled stake's entire
// resource limit and its share of receiver usage. frozen includes ALL four
// eligible kinds of receiver stake, before subtracting the principal.
func RecalledUsage(sun, frozen, recovered, limit, weight int64) int64 {
	cap := resourceLong((float64(sun) / float64(trxPrecision)) * (float64(limit) / float64(weight)))
	share := resourceLong(float64(recovered) * (float64(sun) / float64(frozen)))
	return min(cap, share)
}

// WithRecalledUsage is ResourceProcessor.unDelegateIncrease. Unlike ordinary
// consumption, transferred usage brings its receiver's REMAINING window with
// it, rather than starting another 24h period. recv is already aged to now.
func (w UsageWindow) WithRecalledUsage(amount int64, recv UsageWindow, now int64, p WindowPolicy) UsageWindow {
	if amount <= 0 {
		return w
	}
	o := w.Consume(0, now, p)
	used := o.Usage + amount
	if p.Scaled {
		a, b := max(int64(0), o.scaledSlots()), max(int64(0), recv.scaledSlots())
		o.RawSize = min(DefaultWindowSlots*windowSizePrecision, divideCeil(o.Usage*a+amount*b, used))
		o.Optimized = true
	} else {
		a, b := max(int64(0), o.slots()), max(int64(0), recv.slots())
		o.RawSize = (o.Usage*a + amount*b) / used
	}
	o.Usage = used
	return o
}
