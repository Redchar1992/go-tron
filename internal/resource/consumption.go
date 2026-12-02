package resource

// WindowPolicy distinguishes the fixed 24h window, the initial Stake 2.0
// weighted window, and the subsequent millislots representation. Scaled has
// no effect without Stake2, as in supportAllowCancelAllUnfreezeV2().
type WindowPolicy struct{ Stake2, Scaled bool }

// UsageWindow is the raw, persisted protobuf representation for either
// bandwidth or energy. LastSlot is never a Unix millisecond timestamp.
type UsageWindow struct {
	Usage, LastSlot, RawSize int64
	Optimized                bool
}

// decayedAverage keeps the resource at java-tron's fixed-point precision
// through the decay; converting to whole usage before adding is NOT neutral.
func decayedAverage(usage, last, now, window int64) int64 {
	avg := divideCeil(usage*usagePrecision, window)
	if last == now {
		return avg
	}
	if last+window <= now {
		return 0
	}
	decay := float64(window-(now-last)) / float64(window)
	return roundHalfUp(float64(avg) * decay)
}

// IncreaseUsage is ResourceProcessor.increase(long,...): both averages use
// a single window. Used by the account-free and global-public pools too.
func IncreaseUsage(old, add, last, now, window int64) int64 {
	if window <= 0 {
		window = DefaultWindowSlots
	}
	return (decayedAverage(old, last, now, window) + divideCeil(add*usagePrecision, window)) * window / usagePrecision
}

func (w UsageWindow) slots() int64 {
	return DecodedWindowSlots(w.RawSize, w.Optimized) // getWindowSize is shared by both resources
}
func (w UsageWindow) scaledSlots() int64 {
	switch {
	case w.RawSize == 0:
		return DefaultWindowSlots * windowSizePrecision
	case w.Optimized:
		return w.RawSize
	default:
		return w.RawSize * windowSizePrecision
	}
}

// Recovered is an admission probe. Never persist its output on a rejected lane.
func (w UsageWindow) Recovered(now int64, p WindowPolicy) int64 {
	window := DefaultWindowSlots
	if p.Stake2 {
		window = w.slots()
	}
	return IncreaseUsage(w.Usage, 0, w.LastSlot, now, window)
}

// Consume is the successful write-back in BandwidthProcessor/EnergyProcessor.
// Legacy settlement first materializes recovered usage. After Stake 2.0
// java-tron adds the OLD and DEFAULT window products BEFORE truncating and
// persists the weighted remaining window (optionally in 1/1000 slot units).
func (w UsageWindow) Consume(add, now int64, p WindowPolicy) UsageWindow {
	if !p.Stake2 {
		w.Usage = IncreaseUsage(w.Recovered(now, p), add, now, now, DefaultWindowSlots)
		w.LastSlot = now
		return w
	}
	oldWindow := w.slots()
	oldAverage := decayedAverage(w.Usage, w.LastSlot, now, oldWindow)
	addAverage := divideCeil(add*usagePrecision, DefaultWindowSlots)
	remaining := oldAverage * oldWindow / usagePrecision
	used := (oldAverage*oldWindow + addAverage*DefaultWindowSlots) / usagePrecision
	age := now - w.LastSlot
	if p.Scaled {
		full := DefaultWindowSlots * windowSizePrecision
		raw := full
		if remaining != 0 {
			raw = min(full, divideCeil(remaining*(w.scaledSlots()-age*windowSizePrecision)+add*full, used))
		}
		w.RawSize, w.Optimized = raw, true
	} else {
		w.RawSize = DefaultWindowSlots
		if remaining != 0 {
			w.RawSize = (remaining*(oldWindow-age) + add*DefaultWindowSlots) / used
		}
	}
	w.Usage, w.LastSlot = used, now
	return w
}
