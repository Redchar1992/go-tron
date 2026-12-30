package resource

import (
	"errors"
	"math/big"
)

// EnergyReservation captures both sides of VMActuator's provisional charge.
// An in-flight undelegation can remove part of the merged usage.
type EnergyReservation struct {
	Before, Merged UsageWindow
}

func (p WindowPolicy) Reserve(w UsageWindow, amount, now int64) (EnergyReservation, error) {
	before, err := p.Consume(w, 0, now)
	if err != nil {
		return EnergyReservation{}, err
	}
	merged, err := p.Consume(before, amount, now)
	return EnergyReservation{Before: before, Merged: merged}, err
}

// ResetEnergy mirrors EnergyProcessor.resetAccountUsage[V2]. Older networks
// compute area in whole slots even when they store fractional windows. The
// optimized reset both detects same-window merges and uses full precision.
func (p WindowPolicy) ResetEnergy(r EnergyReservation, current UsageWindow, optimize bool, limit int64) (UsageWindow, error) {
	before, merged := r.Before, r.Merged
	a, b, c := before.slots(), merged.slots(), current.slots()
	if optimize && p.Scaled {
		a, b, c = before.scaledSlots(), merged.scaledSlots(), current.scaledSlots()
	}
	changed := b != c || optimize && current.Usage > merged.Usage
	size := a
	if changed {
		size = c
	}
	if size == 0 {
		return UsageWindow{}, errors.New("resource: zero reset window")
	}
	var used int64
	if optimize && p.Harden {
		var area, part big.Int
		area.Mul(big.NewInt(current.Usage), big.NewInt(c))
		area.Sub(&area, part.Mul(big.NewInt(merged.Usage), big.NewInt(b)))
		area.Add(&area, part.Mul(big.NewInt(before.Usage), big.NewInt(a)))
		if area.Sign() > 0 {
			v, err := exactQuotient(&area, big.NewInt(size), false)
			if err != nil {
				return UsageWindow{}, err
			}
			used = v
		}
	} else {
		area := current.Usage*c - (merged.Usage*b - before.Usage*a)
		used = max(0, area/size)
	}
	if optimize && used > max(0, limit) {
		return UsageWindow{}, errors.New("resource: reset energy usage exceeds total energy limit")
	}
	if p.Scaled {
		size = before.scaledSlots()
		if changed {
			size = current.scaledSlots()
		}
		current.Optimized = true
	}
	if used == 0 {
		size = 0
	}
	current.Usage, current.RawSize = used, size
	return current, nil
}
