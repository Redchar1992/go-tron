package resource

import (
	"errors"
	"math"
	"math/big"
)

// The mainnet enery.limit.block.num setting names the PARENT height:
// ConfigLoader reads LATEST_BLOCK_HEADER_NUMBER before the child is processed.
const MainnetEnergyLimitForkParent int64 = 4_727_890

func FixedEnergyRatio(blockNumber int64) bool { return blockNumber > MainnetEnergyLimitForkParent }

// EnergyBudget separates the caller's currently usable energy, unrecovered
// global quota and collateral in SUN. The latter two matter only before the
// fixed-ratio fork. Percent and RawOriginLimit come from the called contract;
// a deployer's liquid balance is never an input.
type EnergyBudget struct {
	Fixed, SamePayer                          bool
	Balance, CallValue, FeeLimit, Price       int64
	CallerLeft, CallerFrozenSun, CallerGlobal int64
	OriginLeft, Percent, RawOriginLimit       int64
}

func (b EnergyBudget) originLimit() int64 {
	if b.RawOriginLimit == 0 {
		return 10_000_000
	} // ContractCapsule.getOriginEnergyLimit
	return b.RawOriginLimit
}

// OriginBillLimit is the post-execution stake cap for this mainnet era.
// Before the fork ReceiptCapsule caps by available stake alone.
func (b EnergyBudget) OriginBillLimit() int64 {
	if !b.Fixed {
		return math.MaxInt64
	}
	return b.originLimit()
}

func addEnergy(a, b int64) (int64, error) {
	if a > math.MaxInt64-b {
		return 0, errors.New("energy budget addition exceeds int64")
	}
	return a + b, nil
}

// mulDivEnergy matches BigInteger.multiply().divide().longValueExact(). A
// wide intermediate is valid; an out-of-range quotient is not, even if a
// later min would bring it back into range.
func mulDivEnergy(a, b, d int64) (int64, error) {
	if a == 0 || b == 0 {
		return 0, nil
	}
	if a <= math.MaxInt64/b {
		return a * b / d, nil
	}
	var v, right, den big.Int
	v.SetInt64(a)
	v.Mul(&v, right.SetInt64(b))
	v.Quo(&v, den.SetInt64(d))
	if !v.IsInt64() {
		return 0, errors.New("energy budget ratio exceeds int64")
	}
	return v.Int64(), nil
}

// Reservations are VMActuator's pre-execution stake charges. The creator
// reserves only its contribution to the total limit.
func (b EnergyBudget) Reservations(total int64) (caller, origin int64) {
	fee := b.FeeLimit / EnergyPrice(b.Price)
	caller = min(b.CallerLeft, fee)
	if !b.SamePayer {
		liquid := max(0, b.Balance-b.CallValue) / EnergyPrice(b.Price)
		origin = total - min(fee, b.CallerLeft+liquid)
	}
	return caller, origin
}

func (b EnergyBudget) Limit() (int64, error) {
	if b.Balance < 0 || b.FeeLimit < 0 || b.Fixed && b.CallValue < 0 || b.CallerLeft < 0 || b.CallerFrozenSun < 0 || b.CallerGlobal < 0 || b.OriginLeft < 0 {
		return 0, errors.New("negative energy budget input")
	}
	price := EnergyPrice(b.Price)
	value := max(b.CallValue, 0)
	liquid := max(b.Balance-value, 0) / price
	available, err := addEnergy(b.CallerLeft, liquid)
	if err != nil {
		return 0, err
	}
	fee := b.FeeLimit / price
	if !b.Fixed && b.CallerFrozenSun != 0 {
		var collateral int64
		if b.CallerGlobal > 0 {
			collateral, err = mulDivEnergy(b.CallerFrozenSun, b.CallerLeft, b.CallerGlobal)
			if err != nil {
				return 0, err
			}
		}
		if collateral >= b.FeeLimit {
			fee, err = mulDivEnergy(b.CallerGlobal, b.FeeLimit, b.CallerFrozenSun)
		} else {
			fee, err = addEnergy(b.CallerLeft, (b.FeeLimit-collateral)/price)
		}
		if err != nil {
			return 0, err
		}
	}
	caller := min(available, fee)
	if b.SamePayer {
		return caller, nil
	}
	p := min(max(b.Percent, 0), 100) // ContractCapsule clamps a stored percentage.
	if b.Fixed {
		cap := b.originLimit()
		if cap < 0 {
			return 0, errors.New("negative contract origin energy limit")
		}
		origin := min(cap, b.OriginLeft)
		if p > 0 {
			proportional, e := mulDivEnergy(caller, 100-p, p)
			if e != nil {
				return 0, e
			}
			origin = min(origin, proportional)
		}
		return addEnergy(caller, origin)
	}
	// VMActuator's legacy branch uses Java long products and floorDiv, not
	// the capped BigInteger formula of the later fork.
	if b.OriginLeft*p > (100-p)*caller {
		if p == 0 {
			return 0, errors.New("legacy energy ratio division by zero")
		}
		n := caller * 100
		q := n / p
		if n%p < 0 {
			q--
		}
		return q, nil
	}
	return addEnergy(caller, b.OriginLeft)
}
