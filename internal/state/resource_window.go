package state

import (
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/resource"
)

var (
	propPublicNetUsage      = []byte("PUBLIC_NET_USAGE")
	propPublicNetLimit      = []byte("PUBLIC_NET_LIMIT")
	propPublicNetTime       = []byte("PUBLIC_NET_TIME")
	propCancelAllUnfreezeV2 = []byte("ALLOW_CANCEL_ALL_UNFREEZE_V2")
	propHardenResource      = []byte("ALLOW_HARDEN_RESOURCE_CALCULATION")
	propTVMResourceOpt      = []byte("ALLOW_TVM_RESOURCE_OPTIMIZATION")
)

// ResourceWindowPolicy mirrors supportUnfreezeDelay and supportAllowCancelAllUnfreezeV2.
// The scaled window is gated by BOTH the proposal and a positive unfreeze delay.
func (s *PropertyStore) ResourceWindowPolicy() (resource.WindowPolicy, error) {
	harden, err := s.getOr(propHardenResource, 0)
	if err != nil {
		return resource.WindowPolicy{}, err
	}
	active, err := s.SupportUnfreezeDelay()
	p := resource.WindowPolicy{Stake2: active, Harden: harden == 1}
	if err != nil || !active {
		return p, err
	}
	scaled, err := s.getOr(propCancelAllUnfreezeV2, 0)
	p.Scaled = scaled == 1
	return p, err
}

func (s *PropertyStore) AllowTVMResourceOptimization() (bool, error) {
	v, err := s.getOr(propTVMResourceOpt, 0)
	return v == 1, err
}

// SupportAllowCancelAllUnfreezeV2 reports whether Stake 2.0 unfreeze
// cancellation (TIP-542 / proposal #74) is enabled.
func (s *PropertyStore) SupportAllowCancelAllUnfreezeV2() (bool, error) {
	p, err := s.ResourceWindowPolicy()
	return p.Stake2 && p.Scaled, err
}

// PublicBandwidth is read only when a payer can use the free lane.
func (s *PropertyStore) PublicBandwidth() (bandwidth.PublicPool, error) {
	limit, err := s.getOr(propPublicNetLimit, bandwidth.DefaultPublicNetLimit)
	if err != nil {
		return bandwidth.PublicPool{}, err
	}
	used, err := s.getOr(propPublicNetUsage, 0)
	if err != nil {
		return bandwidth.PublicPool{}, err
	}
	last, err := s.getOr(propPublicNetTime, 0)
	return bandwidth.PublicPool{Limit: limit, Usage: used, LastSlot: last}, err
}

// SavePublicBandwidth changes consumption, never the global limit. Both writes
// are part of the caller's revoking transaction/block session.
func (s *PropertyStore) SavePublicBandwidth(p bandwidth.PublicPool) error {
	if err := s.PutInt64(propPublicNetUsage, p.Usage); err != nil {
		return err
	}
	return s.PutInt64(propPublicNetTime, p.LastSlot)
}
