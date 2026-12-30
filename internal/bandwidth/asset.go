package bandwidth

import (
	"bytes"
	"fmt"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
	"google.golang.org/protobuf/proto"
)

// AssetCharge contains only a successful issuer-sponsored plan. All capsules are
// private copies. A short lane returns nil and must not change any state.
type AssetCharge struct {
	Payer, Issuer *core.Account            // nil Issuer when both account keys are the same
	Issue, Mirror *core.AssetIssueContract // Mirror is the separate V2 capsule in name mode
	V2            bool
}

type IssueLookup func([]byte, bool) (*core.AssetIssueContract, error)
type IssuerLookup func([]byte) (*core.Account, error)

func setUsage(m *map[string]int64, k string, v int64) {
	if *m == nil {
		*m = make(map[string]int64)
	}
	(*m)[k] = v
}

// PlanAsset mirrors BandwidthProcessor.useAssetAccountNet. Admission checks three
// separate budgets in order: issue-wide allowance, holder allowance, then issuer
// staked bandwidth. It never spends the issuer's free allowance or liquid TRX.
func PlanAsset(size int, payer *core.Account, key []byte, v2 bool, headMS int64, p Params, issues IssueLookup, accounts IssuerLookup) (*AssetCharge, error) {
	if size <= 0 || payer == nil || len(key) == 0 || issues == nil {
		return nil, fmt.Errorf("bandwidth: invalid TRC10 charge inputs")
	}
	issue, err := issues(key, v2)
	if err != nil {
		return nil, fmt.Errorf("bandwidth: load TRC10 issue %x: %w", key, err)
	}
	if issue == nil || len(issue.OwnerAddress) != 21 || issue.OwnerAddress[0] != 0x41 || (v2 && issue.Id != string(key)) || (!v2 && !bytes.Equal(key, issue.Name)) {
		return nil, fmt.Errorf("bandwidth: invalid TRC10 capsule for key %x", key)
	}
	now, n := resource.HeadSlot(headMS, p.GenesisTimestamp), int64(size)
	recover := func(lane string, used, last int64) (int64, error) {
		if used < 0 {
			return 0, fmt.Errorf("bandwidth: negative %s usage", lane)
		}
		if e := checkSlot(lane, last, now); e != nil {
			return 0, e
		}
		return p.Window.IncreaseUsage(used, 0, last, now, resource.DefaultWindowSlots)
	}
	public, err := recover("issue public", issue.PublicFreeAssetNetUsage, issue.PublicLatestFreeNetTime)
	if err != nil {
		return nil, err
	}
	if n > issue.PublicFreeAssetNetLimit-public {
		return nil, nil
	}
	id, name := issue.Id, string(key)
	usage, last := payer.FreeAssetNetUsage[name], payer.LatestAssetOperationTime[name]
	if v2 {
		usage, last = payer.FreeAssetNetUsageV2[id], payer.LatestAssetOperationTimeV2[id]
	}
	holder, err := recover("holder asset", usage, last)
	if err != nil {
		return nil, err
	}
	if n > issue.FreeAssetNetLimit-holder {
		return nil, nil
	}
	if accounts == nil {
		return nil, fmt.Errorf("bandwidth: eligible TRC10 requires issuer account")
	}
	issuer, err := accounts(issue.OwnerAddress)
	if err != nil {
		return nil, fmt.Errorf("bandwidth: load issuer %x: %w", issue.OwnerAddress, err)
	}
	if issuer == nil || !bytes.Equal(issuer.Address, issue.OwnerAddress) {
		return nil, fmt.Errorf("bandwidth: wrong issuer account")
	}
	c, err := stakeCharge(size, issuer, headMS, p)
	if err != nil || !c.fromStake {
		return nil, err
	}

	// Materialize the fixed-window recovery before adding at the current slot,
	// as the JVM does. The issuer, unlike the holder, does not get an operation timestamp.
	pub, err := p.Window.IncreaseUsage(public, n, now, now, resource.DefaultWindowSlots)
	if err != nil {
		return nil, err
	}
	used, err := p.Window.IncreaseUsage(holder, n, now, now, resource.DefaultWindowSlots)
	if err != nil {
		return nil, err
	}
	w, err := p.Window.Consume(netWindow(issuer), n, now)
	if err != nil {
		return nil, err
	}
	a := &AssetCharge{V2: v2, Payer: proto.Clone(payer).(*core.Account), Issuer: proto.Clone(issuer).(*core.Account), Issue: proto.Clone(issue).(*core.AssetIssueContract)}
	a.Issuer.NetUsage, a.Issuer.LatestConsumeTime, a.Issuer.NetWindowSize, a.Issuer.NetWindowOptimized = w.Usage, w.LastSlot, w.RawSize, w.Optimized
	a.Issue.PublicFreeAssetNetUsage, a.Issue.PublicLatestFreeNetTime = pub, now
	a.Payer.LatestOprationTime = headMS
	setUsage(&a.Payer.LatestAssetOperationTimeV2, id, now)
	setUsage(&a.Payer.FreeAssetNetUsageV2, id, used)
	if !v2 {
		setUsage(&a.Payer.LatestAssetOperationTime, name, now)
		setUsage(&a.Payer.FreeAssetNetUsage, name, used)
		mirror, e := issues([]byte(id), true)
		if e != nil {
			return nil, fmt.Errorf("bandwidth: load V2 mirror %s: %w", id, e)
		}
		if mirror == nil || id == "" || mirror.Id != id || !bytes.Equal(mirror.OwnerAddress, issue.OwnerAddress) {
			return nil, fmt.Errorf("bandwidth: invalid V2 mirror %s", id)
		}
		a.Mirror = proto.Clone(mirror).(*core.AssetIssueContract)
		a.Mirror.PublicFreeAssetNetUsage, a.Mirror.PublicLatestFreeNetTime = pub, now
	}
	// Native stores deserialize independent ByteStrings. java-tron's reference
	// equality guard does not equate two equal serialized addresses. It puts
	// the holder first and issuer last; preserve that result for an aliased key.
	if bytes.Equal(a.Payer.Address, a.Issuer.Address) {
		a.Payer, a.Issuer = a.Issuer, nil
	}
	return a, nil
}
