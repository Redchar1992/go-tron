package resource

// WindowPolicy selects the fixed, Stake 2.0 or scaled account window.
// TIP-833 is independent of both window format and delegation indexing.
type WindowPolicy struct{ Stake2, Scaled, Harden bool }

// UsageWindow is the raw, persisted protobuf representation for either
// bandwidth or energy. LastSlot is never a Unix millisecond timestamp.
type UsageWindow struct {
	Usage, LastSlot, RawSize int64
	Optimized                bool
}

func (p WindowPolicy) average(usage, window int64) (int64, error) {
	return p.weighted(usage, usagePrecision, 0, 0, window, true)
}

// TIP-833 widens the integer products but retains Math.round(double) decay.
func (p WindowPolicy) decayedAverage(usage, last, now, window int64) (int64, error) {
	avg, err := p.average(usage, window)
	if err != nil || last == now {
		return avg, err
	}
	if last+window <= now {
		return 0, nil
	}
	decay := float64(window-(now-last)) / float64(window)
	return roundHalfUp(float64(avg) * decay), nil
}

// IncreaseUsage is ResourceProcessor.increase(long,...): both averages use
// a single window. The average addition remains a Java long even on TIP-833.
func (p WindowPolicy) IncreaseUsage(old, add, last, now, window int64) (int64, error) {
	if window <= 0 {
		window = DefaultWindowSlots
	}
	a, err := p.decayedAverage(old, last, now, window)
	if err != nil {
		return 0, err
	}
	b, err := p.average(add, window)
	if err != nil {
		return 0, err
	}
	return p.weighted(a+b, window, 0, 0, usagePrecision, false)
}

func (w UsageWindow) slots() int64 {
	return DecodedWindowSlots(w.RawSize, w.Optimized)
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

// Recover is an admission probe. Never persist its output on a rejected lane.
func (p WindowPolicy) Recover(w UsageWindow, now int64) (int64, error) {
	window := DefaultWindowSlots
	if p.Stake2 {
		window = w.slots()
	}
	return p.IncreaseUsage(w.Usage, 0, w.LastSlot, now, window)
}

// Consume is the successful write-back in BandwidthProcessor/EnergyProcessor.
// Legacy settlement first materializes recovered usage. Stake 2.0 combines the
// two products before truncating, then weights the windows by the whole usage.
func (p WindowPolicy) Consume(w UsageWindow, add, now int64) (UsageWindow, error) {
	if !p.Stake2 {
		old, err := p.Recover(w, now)
		if err != nil {
			return UsageWindow{}, err
		}
		w.Usage, err = p.IncreaseUsage(old, add, now, now, DefaultWindowSlots)
		w.LastSlot = now
		return w, err
	}
	oldWindow := w.slots()
	oldAverage, err := p.decayedAverage(w.Usage, w.LastSlot, now, oldWindow)
	if err != nil {
		return UsageWindow{}, err
	}
	addAverage, err := p.average(add, DefaultWindowSlots)
	if err != nil {
		return UsageWindow{}, err
	}
	used, err := p.weighted(oldAverage, oldWindow, addAverage, DefaultWindowSlots, usagePrecision, false)
	if err != nil {
		return UsageWindow{}, err
	}
	remaining, err := p.weighted(oldAverage, oldWindow, 0, 0, usagePrecision, false)
	if err != nil {
		return UsageWindow{}, err
	}
	age := now - w.LastSlot
	left, full := oldWindow-age, DefaultWindowSlots
	if p.Scaled {
		left, full = w.scaledSlots()-age*windowSizePrecision, full*windowSizePrecision
		w.Optimized = true
	}
	w.RawSize = full
	if remaining != 0 {
		w.RawSize, err = p.weighted(remaining, left, add, full, used, p.Scaled)
		if err != nil {
			return UsageWindow{}, err
		}
		if p.Scaled {
			w.RawSize = min(full, w.RawSize)
		}
	}
	w.Usage, w.LastSlot = used, now
	return w, nil
}

// The historical replay vectors have infallible, pre-TIP-833 inputs. Live
// callers use the error-returning WindowPolicy methods above.
func IncreaseUsage(old, add, last, now, window int64) int64 {
	v, _ := (WindowPolicy{}).IncreaseUsage(old, add, last, now, window)
	return v
}

func (w UsageWindow) Recovered(now int64, p WindowPolicy) int64 {
	v, err := p.Recover(w, now)
	if err != nil {
		panic(err)
	}
	return v
}

func (w UsageWindow) Consume(add, now int64, p WindowPolicy) UsageWindow {
	v, err := p.Consume(w, add, now)
	if err != nil {
		panic(err)
	}
	return v
}
