package bandwidth

import (
	"fmt"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
)

// Params contains the dynamic values used by the bandwidth processor. Values are
// passed in instead of read from state so the arithmetic can be vector-tested and
// historical replay can provide the parameters that were active at a block height.
type Params struct {
	FreeNetLimit     int64 // free bandwidth points per account
	TotalNetLimit    int64 // network-wide bandwidth points
	TotalNetWeight   int64 // whole-TRX weight of bandwidth stake
	GenesisTimestamp int64 // chain clock epoch, milliseconds
	Window           resource.WindowPolicy
	TransactionFee   int64 // sun burned per uncovered byte
}

// DefaultParams returns the mainnet genesis defaults. Dynamic properties may replace
// any of these values before a transaction is charged.
func DefaultParams() Params {
	return Params{
		FreeNetLimit:  DefaultFreeNetLimit,
		TotalNetLimit: DefaultTotalNetLimit,

		TransactionFee: Rate,
	}
}

const (
	// DefaultFreeNetLimit is java-tron's FREE_NET_LIMIT at genesis.
	DefaultFreeNetLimit int64 = 5_000
	// DefaultTotalNetLimit is java-tron's TOTAL_NET_LIMIT at genesis.
	DefaultTotalNetLimit int64 = 43_200_000_000
	// DefaultPublicNetLimit is the shared free pool seeded by java-tron.
	DefaultPublicNetLimit int64 = 14_400_000_000
)

// Charge is the deterministic result of charging one transaction's serialized size.
// FreeNetUsed and NetUsed are resource consumption; NetFee is the uncovered TRX burn.
// The account-creation fee, when applicable, is added by the node transaction layer.
type Charge struct {
	Size          int
	FreeNetUsed   int64
	NetUsed       int64
	NetFee        int64
	FreeRemaining int64
	NetRemaining  int64
	PublicAfter   *PublicPool // non-nil only when the transaction spends shared free bandwidth
	fromStake     bool
}

// TotalFee returns the bandwidth-only fee represented by the charge.
func (c Charge) TotalFee() int64 { return c.NetFee }

// Receipt is the node-facing bandwidth result for one transaction. It is intentionally
// independent of VM energy receipts so callers can combine the two fee components using
// the same fields returned by gettransactioninfobyid.
type Receipt struct {
	TxID               []byte
	Owner              []byte
	NetPayer           []byte // issuer for sponsored TRC10 bandwidth; otherwise Owner
	Size               int
	FreeNetUsage       int64
	NetUsage           int64
	NetFee             int64
	AccountCreationFee int64
	ContractFee        int64
	MultiSignFee       int64
	MemoFee            int64 // flat surcharge paid by Owner, never the bandwidth sponsor
	Fee                int64
}

// FrozenBandwidth returns the account's bandwidth stake in sun. V1 frozen bandwidth,
// V1 delegated-in bandwidth, and V2 frozen/delegated-in bandwidth all contribute to the
// receiver's limit; delegated-out balances are already represented by the sender's frozen
// entries and must not be counted a second time.
func FrozenBandwidth(a *core.Account) int64 {
	if a == nil {
		return 0
	}
	var frozen int64
	for _, f := range a.GetFrozen() {
		if f != nil {
			frozen += f.GetFrozenBalance()
		}
	}
	frozen += a.GetAcquiredDelegatedFrozenBalanceForBandwidth()
	for _, f := range a.GetFrozenV2() {
		if f != nil && f.GetType() == core.ResourceCode_BANDWIDTH {
			frozen += f.GetAmount()
		}
	}
	frozen += a.GetAcquiredDelegatedFrozenV2BalanceForBandwidth()
	return frozen
}

// StakedLimit mirrors BandwidthProcessor.calculateGlobalNetLimit[V2].
func StakedLimit(a *core.Account, p Params) (int64, error) {
	return p.Window.GlobalLimit(FrozenBandwidth(a), p.TotalNetLimit, p.TotalNetWeight)
}

type PublicPool struct{ Limit, Usage, LastSlot int64 }

func netWindow(a *core.Account) resource.UsageWindow {
	return resource.UsageWindow{Usage: a.GetNetUsage(), LastSlot: a.GetLatestConsumeTime(), RawSize: a.GetNetWindowSize(), Optimized: a.GetNetWindowOptimized()}
}

func checkSlot(lane string, last, now int64) error {
	if last > now || last < 0 {
		return fmt.Errorf("bandwidth: %s consume slot %d outside [0,%d]; cannot replay stale or millisecond-format state", lane, last, now)
	}
	return nil
}

// stakeCharge is the first lane for both normal and activation bills. A failed
// attempt must not persist the temporary recovered usage or alter its window.
func stakeCharge(size int, a *core.Account, headMS int64, p Params) (Charge, error) {
	now := resource.HeadSlot(headMS, p.GenesisTimestamp)
	w := netWindow(a)
	if err := checkSlot("staked", w.LastSlot, now); err != nil {
		return Charge{}, err
	}
	limit, err := StakedLimit(a, p)
	if err != nil {
		return Charge{}, err
	}
	used, err := p.Window.Recover(w, now)
	if err != nil {
		return Charge{}, err
	}
	left := limit - used
	c := Charge{Size: size, NetRemaining: max(0, left)}
	if a != nil && int64(size) <= left {
		c.fromStake = true
		c.NetUsed = int64(size)
		c.NetRemaining -= c.NetUsed
	}
	return c, nil
}

// Plan uses the WHOLE first sufficient lane. Read global state only after
// stake is short AND the payer has enough free bandwidth for this transaction.
func Plan(size int, a *core.Account, headMS int64, p Params, public func() (PublicPool, error)) (Charge, error) {
	size = max(0, size)
	c, err := stakeCharge(size, a, headMS, p)
	if err != nil || c.fromStake {
		return c, err
	}
	n := int64(size)
	now := resource.HeadSlot(headMS, p.GenesisTimestamp)
	if err = checkSlot("free", a.GetLatestConsumeFreeTime(), now); err != nil {
		return Charge{}, err
	}
	used, err := p.Window.IncreaseUsage(a.GetFreeNetUsage(), 0, a.GetLatestConsumeFreeTime(), now, resource.DefaultWindowSlots)
	if err != nil {
		return Charge{}, err
	}
	free := p.FreeNetLimit - used
	c.FreeRemaining = max(0, free)
	if a != nil && n <= free {
		if public == nil {
			return Charge{}, fmt.Errorf("bandwidth: eligible free payer requires public bandwidth state")
		}
		pool, err := public()
		if err != nil {
			return Charge{}, err
		}
		if err = checkSlot("public", pool.LastSlot, now); err != nil {
			return Charge{}, err
		}
		used, err := p.Window.IncreaseUsage(pool.Usage, 0, pool.LastSlot, now, resource.DefaultWindowSlots)
		if err != nil {
			return Charge{}, err
		}
		left := pool.Limit - used
		c.FreeRemaining = max(0, min(free, left))
		if n <= left {
			c.FreeNetUsed = n
			c.FreeRemaining -= n
			pool.Usage, err = p.Window.IncreaseUsage(used, n, now, now, resource.DefaultWindowSlots)
			if err != nil {
				return Charge{}, err
			}
			pool.LastSlot = now
			c.PublicAfter = &pool
			return c, nil
		}
	}
	c.NetFee = n * p.TransactionFee
	return c, nil
}

// ApplyWithParams writes only the lane actually used. latest_opration_time
// is the parent timestamp in ms, but both latest_consume fields are slots.
func ApplyWithParams(a *core.Account, c Charge, headMS int64, p Params) error {
	if a == nil {
		return nil
	}
	now := resource.HeadSlot(headMS, p.GenesisTimestamp)
	if c.PublicAfter != nil {
		free := resource.UsageWindow{Usage: a.GetFreeNetUsage(), LastSlot: a.GetLatestConsumeFreeTime()}
		fixed := resource.WindowPolicy{Harden: p.Window.Harden}
		w, err := fixed.Consume(free, c.FreeNetUsed, now)
		if err != nil {
			return err
		}
		a.FreeNetUsage, a.LatestConsumeFreeTime = w.Usage, now
	}
	if c.fromStake {
		w, err := p.Window.Consume(netWindow(a), c.NetUsed, now)
		if err != nil {
			return err
		}
		a.NetUsage, a.LatestConsumeTime, a.NetWindowSize, a.NetWindowOptimized = w.Usage, w.LastSlot, w.RawSize, w.Optimized
	}
	a.LatestOprationTime = headMS
	return nil
}
