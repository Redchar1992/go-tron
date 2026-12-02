package bandwidth

import (
	"fmt"
	"math"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// ActivationCharge reserves the weighted wire bytes from stake or burns the
// fixed fee. Free bandwidth cannot subsidize creation. Size stays unweighted.
func ActivationCharge(size int, rate, fixed int64, a *core.Account, now int64, p Params) (Charge, error) {
	if size < 0 || rate < 0 || fixed < 0 || (size > 0 && rate > int64(math.MaxInt)/int64(size)) {
		return Charge{}, fmt.Errorf("bandwidth: invalid activation pricing")
	}
	c, err := stakeCharge(int(int64(size)*rate), a, now, p)
	if err != nil {
		return Charge{}, err
	}
	c.Size = size
	if !c.fromStake {
		c.NetFee = fixed
	}
	return c, nil
}
