package node

import (
	"fmt"
	"math"

	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/state"
)

const (
	burnStock        = "BURN_TRX_AMOUNT"
	ordinaryNetStock = "TOTAL_TRANSACTION_COST"
	createNetStock   = "TOTAL_CREATE_ACCOUNT_COST"
)

// feeLedger posts actual debits, not target receipts. This route is only valid
// with optimized burning enabled and fee pooling disabled. Other eras need a
// genesis blackhole account or pool distribution; never certify them as burns.
type feeLedger struct{ props *state.PropertyStore }

func addNonnegativeFee(total, amount int64) (int64, bool) {
	if total < 0 || amount < 0 || amount > math.MaxInt64-total {
		return 0, false
	}
	return total + amount, true
}

func openFeeLedger(p *state.PropertyStore, strict bool) (*feeLedger, error) {
	read := func(key string) (int64, bool, error) {
		v, ok, err := p.GetInt64([]byte(key))
		if err == nil && strict && !ok {
			err = fmt.Errorf("missing native fee property %s", key)
		}
		return v, ok, err
	}
	pool, poolSet, err := read("ALLOW_TRANSACTION_FEE_POOL")
	if err != nil {
		return nil, err
	}
	opt, optSet, err := read("ALLOW_BLACKHOLE_OPTIMIZATION")
	if err != nil {
		return nil, err
	}
	if !poolSet || !optSet || pool != 0 || opt != 1 {
		if strict {
			return nil, fmt.Errorf("unsupported fee disposition: fee pool=%d, optimized burn=%d", pool, opt)
		}
		return nil, nil // an unconfigured/legacy Go store retains its previous, partial accounting
	}
	if strict {
		// Compare even a counter whose delta is zero. Merely comparing Go writes
		// would otherwise miss an unexpected native mutation to that counter.
		for _, key := range []string{burnStock, ordinaryNetStock, createNetStock} {
			v, _, err := read(key)
			if err != nil {
				return nil, err
			}
			if v < 0 {
				return nil, fmt.Errorf("negative native fee property %s", key)
			}
		}
	}
	return &feeLedger{p}, nil
}

// Called inside the block's revoking session. Native stores initialize these
// longs at genesis; a strict checkpoint must have supplied all three above.
func (l *feeLedger) add(key string, delta int64) error {
	if delta == 0 {
		return nil
	}
	v, _, err := l.props.GetInt64([]byte(key))
	if err != nil {
		return err
	}
	next, ok := addNonnegativeFee(v, delta)
	if !ok {
		return fmt.Errorf("invalid fee posting %s: %d + %d", key, v, delta)
	}
	return l.props.PutInt64([]byte(key), next)
}

func (l *feeLedger) wire(r bandwidth.Receipt, creates bool) error {
	if l == nil {
		return nil
	}
	if r.NetFee < 0 || r.Fee < r.NetFee {
		return fmt.Errorf("invalid wire fee: net %d, total %d", r.NetFee, r.Fee)
	}
	if err := l.add(burnStock, r.Fee); err != nil {
		return err
	}
	key := ordinaryNetStock
	if creates {
		key = createNetStock
	}
	return l.add(key, r.NetFee) // system creation/multisig/memo fees are not bandwidth
}

func (l *feeLedger) energy(sun int64) error {
	if l == nil {
		return nil
	}
	return l.add(burnStock, sun) // even a reverted/faulting VM execution can owe energy
}
