package bandwidth

import (
	"math/big"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Params contains the dynamic values used by the bandwidth processor. Values are
// passed in instead of read from state so the arithmetic can be vector-tested and
// historical replay can provide the parameters that were active at a block height.
type Params struct {
	FreeNetLimit   int64 // free bandwidth points per account
	TotalNetLimit  int64 // network-wide bandwidth points
	TotalNetWeight int64 // whole-TRX weight of bandwidth stake
	WindowSize     int64 // recovery window in milliseconds
	TransactionFee int64 // sun burned per uncovered byte
}

// DefaultParams returns the mainnet genesis defaults. Dynamic properties may replace
// any of these values before a transaction is charged.
func DefaultParams() Params {
	return Params{
		FreeNetLimit:   DefaultFreeNetLimit,
		TotalNetLimit:  DefaultTotalNetLimit,
		WindowSize:     DefaultWindowSize,
		TransactionFee: Rate,
	}
}

const (
	// DefaultFreeNetLimit is java-tron's FREE_NET_LIMIT at genesis.
	DefaultFreeNetLimit int64 = 5_000
	// DefaultTotalNetLimit is java-tron's TOTAL_NET_LIMIT at genesis.
	DefaultTotalNetLimit int64 = 43_200_000_000
	// DefaultWindowSize is the 24-hour bandwidth recovery window in milliseconds.
	DefaultWindowSize int64 = 86_400_000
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
}

// TotalFee returns the bandwidth-only fee represented by the charge.
func (c Charge) TotalFee() int64 { return c.NetFee }

// Receipt is the node-facing bandwidth result for one transaction. It is intentionally
// independent of VM energy receipts so callers can combine the two fee components using
// the same fields returned by gettransactioninfobyid.
type Receipt struct {
	TxID               []byte
	Owner              []byte
	Size               int
	FreeNetUsage       int64
	NetUsage           int64
	NetFee             int64
	AccountCreationFee int64
	Fee                int64
}

// Recover returns the resource usage remaining at now after linear recovery from last.
// A zero/negative window disables recovery rather than dividing by zero. Timestamps are
// milliseconds, matching DynamicPropertiesStore and AccountCapsule.
func Recover(usage, last, now, window int64) int64 {
	if usage <= 0 {
		return 0
	}
	if window <= 0 || now <= last {
		return usage
	}
	elapsed := now - last
	if elapsed >= window {
		return 0
	}
	return usage - usage*elapsed/window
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

// StakedLimit converts the account's bandwidth stake into its network share. TRON's
// weight is whole TRX, not sun; big.Int keeps the multiplication exact for mainnet-scale
// limits (a direct int64 product can overflow before division).
func StakedLimit(a *core.Account, p Params) int64 {
	if a == nil || p.TotalNetWeight <= 0 || p.TotalNetLimit <= 0 {
		return 0
	}
	weight := FrozenBandwidth(a) / 1_000_000
	if weight <= 0 {
		return 0
	}
	n := new(big.Int).Mul(big.NewInt(weight), big.NewInt(p.TotalNetLimit))
	n.Quo(n, big.NewInt(p.TotalNetWeight))
	if !n.IsInt64() {
		return int64(^uint64(0) >> 1)
	}
	return n.Int64()
}

// Plan computes a charge without mutating the account. Apply the returned charge after
// planning and before actuator admission, inside the same revoking session.
func Plan(size int, a *core.Account, now int64, p Params) Charge {
	if size < 0 {
		size = 0
	}
	if p.WindowSize <= 0 {
		p.WindowSize = DefaultWindowSize
	}
	free := max(0, p.FreeNetLimit-Recover(a.GetFreeNetUsage(), a.GetLatestConsumeFreeTime(), now, p.WindowSize))
	net := max(0, StakedLimit(a, p)-Recover(a.GetNetUsage(), a.GetLatestConsumeTime(), now, p.WindowSize))
	c := Charge{Size: size, FreeRemaining: free, NetRemaining: net}
	n := int64(size)
	// java-tron tries each source for the ENTIRE transaction. A failed attempt
	// does not consume that pool or reduce the size presented to the next one.
	switch {
	case a != nil && n <= net:
		c.NetUsed = n
		c.NetRemaining -= n
	case a != nil && n <= free:
		c.FreeNetUsed = n
		c.FreeRemaining -= n
	default:
		c.NetFee = n * p.TransactionFee
	}
	return c
}

// PlanCreateAccount models BandwidthProcessor's special path for a transaction that
// materializes a receiver account. Creation bytes may consume only the payer's staked
// bandwidth; free bandwidth is not substituted. It returns covered=true when the whole
// creation charge fits, otherwise callers must burn CREATE_ACCOUNT_FEE.
func PlanCreateAccount(size int, a *core.Account, now int64, p Params) (c Charge, covered bool) {
	if size < 0 {
		size = 0
	}
	if p.WindowSize <= 0 {
		p.WindowSize = DefaultWindowSize
	}
	netUsed := int64(0)
	if a != nil {
		netUsed = Recover(a.GetNetUsage(), a.GetLatestConsumeTime(), now, p.WindowSize)
	}
	netLimit := StakedLimit(a, p)
	if netUsed > netLimit {
		netUsed = netLimit
	}
	if int64(size) > max(0, netLimit-netUsed) {
		return Charge{Size: size}, false
	}
	return Charge{Size: size, NetUsed: int64(size), NetRemaining: netLimit - netUsed - int64(size)}, true
}

// Apply records resource usage from a previously calculated charge. It does not debit
// TRX; the caller applies Charge.NetFee and any contract-specific fee atomically with its
// own state writes.
func Apply(a *core.Account, c Charge, now int64) {
	ApplyWithParams(a, c, now, DefaultParams())
}

// ApplyWithParams is Apply with an explicit recovery window for historical/dynamic state.
func ApplyWithParams(a *core.Account, c Charge, now int64, p Params) {
	if a == nil {
		return
	}
	if p.WindowSize <= 0 {
		p.WindowSize = DefaultWindowSize
	}
	// All successful java-tron bandwidth lanes stamp the account's operation
	// time, even when the full wire bill burns TRX instead of consuming units.
	if c.Size > 0 {
		a.LatestOprationTime = now
	}
	// A rejected source keeps both its old usage and its matching timestamp;
	// changing just the usage would apply the same recovery a second time.
	if c.FreeNetUsed > 0 {
		a.FreeNetUsage = Recover(a.GetFreeNetUsage(), a.GetLatestConsumeFreeTime(), now, p.WindowSize) + c.FreeNetUsed
		a.LatestConsumeFreeTime = now
	}
	if c.NetUsed > 0 {
		a.NetUsage = Recover(a.GetNetUsage(), a.GetLatestConsumeTime(), now, p.WindowSize) + c.NetUsed
		a.LatestConsumeTime = now
	}
}

func min(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func max(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
