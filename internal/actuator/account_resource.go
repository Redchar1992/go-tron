package actuator

import (
	"fmt"

	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
	"github.com/Redchar1992/go-tron/internal/state"
)

// AccountResource is Wallet.getAccountResource on a single ledger view.
// Recovery is computed on values only. A read never advances a consume clock.
func AccountResource(st *state.State, a *core.Account) (*apiProto.AccountResourceMessage, error) {
	head, err := st.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return nil, err
	}
	out := &apiProto.AccountResourceMessage{
		StorageLimit:   a.GetAccountResource().GetStorageLimit(),
		StorageUsed:    a.GetAccountResource().GetStorageUsage(),
		TronPowerLimit: allTronPower(a) / trxPrecision,
	}
	for _, v := range a.GetVotes() {
		out.TronPowerUsed += v.GetVoteCount()
	}
	out.TotalTronPowerWeight, _, err = st.Properties.GetInt64([]byte("TOTAL_TRON_POWER_WEIGHT"))
	if err != nil {
		return nil, err
	}
	out.FreeNetLimit, err = st.Properties.FreeNetLimit()
	if err != nil {
		return nil, err
	}
	for _, kind := range []core.ResourceCode{core.ResourceCode_BANDWIDTH, core.ResourceCode_ENERGY} {
		m, err := meterAt(st, kind, head)
		if err != nil {
			return nil, err
		}
		w, err := m.window(a, kind)
		if err != nil {
			return nil, err
		}
		used, err := m.policy.IncreaseUsage(w.Usage, 0, w.LastSlot, m.slot, resource.DecodedWindowSlots(w.RawSize, w.Optimized))
		if err != nil {
			return nil, err
		}
		limit, err := m.policy.GlobalLimit(eligibleStake(a, kind), m.limit, m.weight)
		if err != nil {
			return nil, err
		}
		if kind == core.ResourceCode_ENERGY {
			out.EnergyUsed, out.EnergyLimit = used, limit
			out.TotalEnergyLimit, out.TotalEnergyWeight = m.limit, m.weight
			continue
		}
		out.NetUsed, out.NetLimit = used, limit
		out.TotalNetLimit, out.TotalNetWeight = m.limit, m.weight
		out.FreeNetUsed, err = m.freeUsage(a.GetFreeNetUsage(), a.GetLatestConsumeFreeTime())
		if err != nil {
			return nil, err
		}
		if err := m.assetUsage(st, a, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (m delegationMeter) freeUsage(usage, last int64) (int64, error) {
	if last < 0 || last > m.slot || usage < 0 {
		return 0, fmt.Errorf("invalid free bandwidth usage/slot %d/%d", usage, last)
	}
	return m.policy.IncreaseUsage(usage, 0, last, m.slot, resource.DefaultWindowSlots)
}

// BandwidthProcessor.updateUsage recovers every held asset. In ID mode
// it also decays entries whose balance has already been spent.
func (m delegationMeter) assetUsage(st *state.State, a *core.Account, out *apiProto.AccountResourceMessage) error {
	v2, err := st.Properties.AssetIDsEnabled()
	if err != nil {
		return err
	}
	balances, usage, last := a.Asset, a.FreeAssetNetUsage, a.LatestAssetOperationTime
	if v2 {
		balances, usage, last = a.AssetV2, a.FreeAssetNetUsageV2, a.LatestAssetOperationTimeV2
	}
	out.AssetNetUsed = make(map[string]int64, len(usage))
	out.AssetNetLimit = make(map[string]int64, len(usage))
	for k, u := range usage {
		out.AssetNetUsed[k] = u
	}
	for k := range balances {
		out.AssetNetUsed[k] = usage[k]
	}
	for k, u := range out.AssetNetUsed {
		if _, held := balances[k]; held || v2 {
			out.AssetNetUsed[k], err = m.freeUsage(u, last[k])
			if err != nil {
				return err
			}
		}
		asset, err := st.AssetIssues.Get([]byte(k), v2)
		if err != nil {
			return fmt.Errorf("asset net limit %q: %w", k, err)
		}
		out.AssetNetLimit[k] = asset.FreeAssetNetLimit
	}
	return nil
}
